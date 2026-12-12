package server

import "golang.org/x/sys/unix"

func credentials(fd int) M {
	c, err := unix.GetsockoptXucred(fd, unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	if err != nil {
		return nil
	}
	pid, _ := unix.GetsockoptInt(fd, unix.SOL_LOCAL, unix.LOCAL_PEERPID)
	return peer(int(c.Uid), int(c.Groups[0]), pid)
}
