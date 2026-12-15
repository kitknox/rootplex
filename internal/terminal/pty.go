package terminal

/*
#cgo linux LDFLAGS: -lutil
#ifdef __APPLE__
#include <util.h>
#else
#include <pty.h>
#endif
#include <sys/ioctl.h>
#include <termios.h>
#include <unistd.h>

static int pty_open(int *master, int *slave, struct winsize size) {
    return openpty(master,slave,NULL,NULL,&size);
}
static int pty_resize(int master, struct winsize size) {
    return ioctl(master,TIOCSWINSZ,&size);
}
static int pty_input_mode(int fd) {
    struct termios attrs;
    if (tcgetattr(fd,&attrs)<0) return -1;
    return attrs.c_lflag & (ECHO|ICANON|ISIG);
}
*/
import "C"

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/kitknox/rootplex/internal/setup"
)

func (s geometry) winsize() C.struct_winsize {
	return C.struct_winsize{ws_col: C.ushort(s.cols), ws_row: C.ushort(s.rows),
		ws_xpixel: C.ushort(min(s.cols*s.width, 65535)), ws_ypixel: C.ushort(min(s.rows*s.height, 65535))}
}

func openPTY(size geometry) (master, slave *os.File, err error) {
	var a, b C.int
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	if r, err := C.pty_open(&a, &b, size.winsize()); r < 0 {
		return nil, nil, err
	}
	syscall.CloseOnExec(int(a))
	syscall.CloseOnExec(int(b))
	// Nonblocking at the OS level lets os.File interrupt reads and writes
	// when the block closes, even if grandchildren still hold the slave.
	if err = syscall.SetNonblock(int(a), true); err != nil {
		syscall.Close(int(a))
		syscall.Close(int(b))
		return nil, nil, err
	}
	return os.NewFile(uintptr(a), "pty"), os.NewFile(uintptr(b), "tty"), nil
}

// These descriptor operations all run under t.mu, excluding Close.
func (t *Terminal) setWinsize(s geometry) error {
	if r, err := C.pty_resize(t.fd, s.winsize()); r < 0 {
		return err
	}
	return nil
}

func (t *Terminal) inputMode() (object, error) {
	mode, err := C.pty_input_mode(t.fd)
	if mode < 0 {
		return nil, err
	}
	return object{"canonical": mode&C.ICANON != 0, "signals": mode&C.ISIG != 0, "echo": mode&C.ECHO != 0}, nil
}

func ttyPath(slave *os.File) string {
	var path [1024]C.char
	if C.ttyname_r(C.int(slave.Fd()), &path[0], C.size_t(len(path))) != 0 {
		return ""
	}
	return C.GoString(&path[0])
}

func (t *Terminal) foregroundPID() int {
	return int(C.tcgetpgrp(t.fd))
}

func stringsOf(v any) ([]string, error) {
	switch x := v.(type) {
	case nil:
		return nil, nil
	case []string:
		return x, nil
	case []any:
		a := make([]string, len(x))
		for i, v := range x {
			s, ok := v.(string)
			if !ok {
				return nil, errors.New("expected an array of strings")
			}
			a[i] = s
		}
		return a, nil
	default:
		return nil, errors.New("expected an array of strings")
	}
}

