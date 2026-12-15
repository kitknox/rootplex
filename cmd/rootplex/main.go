// Command rootplex runs a multiplexer server or sends commands to one.
package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/kitknox/rootplex/internal/cli"
	"github.com/kitknox/rootplex/internal/login"
	"github.com/kitknox/rootplex/internal/server"
	"github.com/kitknox/rootplex/internal/setup"
	"github.com/kitknox/rootplex/internal/wire"
)

func main() {
	if e := run(os.Args[1:]); e != nil && !errors.Is(e, flag.ErrHelp) {
		if code, ok := e.(cli.ExitError); ok {
			os.Exit(int(code))
		}
		fmt.Fprintln(os.Stderr, "rootplex:", wire.DisplayText(e.Error()))
		os.Exit(cli.ExitCode(e))
	}
}

func defaults() (base, endpoint, config string) {
	home, _ := os.UserHomeDir()
	base = os.Getenv("XDG_STATE_HOME")
	if base == "" {
		base = filepath.Join(home, ".local", "state")
	}
	if runtime.GOOS == "darwin" {
		base = filepath.Join(home, "Library", "Application Support")
	}
	base = filepath.Join(base, "rootplex")
	endpoint = socketURL(filepath.Join(base, "server.sock"))
	config = os.Getenv("ROOTPLEX_CONFIG")
	if config == "" {
		config = filepath.Join(setup.ConfigDir(), "init.lua")
	}
	return
}

func run(args []string) error {
	base, local, config := defaults()
	var serverFlag string
	autostart := true
	timeout := 10 * time.Second
	var rest []string
	var account string
	var color string
	var verbose, help bool
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" || len(rest) == 0 && isFrontend(arg) {
			rest = append(rest, args[i:]...)
			break
		}
		k, v, has := strings.Cut(arg, "=")
		switch k {
		case "-v", "--verbose", "-vv", "-vvv":
			verbose = true
			if has {
				value, err := strconv.ParseBool(v)
				if err != nil {
					return errors.New("--verbose expects true or false")
				}
				verbose = value
			}
		case "-S", "--server", "--timeout", "--color", "--account":
			if !has {
				i++
				if i >= len(args) {
					return fmt.Errorf("missing value for %s", k)
				}
				v = args[i]
			}
			switch k {
			case "--color":
				switch v {
				case "auto", "always", "never":
					color = v
				default:
					return errors.New("--color expects auto, always or never")
				}
			case "--account":
				if v == "" {
					return errors.New("missing account name")
				}
				account = v
			case "--timeout":
				d, e := time.ParseDuration(v)
				if e != nil {
					return e
				}
				if d <= 0 {
					return errors.New("timeout must be positive")
				}
				timeout = d
			case "-S", "--server":
				if v == "" {
					return errors.New("missing server address")
				}
				serverFlag = v
			}
		case "--autostart":
			if !has {
				v = "true"
			}
			b, e := strconv.ParseBool(v)
			if e != nil {
				return e
			}
			autostart = b
		default:
			rest = append(rest, arg)
			if arg == "--help" || arg == "-h" {
				help = true
			}
			if !has && strings.HasPrefix(arg, "-") && cli.TakesValue(arg) && i+1 < len(args) {
				i++
				rest = append(rest, args[i])
			}
		}
	}
	args = rest
	isServer := len(args) > 1 && args[0] == "server"
	launching := isServer && (args[1] == "run" || args[1] == "start")
	if len(args) == 0 || args[0] == "help" || (!launching && args[0] != "login-server" && help) {
		return cli.Help(args)
	}
	if args[0] == "upgrade" {
		if account != "" || (serverFlag != "" && serverFlag != "rootplex") {
			return errors.New("upgrade only checks the default local rootplex server")
		}
		return upgrade(base, local, config, timeout, args[1:])
	}
	if args[0] == "completion" || args[0] == "version" || args[0] == "skill" {
		return cli.Run(local, timeout, args)
	}
	env := os.Getenv("ROOTPLEX_SERVER")
	if args[0] == "use" {
		return useServer(os.Stdout, base, serverFlag, env, args[1:])
	}
	if account != "" && (launching || args[0] == "login-server" || args[0] == "terminfo" || isServer && (args[1] == "install" || args[1] == "uninstall" || args[1] == "logs")) {
		return errors.New("an account selector only applies to requests through a login gateway")
	}
	if args[0] == "login-server" {
		return login.Run(args[1:])
	}
	if args[0] == "terminfo" || args[0] == "server" && len(args) > 1 && (args[1] == "install" || args[1] == "uninstall") {
		return setup.Run(args)
	}
	if args[0] == "config" && len(args) > 1 && args[1] == "check" {
		return checkConfig(os.Stdout, config, args[2:])
	}
	// Client preferences never change the daemon's listener or log directory.
	localCommand := launching || isServer && (args[1] == "logs" || args[1] == "rex")
	var saved string
	if !localCommand && serverFlag == "" && env == "" {
		var err error
		if saved, err = setup.ServerPreference(); err != nil {
			return err
		}
	}
	choice := selectServer(base, serverFlag, env, saved)
	endpoint := choice.endpoint
	if localCommand && choice.name != "" && choice.name != "rootplex" {
		if serverFlag != "" {
			return errors.New("this command manages the local rootplex daemon. Use -S rootplex")
		}
		endpoint = local
	}
	if launching {
		if verbose {
			args = append(args, "-v")
		}
		return serve(args[1] == "start", base, endpoint, config, args[2:])
	}
	if isServer && args[1] == "logs" {
		return serverLogs(endpoint, stateDir(base, endpoint), args[2:])
	}
	var label string
	if !strings.Contains(endpoint, ":") && endpoint != "" {
		label, endpoint = endpoint, local
	}
	if args[0] == "server" {
		if len(args) >= 3 && args[1] == "rex" && args[2] == "on" && autostart && endpoint == local && account == "" && label == "" && !listening(endpoint) {
			if err := serve(true, base, endpoint, config, nil); err != nil {
				return err
			}
		}
		return admin(endpoint, label, account, timeout, args[1:])
	}
	if args[0] == "config" && len(args) > 1 && args[1] == "reload" {
		args = []string{"api", "call", "server.config_reload"}
	}
	if isFrontend(args[0]) {
		if autostart && account == "" && endpoint == local && startFrontend(args[1:]) && !listening(endpoint) {
			if e := serve(true, base, endpoint, config, nil); e != nil {
				return e
			}
		}
		return frontend(endpoint, label, account, base, timeout, args[1:])
	}
	if label != "" {
		args = append([]string{"--host-label", label}, args...)
	}
	if account != "" {
		args = append([]string{"--account", account}, args...)
	}
	if verbose {
		args = append([]string{"--verbose"}, args...)
	}
	if color != "" {
		args = append([]string{"--color", color}, args...)
	}
	if autostart && (account == "" || label != "") && endpoint == local && cli.NeedsServer(args) && !listening(endpoint) {
		if e := serve(true, base, endpoint, config, nil); e != nil {
			return e
		}
	}
	return cli.Run(endpoint, timeout, args)
}

