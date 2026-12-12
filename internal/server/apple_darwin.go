package server

/*
#cgo LDFLAGS: -framework Foundation -framework AVFoundation -framework CoreGraphics
#include <stdint.h>
#include <stdlib.h>
#include <libproc.h>
int rootplex_disk_status(void);
int rootplex_screen_status(void);
int rootplex_capture_status(int camera);
int rootplex_responsible_path(char *path, int capacity);
int64_t rootplex_consume(const char *token);
void rootplex_release(int64_t grant);
*/
import "C"
import (
	"strings"
	"unsafe"
)

func applePrivacy() M {
	service := func(name string, code C.int) M {
		status := "unknown"
		switch code {
		case 0:
			status = "granted"
		case 1:
			status = "denied"
		case 2:
			status = "not_determined"
		}
		return M{"service": name, "status": status}
	}
	out := M{"services": []M{
		service("full_disk_access", C.rootplex_disk_status()),
		service("screen_recording", C.rootplex_screen_status()),
		service("microphone", C.rootplex_capture_status(0)),
		service("camera", C.rootplex_capture_status(1)),
	}}
	var path [C.PROC_PIDPATHINFO_MAXSIZE]C.char
	if C.rootplex_responsible_path(&path[0], C.PROC_PIDPATHINFO_MAXSIZE) != 0 {
		out["responsible_path"] = C.GoString(&path[0])
	}
	return out
}

func appleConsume(path, token string) bool {
	if token == "" || strings.ContainsRune(token, 0) {
		return false
	}
	raw := C.CString(token)
	defer C.free(unsafe.Pointer(raw))
	handle := C.rootplex_consume(raw)
	if handle < 0 {
		return false
	}
	if readableFile(path) {
		return true
	}
	C.rootplex_release(handle)
	return false
}
