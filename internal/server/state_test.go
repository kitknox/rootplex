package server

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestStateLayout(t *testing.T) {
	for _, mode := range []os.FileMode{0700, 0755, 0770, 0777} {
		t.Run(fmt.Sprintf("%04o", mode), func(t *testing.T) {
			base := t.TempDir()
			if err := os.Chmod(base, mode); err != nil {
				t.Fatal(err)
			}
			alias := filepath.Join(t.TempDir(), "state")
			if err := os.Symlink(base, alias); err != nil {
				t.Fatal(err)
			}
			dir, err := OpenStateDir(alias, true)
			if err != nil {
				t.Fatal(err)
			}
			defer dir.Close()
			if (dir.Name() == alias) != (mode == 0700) {
				t.Fatalf("unexpected state path %s", dir.Name())
			}
			if info, err := os.Stat(base); err != nil || info.Mode().Perm() != mode {
				t.Fatal("changed base mode", err)
			}
			info, err := dir.Stat()
			if err != nil || info.Mode().Perm() != 0700 {
				t.Fatal("state directory is not private", err)
			}
			s := newServer(Config{Dir: dir.Name(), Restore: true})
			s.stateDir = dir
			if err := s.load(); err != nil {
				t.Fatal(err)
			}
			defer s.shutdown()
			if err := s.save(); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"host.json", "sessions.json"} {
				fi, err := os.Stat(filepath.Join(dir.Name(), name))
				if err != nil || fi.Mode().Perm() != 0600 {
					t.Fatalf("expected private %s: %v", name, err)
				}
			}
			if err := os.Chmod(base, 0700); err != nil {
				t.Fatal(err)
			}
			next, err := OpenStateDir(base, false)
			if err != nil {
				t.Fatal(err)
			}
			defer next.Close()
			if fi, err := next.Stat(); err != nil || !os.SameFile(fi, info) {
				t.Fatal("lost existing layout after a base mode change", err)
			}
		})
	}
}

func TestStateLegacyLayout(t *testing.T) {
	base := t.TempDir()
	cfg := Config{Dir: base, Restore: true}
	first := newServer(cfg)
	if err := first.write("host.json", first.host); err != nil {
		t.Fatal(err)
	}
	host, err := os.Stat(filepath.Join(base, "host.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := first.save(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(base, 0777); err != nil {
		t.Fatal(err)
	}
	dir, err := OpenStateDir(base, true)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if dir.Name() != base {
		t.Fatal("hid existing state")
	}
	s := newServer(cfg)
	s.stateDir = dir
	if err := s.load(); err != nil {
		t.Fatal(err)
	}
	defer s.shutdown()
	if first.host != s.host {
		t.Fatal("lost host identity")
	}
	if current, err := os.Stat(filepath.Join(base, "host.json")); err != nil || !os.SameFile(host, current) {
		t.Fatal("replaced an existing identity", err)
	}
	if err := s.save(); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(base); err != nil || info.Mode().Perm() != 0777 {
		t.Fatal("changed shared directory mode", err)
	}
}

func TestStateDirectorySwap(t *testing.T) {
	base := t.TempDir()
	if err := os.Chmod(base, 0777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "lock"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	dir, err := OpenStateDir(base, true)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if dir.Name() == base {
		t.Fatal("stale lock selected shared state")
	}
	moved, other := filepath.Join(base, "moved"), t.TempDir()
	if err := os.Rename(dir.Name(), moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, dir.Name()); err != nil {
		t.Fatal(err)
	}
	if replacement, err := OpenStateDir(base, true); err == nil {
		replacement.Close()
		t.Fatal("followed replacement child")
	}
	s := newServer(Config{Dir: dir.Name()})
	s.stateDir = dir
	if err := s.write("pairing.json", M{"value": "local"}); err != nil {
		t.Fatal(err)
	}
	var got M
	if err := s.read("pairing.json", &got); err != nil || got["value"] != "local" {
		t.Fatal("lost pinned state", err)
	}
	if _, err := os.Stat(filepath.Join(other, "pairing.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("state leaked to replacement directory", err)
	}
}

func TestStateLockAndManagedDirectories(t *testing.T) {
	base := t.TempDir()
	if err := os.Chmod(base, 0700); err != nil {
		t.Fatal(err)
	}
	dir, err := OpenStateDir(base, false)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	target := t.TempDir()
	if err := os.Chmod(target, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(base, "tsnet")); err != nil {
		t.Fatal(err)
	}
	if child, err := privateStateChild(dir, "tsnet", true); err == nil {
		child.Close()
		t.Fatal("followed managed directory symlink")
	}
	if info, err := os.Stat(target); err != nil || info.Mode().Perm() != 0755 {
		t.Fatal("changed symlink target", err)
	}
	lock := filepath.Join(base, "lock")
	if err := unix.Mkfifo(lock, 0600); err != nil {
		t.Fatal(err)
	}
	if f, err := OpenStateFile(dir, "lock", os.O_CREATE|os.O_RDWR); err == nil {
		f.Close()
		t.Fatal("accepted a FIFO lock")
	}
}

func TestStateFilesRejectUnsafeEntries(t *testing.T) {
	for _, name := range []string{"host.json", "hosts.json", "pairing.json", "tailscale.json", "sessions.json"} {
		for _, kind := range []string{"shared", "symlink", "hardlink", "directory", "fifo"} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				dir := t.TempDir()
				path, other := filepath.Join(dir, name), filepath.Join(dir, "target")
				if err := os.WriteFile(other, []byte(`{"hosts":[]}`), 0600); err != nil {
					t.Fatal(err)
				}
				var err error
				switch kind {
				case "shared":
					if err = os.Rename(other, path); err == nil {
						err = os.Chmod(path, 0644)
					}
				case "symlink":
					err = os.Symlink(other, path)
				case "hardlink":
					err = os.Link(other, path)
				case "directory":
					err = os.Mkdir(path, 0700)
				case "fifo":
					err = unix.Mkfifo(path, 0600)
				}
				if err != nil {
					t.Fatal(err)
				}
				before, err := os.Lstat(path)
				if err != nil {
					t.Fatal(err)
				}
				s := newServer(Config{Dir: dir})
				if name == "hosts.json" {
					_, err = s.readHosts()
				} else {
					var dst M
					err = s.read(name, &dst)
				}
				if err == nil {
					t.Error("accepted unsafe state")
				}
				if err = s.write(name, M{}); err == nil {
					t.Error("replaced unsafe state")
				}
				if after, err := os.Lstat(path); err != nil || !os.SameFile(before, after) || before.Mode() != after.Mode() {
					t.Error("modified unsafe state")
				}
			})
		}
	}
}