func stateDir(base, endpoint string) string {
	return filepath.Join(base, fmt.Sprintf("%x", sha256.Sum256([]byte(endpoint)))[:16])
}

func listening(endpoint string) bool {
	u, e := url.Parse(endpoint)
	if e != nil {
		return false
	}
	network, addr := "unix", u.Path
	if u.Scheme != "unix" {
		network, addr = "tcp", u.Host
	}
	c, e := net.DialTimeout(network, addr, 150*time.Millisecond)
	if e != nil {
		return false
	}
	c.Close()
	return true
}

func serve(detach bool, base, endpoint, config string, args []string) error {
	cfg := server.Config{RexSocket: filepath.Join(filepath.Dir(base), "rex", "server.sock")}
	f := flag.NewFlagSet("rootplex server run", flag.ContinueOnError)
	extra := frontendFlags(f)
	logOptions := installLogFlags(f)
	f.StringVar(&endpoint, "listen", endpoint, "Unix socket path, unix:///path or http://host:port")
	f.Func("extra-listen", "additional endpoint (repeatable)", func(v string) error { cfg.Endpoints = append(cfg.Endpoints, v); return nil })
	f.Func("websocket-origin-pattern", "also admit this browser origin", func(v string) error { cfg.Origins = append(cfg.Origins, v); return nil })
	perm := f.String("socket-mode", "0600", "Unix socket mode")
	f.BoolVar(&cfg.Anonymous, "allow-anonymous", false, "allow unauthenticated TCP clients full shell access")
	f.BoolVar(&cfg.Restore, "restore", true, "save and restore sessions and terminal snapshots")
	f.BoolVar(&cfg.ExitEmpty, "exit-empty", false, "exit when all clients and sessions are gone")
	f.Func("block-dir", "directory of trusted executable block plugins (repeatable)", func(v string) error { cfg.BlockDirs = append(cfg.BlockDirs, v); return nil })
	f.BoolVar(&cfg.PluginReload, "block-plugin-reload", false, "refresh executable block manifests after a change")
	f.BoolVar(&cfg.NoFS, "no-fs", false, "disable filesystem blocks")
	f.StringVar(&cfg.Dir, "state-dir", "", "private persistent state directory")
	f.StringVar(&cfg.ConfigFile, "config", config, "Lua configuration file")
	f.IntVar(&cfg.MaxSessions, "max-sessions", 64, "session limit (zero for unlimited)")
	f.IntVar(&cfg.MaxWindows, "max-windows", 64, "windows per session")
	f.IntVar(&cfg.MaxBlocks, "max-blocks", 1024, "total blocks")
	f.IntVar(&cfg.MaxPanes, "max-panes", 64, "panes per window")
	f.BoolVar(&cfg.TailnetAllowIdentified, "tailnet-allow-identified", false, "allow all identified peers through the system tailnet listener")
	f.BoolVar(&cfg.TailnetDenySelf, "tailnet-deny-self", false, "reject this host's own node on tailnet and tailnet-serve listeners")
	f.StringVar(&cfg.TailscaledSocket, "tailscaled-socket", "", "custom socket for the system tailnet service")
	tail := f.Bool("tailscale", false, "start the embedded tailnet listener")
	hostname := f.String("tailscale-hostname", "rootplex", "tailnet hostname")
	ctrl := f.String("tailscale-control-url", "", "tailnet control URL")
	members := f.Bool("tailscale-allow-tailnet-members", false, "admit other tailnet members permitted by ACLs")
	keyfile := f.String("tailscale-auth-key-file", "", "read enrollment key from file or - for stdin")
	var tags []any
	f.Func("tailscale-advertise-tag", "ACL tag (repeatable)", func(t string) error { tags = append(tags, t); return nil })
	if e := f.Parse(args); e != nil {
		return e
	}
	if f.NArg() > 0 {
		return fmt.Errorf("unexpected argument %s", f.Arg(0))
	}
	if filepath.IsAbs(endpoint) {
		endpoint = socketURL(endpoint)
	}
	cfg.Endpoints = append([]string{endpoint}, cfg.Endpoints...)
	mode, e := strconv.ParseUint(*perm, 8, 32)
	if e != nil || mode & ^uint64(0660) != 0 || mode&0600 != 0600 {
		return errors.New("invalid socket mode")
	}
	cfg.SocketMode = os.FileMode(mode)
	if cfg.Dir == "" {
		cfg.Dir = stateDir(base, endpoint)
	}
	if min(cfg.MaxSessions, cfg.MaxBlocks, cfg.MaxWindows, cfg.MaxPanes) < 0 {
		return errors.New("resource limits cannot be negative")
	}
	if detach {
		if listening(endpoint) {
			return errors.New("server already running")
		}
		if *keyfile == "-" {
			return errors.New("stdin enrollment requires server run")
		}
		bin, e := os.Executable()
		if e != nil {
			return e
		}
		dir, e := server.OpenStateDir(cfg.Dir, true)
		if e != nil {
			return e
		}
		defer dir.Close()
		log, e := server.OpenStateFile(dir, "server.log", os.O_CREATE|os.O_APPEND|os.O_WRONLY)
		if e != nil {
			return e
		}
		defer log.Close()
		receiver, sender, e := os.Pipe()
		if e != nil {
			return e
		}
		defer receiver.Close()
		defer sender.Close()
		cmd := exec.Command(bin, append([]string{"server", "run", "--listen", endpoint}, args...)...)
		cmd.ExtraFiles = []*os.File{sender}
		cmd.Env = append(os.Environ(), "ROOTPLEX_START_PIPE=3")
		cmd.Stdout = log
		cmd.Stderr = log
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if e = cmd.Start(); e != nil {
			return e
		}
		sender.Close()
		// A listening socket can precede config validation, plugin discovery,
		// session restoration and network setup. Wait for all of them.
		if err := receiver.SetReadDeadline(time.Now().Add(60 * time.Second)); err != nil {
			return err
		}
		var ack [1]byte
		if _, err := io.ReadFull(receiver, ack[:]); err != nil || ack[0] != 1 {
			cmd.Process.Signal(syscall.SIGTERM)
			cmd.Wait()
			return fmt.Errorf("startup failed, see %s", log.Name())
		}
		return cmd.Process.Release()
	}
	if os.Getenv("ROOTPLEX_START_PIPE") == "3" {
		os.Unsetenv("ROOTPLEX_START_PIPE")
		file := os.NewFile(3, "startup notification")
		if info, err := file.Stat(); err != nil || info.Mode()&os.ModeNamedPipe == 0 {
			return errors.New("missing startup pipe")
		}
		syscall.CloseOnExec(3)
		defer file.Close()
		cfg.Ready = func() error { _, err := file.Write([]byte{1}); file.Close(); return err }
	}
	if *tail {
		cfg.Tail = server.M{"hostname": *hostname, "control_url": *ctrl, "allow_tailnet_members": *members, "advertise_tags": tags}
		if *keyfile != "" {
			key, err := enrollmentKey(*keyfile)
			if err != nil {
				return err
			}
			cfg.Tail["auth_key"] = key
		}
	}
	signals := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if _, err := unix.IoctlGetWinsize(int(os.Stdin.Fd()), unix.TIOCGWINSZ); err == nil && !signal.Ignored(syscall.SIGHUP) {
		signals = append(signals, syscall.SIGHUP)
	} else {
		// Detached launchers can additionally use SIGHUP for log rotation.
		hup := make(chan os.Signal, 1)
		signal.Notify(hup, syscall.SIGHUP)
		defer signal.Stop(hup)
	}
	cleanup, err := logOptions.configure(cfg.Dir)
	if err != nil {
		return err
	}
	defer cleanup()
	ctx, stop := signal.NotifyContext(context.Background(), signals...)
	defer stop()
	if extra != nil {
		ready := cfg.Ready
		var closeListener func()
		cfg.Ready = func() error {
			var err error
			closeListener, err = extra(ctx, endpoint)
			if err == nil && ready != nil {
				err = ready()
			}
			return err
		}
		defer func() {
			if closeListener != nil {
				closeListener()
			}
		}()
	}
	return server.Run(ctx, cfg)
}
