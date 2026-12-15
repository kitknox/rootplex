package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"math"
	"net"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/kitknox/rootplex/internal/server"
)

type logOptions struct {
	level                   slog.Level
	explicit, verbose, json bool
	maxSize                 int64
}

func installLogFlags(f *flag.FlagSet) *logOptions {
	o := &logOptions{maxSize: 50 << 20}
	for _, name := range []string{"v", "verbose"} {
		if f.Lookup(name) == nil {
			f.BoolVar(&o.verbose, name, false, "enable debug logging unless --log-level is set")
		}
	}
	f.Func("log-format", "write text or json (default text)", func(s string) error {
		if s != "text" && s != "json" {
			return errors.New("expected text or json")
		}
		o.json = s == "json"
		return nil
	})
	f.Func("log-level", "minimum severity, debug, info, warn or error (default info)", func(s string) error {
		switch strings.ToLower(s) {
		case "debug", "info", "warn", "error":
			o.explicit = true
			return o.level.UnmarshalText([]byte(s))
		default:
			return errors.New("expected debug, info, warn or error")
		}
	})
	f.Func("log-max-size", "clear the detached log before exceeding this size (default 50MiB, 0 disables)", func(s string) error {
		mult := int64(1)
		for i, suffix := range []string{"KiB", "MiB", "GiB"} {
			if strings.HasSuffix(s, suffix) {
				mult <<= (i + 1) * 10
				s = strings.TrimSuffix(s, suffix)
				break
			}
		}
		if mult == 1 {
			s = strings.TrimSuffix(s, "B")
		}
		n, err := strconv.ParseUint(s, 10, 63)
		if err != nil || int64(n) > math.MaxInt64/mult {
			return errors.New("expected a nonnegative size in bytes, KiB, MiB or GiB")
		}
		o.maxSize = int64(n) * mult
		return nil
	})
	return o
}

// Only manage a private file opened by the detached launcher. In particular,
// never truncate a terminal, a pipe, or an unrelated shell redirect.
type managedLog struct {
	mu                sync.Mutex
	file, stdout, dir *os.File
	maxSize           int64
}

func sameLog(dir *os.File, info os.FileInfo) (bool, error) {
	var current unix.Stat_t
	if err := unix.Fstatat(int(dir.Fd()), "server.log", &current, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return false, err
	}
	open := info.Sys().(*syscall.Stat_t)
	return current.Dev == open.Dev && current.Ino == open.Ino, nil
}

func (l *managedLog) matches() bool {
	info, err := l.file.Stat()
	if err != nil || !server.PrivateStateFile(info) {
		return false
	}
	match, err := sameLog(l.dir, info)
	return err == nil && match
}

func (l *managedLog) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.maxSize > 0 {
		info, err := l.file.Stat()
		if err != nil {
			return 0, err
		}
		if info.Size() > 0 && info.Size() > l.maxSize-int64(len(b)) && l.matches() {
			if err := l.file.Truncate(0); err != nil {
				return 0, err
			}
		}
	}
	// Keep individual records intact even if a single event exceeds the cap.
	return l.file.Write(b)
}

func (l *managedLog) reopen() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	next, err := server.OpenStateFile(l.dir, "server.log", os.O_WRONLY|os.O_APPEND|os.O_CREATE)
	if err != nil {
		return err
	}
	defer next.Close()
	// Update the process descriptors too, so runtime diagnostics follow rotation.
	if err := unix.Dup2(int(next.Fd()), int(l.file.Fd())); err != nil {
		return err
	}
	if l.stdout != nil {
		return unix.Dup2(int(next.Fd()), int(l.stdout.Fd()))
	}
	return nil
}

func (o *logOptions) configure(base string) (func(), error) {
	dir, err := server.OpenStateDir(base, true)
	if err != nil {
		return nil, err
	}
	level := o.level
	if o.verbose && !o.explicit {
		level = slog.LevelDebug
	}
	var out io.Writer = os.Stderr
	stop := func() {}
	l := &managedLog{file: os.Stderr, dir: dir, maxSize: o.maxSize}
	if l.matches() {
		if stdout, err := os.Stdout.Stat(); err == nil {
			if stderr, err := os.Stderr.Stat(); err == nil && os.SameFile(stdout, stderr) {
				l.stdout = os.Stdout
			}
		}
		out = l
		hup := make(chan os.Signal, 1)
		done := make(chan struct{})
		signal.Notify(hup, syscall.SIGHUP)
		go func() {
			defer close(done)
			for range hup {
				if err := l.reopen(); err != nil {
					slog.Error("Failed to reopen the server log", "error", err)
				}
			}
		}()
		stop = func() {
			signal.Stop(hup)
			close(hup)
			<-done
		}
	}
	opts := &slog.HandlerOptions{Level: level}
	var handler slog.Handler = slog.NewTextHandler(out, opts)
	if o.json {
		handler = slog.NewJSONHandler(out, opts)
	}
	prev, writer, flags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(handler))
	return func() {
		stop()
		dir.Close()
		slog.SetDefault(prev)
		log.SetOutput(writer)
		log.SetFlags(flags)
	}, nil
}

