// Package unixsocket publishes Unix listeners with their final permissions.
package unixsocket

import (
	"crypto/rand"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

type Listener struct {
	*net.UnixListener
	path string
	file os.FileInfo
	once sync.Once
}

func (l *Listener) Addr() net.Addr {
	return &net.UnixAddr{Net: "unix", Name: l.path}
}

func (l *Listener) Close() error {
	l.once.Do(func() { _ = Remove(l.path, l.file) })
	return l.UnixListener.Close()
}

// Remove leaves a replacement at path alone.
func Remove(path string, original os.FileInfo) error {
	current, err := os.Lstat(path)
	if err != nil || current.Mode()&os.ModeSocket == 0 || !os.SameFile(current, original) {
		return err
	}
	return os.Remove(path)
}

func privateDir(parent string) (string, os.FileInfo, error) {
	dir, err := os.MkdirTemp(parent, ".rp-")
	if err != nil {
		return "", nil, err
	}
	fi, err := os.Lstat(dir)
	if err == nil && (!fi.IsDir() || fi.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || fi.Mode().Perm()&0077 != 0) {
		err = os.ErrPermission
	}
	if err == nil && fi.Mode().Perm() != 0700 {
		// Restore owner access even under a umask that masks owner bits.
		err = restoreOwner(dir, fi)
	}
	if err != nil {
		unix.Rmdir(dir)
		return "", nil, err
	}
	return dir, fi, nil
}

// Listen binds behind a private directory before making the socket reachable.
// Linkat publishes on the same filesystem in one step and never replaces a
// competing listener. No process-wide umask change is needed.
func Listen(path string, mode os.FileMode) (*Listener, error) {
	const limit = len(syscall.RawSockaddrUnix{}.Path)
	if !filepath.IsAbs(path) || len(path) >= limit {
		return nil, &os.PathError{Op: "listen", Path: path, Err: syscall.EINVAL}
	}
	dir, original, err := privateDir(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer unix.Rmdir(dir)
	// Pin the private directory for chmod and publication. In a shared
	// parent another process could otherwise redirect these operations.
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return nil, err
	}
	before := original.Sys().(*syscall.Stat_t)
	if st.Mode&0777 != 0700 || st.Dev != before.Dev || st.Ino != before.Ino {
		return nil, os.ErrPermission
	}
	name := rand.Text()
	staged := filepath.Join(dir, name)
	bind := staged
	if len(bind) >= limit {
		// A short private alias keeps the staging suffix from reducing
		// the length available to the caller, even on another volume.
		short, _, err := privateDir("/tmp")
		if err != nil {
			return nil, err
		}
		defer unix.Rmdir(short)
		alias := filepath.Join(short, "d")
		if err := os.Symlink(dir, alias); err != nil {
			return nil, err
		}
		defer os.Remove(alias)
		bind = filepath.Join(alias, name)
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Net: "unix", Name: bind})
	if err != nil {
		return nil, err
	}
	ln.SetUnlinkOnClose(false)
	defer unix.Unlinkat(fd, name, 0)
	info, err := os.Lstat(staged)
	if err == nil && info.Mode()&os.ModeSocket == 0 {
		err = os.ErrInvalid
	}
	if err == nil {
		err = unix.Fchmodat(fd, name, uint32(mode.Perm()), 0)
	}
	if err == nil {
		err = unix.Linkat(fd, name, unix.AT_FDCWD, path, 0)
	}
	if err != nil {
		ln.Close()
		if errors.Is(err, os.ErrExist) {
			return nil, &os.PathError{Op: "listen", Path: path, Err: syscall.EADDRINUSE}
		}
		return nil, err
	}
	return &Listener{UnixListener: ln, path: path, file: info}, nil
}
