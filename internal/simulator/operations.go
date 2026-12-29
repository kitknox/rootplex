package simulator

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type Request struct {
	Action, Display string
	Args            []string
	Flags, Env      map[string]string
}

func (r Request) duration(key string, fallback, limit time.Duration) (time.Duration, error) {
	s, ok := r.Flags[key]
	if !ok {
		return fallback, nil
	}
	t, e := time.ParseDuration(s)
	if e != nil || t <= 0 || t > limit {
		return 0, fmt.Errorf("--%s expects a positive duration up to %s", key, limit)
	}
	return t, nil
}
func (d Device) Run(r Request) error {
	if err := d.CheckDisplay(r.Display); err != nil {
		return err
	}
	if r.Action == "view" {
		if err := d.Boot(); err != nil {
			return err
		}
	}
	a := r.Args
	args := []string{"simctl", r.Action, d.UDID}
	var env []string
	switch r.Action {
	case "install", "openurl", "terminate", "uninstall", "location", "privacy", "push":
	case "apps":
		args[1] = "listapps"
	case "launch", "relaunch":
		args = []string{"simctl", "launch"}
		if r.Action == "relaunch" {
			args = append(args, "--terminate-running-process")
		}
		args = append(args, d.UDID)
		for k, v := range r.Env {
			env = append(env, "SIMCTL_CHILD_"+k+"="+v)
		}
	case "contrast", "appearance", "content-size":
		args = []string{"simctl", "ui", d.UDID, map[string]string{"contrast": "increase_contrast", "appearance": "appearance", "content-size": "content_size"}[r.Action]}
	case "biometrics", "shake", "orientation":
		group, action := "simulate", r.Action
		switch action {
		case "orientation":
			action = "get"
			group = "orientation"
			if len(a) > 0 && a[0] != "get" {
				action = "set"
			} else {
				a = nil
			}
		case "biometrics":
			switch a[0] {
			case "status":
				group = "settings"
				a = nil
			case "enable", "disable":
				group = "settings"
				a = []string{"--" + a[0]}
			case "success", "failure":
				a = []string{"--" + a[0]}
			default:
				return errors.New("expected status, enable, disable, success or failure")
			}
		}
		args = []string{"devicectl", "device", group, action, "-d", d.UDID}
	case "boot":
		return d.waitBoot()
	case "restart":
		return d.restart()
	case "logs", "record":
		return d.stream(r)
	case "crashes":
		return d.crashes(a)
	default:
		return d.native(r)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/xcrun", append(args, a...)...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = append(os.Environ(), env...)
	if r.Action == "push" && a[1] == "-" {
		cmd.Stdin = os.Stdin
	}
	return cmd.Run()
}

func (d Device) stream(r Request) error {
	args := []string{"simctl", "spawn", d.UDID, "log", "stream", "--style", "compact"}
	if r.Action == "record" {
		args = []string{"simctl", "io", d.UDID, "recordVideo", "--codec=h264", r.Args[0]}
	} else if len(r.Args) > 0 {
		args = append(args, "--predicate", r.Args[0])
	}
	duration, err := r.duration("duration", 0, 24*time.Hour)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if duration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, duration)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/xcrun", args...)
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 10 * time.Second
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	err = cmd.Run()
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		return nil
	}
	return err
}

func (d Device) crashes(args []string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	dirs := []string{
		filepath.Join(home, "Library/Developer/CoreSimulator/Devices", d.UDID, "data/Library/Logs/CrashReporter"),
		filepath.Join(home, "Library/Logs/DiagnosticReports"),
	}
	for i, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			name := entry.Name()
			if !entry.Type().IsRegular() || (len(args) > 0 && args[0] != name) || !(strings.HasSuffix(name, ".ips") || strings.HasSuffix(name, ".crash")) {
				continue
			}
			file, err := os.Open(filepath.Join(dir, name))
			if err != nil {
				continue
			}
			if i == 1 {
				// Host reports include the simulator UDID in the process path or coalition.
				header, e := io.ReadAll(io.LimitReader(file, 32<<10))
				if e != nil || !d.ownsReport(header) {
					file.Close()
					continue
				}
				if _, err = file.Seek(0, 0); err != nil {
					file.Close()
					return err
				}
			}
			if len(args) > 0 {
				_, err = io.Copy(os.Stdout, file)
				file.Close()
				return err
			}
			file.Close()
			fmt.Println(name)
		}
	}
	if len(args) > 0 {
		return errors.New("report not found for this simulator")
	}
	return nil
}

func (d Device) ownsReport(header []byte) bool {
	header = bytes.ReplaceAll(header, []byte(`\/`), []byte("/"))
	return bytes.Contains(header, []byte("/CoreSimulator/Devices/"+d.UDID+"/")) || bytes.Contains(header, []byte("com.apple.CoreSimulator.SimDevice."+d.UDID+`"`))
}

func (r Request) count() (int, error) {
	if s, ok := r.Flags["count"]; ok {
		n, e := strconv.Atoi(s)
		if e != nil || n < 1 || n > 10 {
			return 0, errors.New("--count must be 1–10")
		}
		return n, nil
	}
	return 1, nil
}
