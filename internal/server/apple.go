package server

import (
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// A successful open, rather than an access(2) check, reflects whether a
// file can actually be used. Never read any contents or wait for a FIFO.
func readableFile(path string) bool {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC|unix.O_NOCTTY, 0)
	if err != nil {
		return false
	}
	unix.Close(fd)
	return true
}

func appleGrant(a M) M {
	files := []M{}
	for _, raw := range arr(a["files"]) {
		f := obj(raw)
		path := str(f, "path")
		result := M{"path": path, "access": "denied"}
		switch {
		case !filepath.IsAbs(path) || strings.ContainsRune(path, 0):
			result["message"] = "invalid absolute path"
		case readableFile(path):
			result["access"] = "readable"
		case appleConsume(path, str(f, "token")):
			result["access"] = "granted"
		default:
			result["message"] = "file could not be opened for reading"
		}
		files = append(files, result)
	}
	return M{"files": files}
}
