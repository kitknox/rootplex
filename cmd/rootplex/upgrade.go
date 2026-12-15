package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/kitknox/rootplex/internal/cli"
	"github.com/kitknox/rootplex/internal/server"
	"github.com/kitknox/rootplex/internal/wire"
)

const upgradeGuide = "https://github.com/kitknox/rootplex/blob/main/docs/upgrade.md"

// Only recommend restarting when both sides report comparable stable releases.
func olderServer(version string) bool {
	return olderRelease(version, wire.ReleaseVersion())
}

func olderRelease(server, client string) bool {
	var versions [2][3]uint64
	for i, value := range []string{server, client} {
		parts := strings.Split(strings.TrimPrefix(value, "v"), ".")
		if len(parts) != 3 {
			return false
		}
		for j, part := range parts {
			n, err := strconv.ParseUint(part, 10, 64)
			if err != nil || strconv.FormatUint(n, 10) != part {
				return false
			}
			versions[i][j] = n
		}
	}
	for i, n := range versions[0] {
		if n != versions[1][i] {
			return n < versions[1][i]
		}
	}
	return false
}

func upgradeAdvice(path string, query func(string, ...string) string) string {
	switch {
	case strings.Contains(path, "/Cellar/rootplex/"):
		return "Homebrew: brew update && brew upgrade kitknox/rootplex/rootplex"
	case path == "/usr/bin/rootplex":
		switch {
		case strings.HasPrefix(query("dpkg-query", "-S", path), "rootplex:"):
			return "Debian package: with the Rootplex APT repository enabled, run sudo apt update && sudo apt install --only-upgrade rootplex"
		case query("rpm", "-qf", "--qf", "%{NAME}", path) == "rootplex":
			return "RPM: with the Rootplex repository enabled, run sudo dnf --refresh upgrade rootplex or sudo yum update rootplex"
		case strings.Contains(query("apk", "info", "--who-owns", path), "owned by rootplex-"):
			return "APK: verify the signed checksum manifest before replacing the package. Keep APK signature checks enabled."
		}
	}
	return "Standalone or unknown installation: follow the guide to rerun the verified installer in the same directory or rebuild from source."
}

func upgrade(base, local, config string, timeout time.Duration, args []string) error {
	flags := flag.NewFlagSet("upgrade", flag.ContinueOnError)
	mode := flags.String("restart-idle", "", "manual or service")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || (len(args) > 0 && *mode != "manual" && *mode != "service") {
		return errors.New("usage: rootplex upgrade [--restart-idle manual|service]")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	path, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return err
	}
	fmt.Printf("CLI %s at %q\n", wire.ReleaseVersion(), path)
	fmt.Println(upgradeAdvice(path, func(name string, args ...string) string {
		out, err := exec.Command(name, args...).Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}))
	fmt.Println(upgradeGuide)
	version := func() (string, error) {
		info, err := cli.AdminCall(local, "", "", timeout, "server.version", nil)
		if err != nil {
			return "", err
		}
		v, _ := info["rex_version"].(string)
		return v, nil
	}
	if *mode == "" && !listening(local) {
		fmt.Println("No default local server reachable. Custom servers must be checked separately.")
		return nil
	}
	current, err := version()
	if err != nil {
		return err
	}
	fmt.Printf("Default local server %q\n", current)
	if !olderServer(current) {
		if *mode != "" {
			return errors.New("restart requires an older stable server version")
		}
		return nil
	}
	fmt.Println("This CLI is newer. Save work before restarting. For an idle default server use rootplex upgrade --restart-idle manual (standard background server) or --restart-idle service (login service). For custom flags follow the guide.")
	if *mode == "" {
		return nil
	}
	// The socket can close before the old process releases its state.
	// Never start a manual replacement against a different state directory.
	var lock *os.File
	if *mode == "manual" {
		dir, err := server.OpenStateDir(stateDir(base, local), false)
		if err != nil {
			return err
		}
		defer dir.Close()
		lock, err = server.OpenStateFile(dir, "lock", os.O_RDWR)
		if err != nil {
			return err
		}
		defer lock.Close()
		if !errors.Is(unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB), unix.EWOULDBLOCK) {
			return errors.New("default state directory is not locked by a running server, follow the custom restart instructions")
		}
	}
	if _, err := cli.AdminCall(local, "", "", timeout, "server.stop", cli.M{"if_idle": true}); err != nil {
		return err
	}
	deadline := time.Now().Add(timeout)
	if *mode == "manual" {
		for {
			err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB)
			if err == nil {
				if err := unix.Flock(int(lock.Fd()), unix.LOCK_UN); err != nil {
					return err
				}
				break
			}
			if !errors.Is(err, unix.EWOULDBLOCK) {
				return err
			}
			if time.Now().After(deadline) {
				return errors.New("server state still locked, check rootplex server status")
			}
			time.Sleep(100 * time.Millisecond)
		}
		if err := serve(true, base, local, config, nil); err != nil {
			return err
		}
	}
	for {
		if v, err := version(); err == nil && v == wire.ReleaseVersion() {
			fmt.Println("Restart verified. Default local server", v)
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("could not verify restart, check the service executable and rootplex server logs")
		}
		time.Sleep(250 * time.Millisecond)
	}
}