func serverLogs(endpoint, dir string, args []string) error {
	f := flag.NewFlagSet("rootplex server logs", flag.ContinueOnError)
	f.StringVar(&dir, "state-dir", dir, "read the log in this server state directory")
	lines := f.Int("lines", 200, "number of recent lines to print")
	f.IntVar(lines, "n", 200, "number of recent lines to print")
	all := f.Bool("all", false, "read the entire current log")
	follow := f.Bool("follow", false, "show new output until the server stops")
	// flag accepts -n 10 and -n=10. The CLI also accepts -n10.
	for i, arg := range args {
		if arg == "--" {
			break
		}
		if len(arg) > 2 && strings.HasPrefix(arg, "-n") && arg[2] >= '0' && arg[2] <= '9' {
			args[i] = "-n=" + arg[2:]
		}
	}
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", f.Arg(0))
	}
	if *lines <= 0 {
		return errors.New("--lines must be positive")
	}
	nSet := false
	f.Visit(func(flag *flag.Flag) {
		if flag.Name == "lines" || flag.Name == "n" {
			nSet = true
		}
	})
	if *all {
		if nSet {
			return errors.New("--all and --lines are mutually exclusive")
		}
		*lines = 0
	}
	if u, err := url.Parse(endpoint); err == nil && (u.Scheme == "http" || u.Scheme == "tcp" || u.Scheme == "https") {
		h := u.Hostname()
		ip := net.ParseIP(h)
		if h != "" && h != "localhost" && !ip.IsLoopback() && !ip.IsUnspecified() {
			return errors.New("server logs are only available on the server host")
		}
	}
	return readServerLog(dir, *lines, *follow, os.Stdout)
}

// Search backwards in fixed-size windows, ignoring the optional final newline.
func logStart(file *os.File, size int64, lines int) (int64, error) {
	if lines == 0 {
		return 0, nil
	}
	buf := make([]byte, 32<<10)
	for end := size; end > 0; {
		start := max(0, end-int64(len(buf)))
		chunk := buf[:end-start]
		if _, err := file.ReadAt(chunk, start); err != nil {
			return 0, err
		}
		for i := len(chunk) - 1; i >= 0; i-- {
			if chunk[i] == '\n' && start+int64(i) != size-1 {
				lines--
				if lines == 0 {
					return start + int64(i) + 1, nil
				}
			}
		}
		end = start
	}
	return 0, nil
}

// Follow the same advisory lock as server.Run, without opening a control
// connection that could keep an idle server alive.
func serverHoldingLock(dir *os.File) (bool, error) {
	lock, err := server.OpenStateFile(dir, "lock", os.O_RDONLY)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer lock.Close()
	err = unix.Flock(int(lock.Fd()), unix.LOCK_SH|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return true, nil
	}
	return false, err
}

func readServerLog(base string, lines int, follow bool, out io.Writer) error {
	dir, err := server.OpenStateDir(base, false)
	if err != nil {
		return err
	}
	defer dir.Close()
	var file *os.File
	defer func() {
		if file != nil {
			file.Close()
		}
	}()
	var offset int64
	var marker []byte
	for {
		if follow {
			running, err := serverHoldingLock(dir)
			if err != nil {
				return err
			}
			follow = running
		}
		if file == nil {
			next, err := server.OpenStateFile(dir, "server.log", os.O_RDONLY)
			if err != nil {
				return fmt.Errorf("opening the log created by rootplex server start: %w", err)
			}
			file = next
		}
		info, err := file.Stat()
		if err != nil {
			return err
		}
		if !server.PrivateStateFile(info) {
			// An atomic replacement can leave the old descriptor unlinked.
			match, err := sameLog(dir, info)
			if err == nil && !match {
				file.Close()
				file, offset, marker = nil, 0, nil
				continue
			}
			if errors.Is(err, os.ErrNotExist) && info.Sys().(*syscall.Stat_t).Nlink == 0 {
				if !follow {
					return nil
				}
				// Rotation may unlink the old log before the server
				// reopens it. Recheck the lock without reading stale data.
				time.Sleep(200 * time.Millisecond)
				continue
			}
			return errors.New("expected a private server log")
		}
		size := info.Size()
		if lines > 0 {
			offset, err = logStart(file, size, lines)
			if err != nil {
				return err
			}
			lines = 0
		}
		// Detect copy-truncate even when the file has already grown past
		// the previous offset before our next poll.
		if len(marker) > 0 {
			var check [64]byte
			n, _ := file.ReadAt(check[:len(marker)], offset-int64(len(marker)))
			if !bytes.Equal(marker, check[:n]) {
				offset = 0
				marker = nil
			}
		}
		if size < offset {
			offset = 0
		}
		if size > offset {
			// Capture the marker before writing to a potentially slow pipe.
			// Another process can replace the contents as soon as it reads.
			if follow {
				marker = make([]byte, min(size, 64))
				if _, err = file.ReadAt(marker, size-int64(len(marker))); err != nil {
					marker = nil
				}
			}
			n, err := io.Copy(out, io.NewSectionReader(file, offset, size-offset))
			if err != nil {
				return err
			}
			offset += n
			if offset != size {
				marker = nil
			}
		}
		match, err := sameLog(dir, info)
		if err == nil && !match {
			file.Close()
			file = nil
			offset = 0
			marker = nil
			continue
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if !follow {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
}
