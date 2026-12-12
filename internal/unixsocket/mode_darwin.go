package unixsocket

import (
	"os"

	"golang.org/x/sys/unix"
)

func restoreOwner(dir string, _ os.FileInfo) error {
	return unix.Fchmodat(unix.AT_FDCWD, dir, 0700, unix.AT_SYMLINK_NOFOLLOW)
}
