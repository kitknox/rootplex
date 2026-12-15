package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"io"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/kitknox/rootplex/internal/server"
)

func TestLogFlags(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  int64
	}{
		{"0", 0}, {"5B", 5}, {"1KiB", 1024}, {"7MiB", 7 << 20}, {"3GiB", 3 << 30},
		{"-1", -1}, {"32MB", -1}, {"8KiBB", -1}, {"8589934592GiB", -1},
	} {
		f := flag.NewFlagSet("test", flag.ContinueOnError)
		f.SetOutput(io.Discard)
		o := installLogFlags(f)
		if err := f.Parse([]string{"--log-max-size", tc.value}); (err == nil && o.maxSize != tc.want) || (err != nil && tc.want >= 0) {
			t.Errorf("%q: %d, %v", tc.value, o.maxSize, err)
		}
	}
	for _, arg := range []string{"--log-level=trace", "--log-format=raw"} {
		f := flag.NewFlagSet("test", flag.ContinueOnError)
		f.SetOutput(io.Discard)
		installLogFlags(f)
		if f.Parse([]string{arg}) == nil {
			t.Errorf("accepted %s", arg)
		}
	}
}

func openTestLog(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func logContents(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestLogConfig(t *testing.T) {
	dir := t.TempDir()
	prev := os.Stderr
	defer func() { os.Stderr = prev }()
	for _, path := range []string{"server.log", "other.log"} {
		// --log-max-size must never clear an unrelated stderr redirection.
		stderr := openTestLog(t, filepath.Join(dir, path))
		os.Stderr = stderr
		stderr.WriteString("old log\n")
		f := flag.NewFlagSet("test", flag.ContinueOnError)
		o := installLogFlags(f)
		if err := f.Parse([]string{"-v", "--log-level=warn", "--log-format=json", "--log-max-size=1"}); err != nil {
			t.Fatal(err)
		}
		cleanup, err := o.configure(dir)
		if err != nil {
			t.Fatal(err)
		}
		log.Print("hidden by level")
		slog.Warn("shown")
		cleanup()
		data := logContents(t, stderr.Name())
		record, hasPrefix := strings.CutPrefix(data, "old log\n")
		var obj map[string]any
		if hasPrefix != (path == "other.log") || json.Unmarshal([]byte(record), &obj) != nil || obj["msg"] != "shown" || obj["level"] != "WARN" {
			t.Errorf("%s: %s", path, data)
		}
	}
}

func TestLogReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.log")
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	l := &managedLog{file: openTestLog(t, path), stdout: openTestLog(t, path), dir: dir, maxSize: 6}
	io.WriteString(l, "before")
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	io.WriteString(l, "!")
	if err := os.Symlink(path+".old", path); err != nil {
		t.Fatal(err)
	}
	if l.reopen() == nil {
		t.Fatal("reopened a symlink")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := l.reopen(); err != nil {
		t.Fatal(err)
	}
	io.WriteString(l, "after")
	l.stdout.WriteString("!")
	if logContents(t, path+".old") != "before!" || logContents(t, path) != "after!" {
		t.Fatal("wrong output after reopen")
	}
	io.WriteString(l, "new")
	if logContents(t, path) != "new" {
		t.Fatal("did not clear the current log at the limit")
	}
}

func TestServerLogSharedBase(t *testing.T) {
	base := t.TempDir()
	if err := os.Chmod(base, 0777); err != nil {
		t.Fatal(err)
	}
	dir, err := server.OpenStateDir(base, true)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if dir.Name() == base {
		t.Fatal("log should be in a private child")
	}
	log, err := server.OpenStateFile(dir, "server.log", os.O_CREATE|os.O_APPEND|os.O_WRONLY)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	if _, err := log.WriteString("record\n"); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := readServerLog(base, 1, false, &out); err != nil || out.String() != "record\n" {
		t.Fatal("could not find the detached log", err)
	}
	out.Reset()
	if err := log.Chmod(0644); err != nil {
		t.Fatal(err)
	}
	if err := readServerLog(base, 1, false, &out); err == nil || out.Len() != 0 {
		t.Fatal("accepted a shared log", err)
	}
}

func TestServerLogTail(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "server.log")
	long := strings.Repeat("x", 1<<17)
	for _, tc := range []struct {
		in   string
		n    int
		want string
	}{
		{"", 1, ""}, {"a\nb\n", 1, "b\n"}, {"a\nb", 1, "b"}, {"a\n\n", 1, "\n"}, {"x\n", 3, "x\n"},
		{"a\nb", 0, "a\nb"}, {"skip\n" + long + "\nlast\n", 2, long + "\nlast\n"},
	} {
		if err := os.WriteFile(path, []byte(tc.in), 0600); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := readServerLog(dir, tc.n, false, &out); err != nil || out.String() != tc.want {
			t.Fatalf("n=%d got %d bytes, expected %d, %v", tc.n, out.Len(), len(tc.want), err)
		}
	}
	for _, args := range [][]string{{"-n", "0"}, {"--lines", "-1"}, {"--lines", "200", "--all"}, {"extra"}} {
		if err := serverLogs("unix:///tmp/test.sock", dir, args); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
	for _, args := range [][]string{{"-n", "1"}, {"--lines=1"}, {"--all"}, {}} {
		file := openTestLog(t, filepath.Join(t.TempDir(), "result"))
		prev := os.Stdout
		os.Stdout = file
		err := serverLogs("unix:///tmp/test.sock", "", append(args, "--state-dir", dir))
		os.Stdout = prev
		want := "last\n"
		if len(args) == 0 || args[0] == "--all" {
			want = logContents(t, path)
		}
		if err != nil || logContents(t, file.Name()) != want {
			t.Errorf("wrong output for %v, %v", args, err)
		}
	}
}

func TestLogFollow(t *testing.T) {
	dir := t.TempDir()
	lock := openTestLog(t, filepath.Join(dir, "lock"))
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "server.log")
	file := openTestLog(t, path)
	file.WriteString("skip\nstart\n")
	r, w := io.Pipe()
	defer r.Close()
	done := make(chan error, 1)
	go func() { err := readServerLog(dir, 1, true, w); w.CloseWithError(err); done <- err }()
	lines := make(chan string, 8)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(r)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
	}()
	check := func(want string) {
		t.Helper()
		select {
		case got := <-lines:
			if got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("missing %q", want)
		}
	}
	check("start")
	file.WriteString("appended\n")
	check("appended")
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("replacement\n"), 0600); err != nil {
		t.Fatal(err)
	}
	check("replacement")
	if err := os.WriteFile(path, []byte("longer than the previous file\n"), 0600); err != nil {
		t.Fatal(err)
	}
	check("longer than the previous file")
	if err := os.WriteFile(path+".new", []byte("atomic replacement\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
	check("atomic replacement")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	// Give the follower a polling interval with no directory entry.
	select {
	case err := <-done:
		t.Fatalf("exited before the log was recreated: %v", err)
	case <-time.After(350 * time.Millisecond):
	}
	if err := os.WriteFile(path, []byte("reopened\n"), 0600); err != nil {
		t.Fatal(err)
	}
	check("reopened")
	lock.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("follower did not stop")
	}
}