func command(opts Options) (*exec.Cmd, string, error) {
	args := opts.Args
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, "", err
	}
	cwd, _ := args["cwd"].(string)
	if cwd == "~" || strings.HasPrefix(cwd, "~/") {
		cwd = filepath.Join(home, cwd[1:])
	}
	if info, err := os.Stat(cwd); err != nil || !info.IsDir() || syscall.Access(cwd, 1) != nil {
		if opts.Resume {
			return nil, "", errors.New("resume working directory unavailable")
		}
		cwd = home
	}
	cwd, err = filepath.Abs(cwd)
	if err != nil {
		return nil, "", err
	}
	shell, _ := args["shell"].(string)
	defaultShell := os.Getenv("SHELL")
	if defaultShell == "" {
		defaultShell = "/bin/sh"
	}
	if shell == "" {
		shell = defaultShell
	}
	cmd, err := stringsOf(args["command"])
	if err != nil {
		return nil, "", err
	}
	extra, err := stringsOf(args["args"])
	if err != nil {
		return nil, "", err
	}
	prepend, err := stringsOf(args["path_prepend"])
	if err != nil {
		return nil, "", err
	}
	env := map[string]string{}
	for _, e := range os.Environ() {
		key, value, _ := strings.Cut(e, "=")
		env[key] = value
	}
	overrides, _ := args["env"].(object)
	// A relaunch uses only the approved environment and the pane's
	// agent routing. Never replay its other original launch options.
	if opts.Resume {
		delete(env, "SSH_AUTH_SOCK")
		settings, _ := opts.PaneOptions["env"].(object)
		if agent, ok := settings["SSH_AUTH_SOCK"].(string); ok {
			env["SSH_AUTH_SOCK"] = agent
		}
	}
	for key, v := range overrides {
		if key == "" || strings.ContainsAny(key, "=\x00") {
			return nil, "", errors.New("invalid environment name")
		}
		switch v.(type) {
		case string, float64, int:
			env[key] = fmt.Sprint(v)
		default:
			if v == nil || v == false {
				delete(env, key)
			} else {
				return nil, "", fmt.Errorf("invalid value for %s", key)
			}
		}
	}
	term := setup.Term(env["HOME"], env["ROOTPLEX_TERM"])
	for key := range env {
		if strings.HasPrefix(key, "REX_") || strings.HasPrefix(key, "ROOTPLEX_") || strings.HasPrefix(key, "GHOSTTY_") {
			delete(env, key)
		}
	}
	for _, key := range []string{"OSC7577_TOKEN", "TMUX", "TMUX_PANE", "STY", "TERM_SESSION_ID", "TERM_PROGRAM_VERSION", "ITERM_SESSION_ID", "TERMINFO"} {
		delete(env, key)
	}
	// Keep explicit pane entries ahead of the server's own CLI directory.
	path := filepath.SplitList(env["PATH"])
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		env["ROOTPLEX_BIN_DIR"] = dir
		// A colon in a directory name would introduce unrelated search paths.
		if !strings.Contains(dir, ":") && !slices.Contains(prepend, dir) {
			path = slices.DeleteFunc(path, func(p string) bool { return p == dir })
			prepend = slices.Concat(prepend, []string{dir})
		}
	}
	if len(prepend) > 0 {
		env["PATH"] = strings.Join(slices.Concat(prepend, path), ":")
	}
	env["SHELL"] = shell
	env["TERM"] = term
	env["COLORTERM"] = "truecolor"
	env["TERM_PROGRAM"] = setup.TermProgram()
	env["PWD"] = cwd
	for _, prefix := range []string{"REX_", "ROOTPLEX_"} {
		env[prefix+"SESSION_ID"] = opts.SessionID
		env[prefix+"BLOCK_ID"] = opts.BlockID
		if opts.Server != "" {
			env[prefix+"SERVER"] = opts.Server
		}
	}
	var argv []string
	switch {
	case len(cmd) > 0 && len(extra) > 0:
		return nil, "", errors.New("command and args are mutually exclusive")
	case shell == "none":
		if len(cmd) == 0 {
			return nil, "", errors.New("command is required with shell none")
		}
		argv = cmd
		env["SHELL"] = defaultShell
	case len(extra) > 0:
		argv = append([]string{shell}, extra...)
	default:
		argv = []string{shell}
		if args["login"] != false {
			argv = append(argv, "-l")
		}
		if len(cmd) > 0 {
			if args["interactive"] == true {
				argv = append(argv, "-i")
			}
			// Pass command elements as positional arguments. Never assemble
			// argv as executable shell text.
			if filepath.Base(shell) == "fish" {
				argv = append(argv, "-c", "exec $argv", "--")
			} else {
				argv = append(argv, "-c", "exec \"$@\"", "rootplex")
			}
			argv = append(argv, cmd...)
		}
	}
	program := argv[0]
	if !strings.Contains(program, "/") {
		found := ""
		for _, dir := range filepath.SplitList(env["PATH"]) {
			if !filepath.IsAbs(dir) {
				continue
			}
			candidate := filepath.Join(dir, program)
			if fi, e := os.Stat(candidate); e == nil && fi.Mode().IsRegular() && syscall.Access(candidate, 1) == nil {
				found = candidate
				break
			}
		}
		if found == "" {
			return nil, "", fmt.Errorf("%s: executable not found in PATH", program)
		}
		program = found
	}
	c := &exec.Cmd{Path: program, Args: argv, Dir: cwd, SysProcAttr: &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}}
	for k, v := range env {
		c.Env = append(c.Env, k+"="+v)
	}
	return c, env["HOME"], nil
}

type ptyFD = C.int
