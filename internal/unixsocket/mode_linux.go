package unixsocket

import (
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

func restoreOwner(dir string, original os.FileInfo) error {
	if err := unix.Fchmodat(unix.AT_FDCWD, dir, 0700, unix.AT_SYMLINK_NOFOLLOW); err != unix.EOPNOTSUPP {
		return err
	}
	// Kernels before 6.5 lack fchmodat2. Pin the owner-only directory
	// without read permission, then chmod it through the private descriptor.
	f, err := os.OpenFile(dir, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(fi, original) {
		return os.ErrPermission
	}
	return os.Chmod("/proc/self/fd/"+strconv.Itoa(int(f.Fd())), 0700)
}
