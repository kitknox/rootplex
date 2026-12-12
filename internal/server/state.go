package server

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

// OpenStateDir never changes permissions on a directory chosen by the user.
// Keep existing flat layouts in place. In a shared base, start fresh state
// under a private child and keep using it even if the base later becomes
// private. Only the explicitly supplied base may itself be a symlink.
func OpenStateDir(base string, create bool) (*os.File, error) {
	if create {
		if err := os.MkdirAll(base, 0700); err != nil {
			return nil, err
		}
	}
	dir, err := os.OpenFile(base, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	selected, err := selectStateDir(dir, create)
	if selected != dir {
		dir.Close()
	}
	return selected, err
}

func selectStateDir(dir *os.File, create bool) (*os.File, error) {
	info, err := dir.Stat()
	if err != nil {
		return nil, err
	}
	child := fmt.Sprintf(".rootplex-%d", os.Geteuid())
	var st unix.Stat_t
	err = unix.Fstatat(int(dir.Fd()), child, &st, unix.AT_SYMLINK_NOFOLLOW)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	nested := err == nil
	owned := int(info.Sys().(*syscall.Stat_t).Uid) == os.Geteuid()
	if !nested && owned && info.Mode().Perm()&0077 == 0 {
		return dir, nil
	}
	// A lock alone does not identify an old installation. Do not choose
	// between two different sets of state or silently bypass unsafe files.
	for _, name := range []string{"host.json", "sessions.json", "pairing.json", "hosts.json", "tailscale.json", "server.log", "tsnet"} {
		var existing *os.File
		if name == "tsnet" {
			existing, err = privateStateChild(dir, name, false)
		} else {
			existing, err = OpenStateFile(dir, name, os.O_RDONLY)
		}
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		existing.Close()
		if nested {
			return nil, fmt.Errorf("ambiguous state directory %s, specify the intended private directory", dir.Name())
		}
		// An administrator may own the base of an existing installation.
		// Every file still needs to be private to the server account.
		return dir, nil
	}
	return privateStateChild(dir, child, create && !nested)
}

func privateStateChild(dir *os.File, name string, create bool) (*os.File, error) {
	if create {
		if err := unix.Mkdirat(int(dir.Fd()), name, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	return openStateAt(dir, name, os.O_RDONLY|unix.O_DIRECTORY)
}

// PrivateStateFile checks an open file before accessing its contents.
func PrivateStateFile(info os.FileInfo) bool {
	if info == nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return false
	}
	stat := info.Sys().(*syscall.Stat_t)
	return stat.Nlink == 1 && int(stat.Uid) == os.Geteuid()
}

// OpenStateFile opens a single state or log file relative to the directory
// selected at startup. Never truncate before checking the open descriptor.
func OpenStateFile(dir *os.File, name string, flags int) (*os.File, error) {
	if !filepath.IsLocal(name) || filepath.Base(name) != name || flags&(os.O_TRUNC|unix.O_DIRECTORY) != 0 {
		return nil, errors.New("invalid state file request")
	}
	return openStateAt(dir, name, flags)
}

func openStateAt(dir *os.File, name string, flags int) (*os.File, error) {
	path := filepath.Join(dir.Name(), name)
	fd, err := unix.Openat(int(dir.Fd()), name, flags|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY, 0600)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
	info, err := f.Stat()
	if err == nil {
		if flags&unix.O_DIRECTORY != 0 {
			if info.Mode().Perm()&0077 == 0 && int(info.Sys().(*syscall.Stat_t).Uid) == os.Geteuid() {
				return f, nil
			}
		} else if PrivateStateFile(info) {
			return f, nil
		}
		err = fmt.Errorf("%s must be private and owned by the server account", path)
	}
	f.Close()
	return nil, err
}

// Run pins the selected directory for the lifetime of the server. A
// standalone store uses its configured directory directly.
func (s *Server) stateDirectory() (*os.File, func(), error) {
	if s.stateDir != nil {
		return s.stateDir, func() {}, nil
	}
	dir, err := os.OpenFile(s.cfg.Dir, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	return dir, func() { dir.Close() }, nil
}

func (s *Server) openState(name string) (*os.File, error) {
	dir, closeDir, err := s.stateDirectory()
	if err != nil {
		return nil, err
	}
	defer closeDir()
	return OpenStateFile(dir, name, os.O_RDONLY)
}

func (s *Server) write(name string, v any) error {
	dir, closeDir, err := s.stateDirectory()
	if err != nil {
		return err
	}
	defer closeDir()
	// Prevent another user from replacing a temporary file by name in a
	// legacy directory that allows other writers.
	stage := dir
	info, err := dir.Stat()
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0022 != 0 {
		stage, err = privateStateChild(dir, ".rootplex-staging", true)
		if err != nil {
			return err
		}
		defer stage.Close()
	}
	tmp := ".new-" + rand.Text()
	f, err := OpenStateFile(stage, tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		return err
	}
	defer unix.Unlinkat(int(stage.Fd()), tmp, 0)
	if err = json.NewEncoder(f).Encode(v); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if previous, err := OpenStateFile(dir, name, os.O_RDONLY); err == nil {
		previous.Close()
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return unix.Renameat(int(stage.Fd()), tmp, int(dir.Fd()), name)
}
