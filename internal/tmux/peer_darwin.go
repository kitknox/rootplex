//go:build tmux

package tmux

import "golang.org/x/sys/unix"

func sameUID(fd, uid int) bool {
	cred, err := unix.GetsockoptXucred(fd, unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	return err == nil && int(cred.Uid) == uid
}
