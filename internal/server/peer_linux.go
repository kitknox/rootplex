package server

import "golang.org/x/sys/unix"

func credentials(fd int) M {
	c, err := unix.GetsockoptUcred(fd, unix.SOL_SOCKET, unix.SO_PEERCRED)
	if err != nil {
		return nil
	}
	return peer(int(c.Uid), int(c.Gid), int(c.Pid))
}
