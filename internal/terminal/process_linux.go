package terminal

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
)

func proc(pid int) string { return "/proc/" + strconv.Itoa(pid) + "/" }

func executablePath(pid int) string {
	path, _ := os.Readlink(proc(pid) + "exe")
	return path
}

func processInfo(pid int) (object, int) {
	dir := proc(pid)
	data, err := os.ReadFile(dir + "stat")
	if err != nil {
		return nil, 0
	}
	s := string(data)
	l, r := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
	if l < 0 || r <= l {
		return nil, 0
	}
	stat := strings.Fields(s[r+1:])
	if len(stat) < 2 {
		return nil, 0
	}
	parent, _ := strconv.Atoi(stat[1])
	info := object{"pid": pid, "name": s[l+1 : r], "user_id": os.Getuid()}
	if fi, err := os.Stat(dir); err == nil {
		info["user_id"] = int(fi.Sys().(*syscall.Stat_t).Uid)
	}
	if cwd, err := os.Readlink(dir + "cwd"); err == nil {
		info["cwd"] = cwd
	}
	if path := executablePath(pid); path != "" {
		info["path"] = path
	}
	if args, err := os.ReadFile(dir + "cmdline"); err == nil {
		if i := bytes.IndexByte(args, 0); i > 0 {
			info["argv0"] = string(args[:i])
		}
	}
	describeProcess(info, "")
	return info, parent
}

func children(pid int) []int {
	dir := proc(pid) + "task/"
	tasks, _ := os.ReadDir(dir)
	var result []int
	for _, task := range tasks {
		data, _ := os.ReadFile(dir + task.Name() + "/children")
		for _, field := range strings.Fields(string(data)) {
			if p, err := strconv.Atoi(field); err == nil {
				result = append(result, p)
			}
		}
	}
	return result
}

func visitOpenPaths(pid int, visit func(string)) bool {
	dir := proc(pid) + "fd/"
	fds, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, fd := range fds {
		path, err := os.Readlink(dir + fd.Name())
		if err != nil {
			return false
		}
		visit(path)
	}
	return true
}

func sockets(pids []int) ([]listener, bool) {
	ok := true
	owners := map[string]int{}
	for _, pid := range pids {
		dir := proc(pid) + "fd/"
		fds, err := os.ReadDir(dir)
		if err != nil {
			ok = false
			continue
		}
		for _, fd := range fds {
			path, _ := os.Readlink(dir + fd.Name())
			if strings.HasPrefix(path, "socket:[") {
				inode := strings.TrimSuffix(path[8:], "]")
				if owners[inode] == 0 {
					owners[inode] = pid
				}
			}
		}
	}
	var result []listener
	if len(owners) == 0 {
		return result, ok
	}
	for _, name := range []string{"tcp", "tcp6"} {
		f, err := os.Open("/proc/net/" + name)
		if err != nil {
			if !os.IsNotExist(err) {
				ok = false
			}
			continue
		}
		scanner := bufio.NewScanner(f)
		for scanner.Scan() {
			fields := strings.Fields(scanner.Text())
			if len(fields) < 10 || fields[3] != "0A" {
				continue
			}
			pid := owners[fields[9]]
			if pid == 0 {
				continue
			}
			raw, s, _ := strings.Cut(fields[1], ":")
			port, err := strconv.ParseUint(s, 16, 16)
			if err != nil || len(raw) != 8 && len(raw) != 32 {
				continue
			}
			ip := make(net.IP, len(raw)/2)
			for i := 0; i < len(raw); i += 8 {
				n, _ := strconv.ParseUint(raw[i:i+8], 16, 32)
				binary.NativeEndian.PutUint32(ip[i/2:], uint32(n))
			}
			result = append(result, listener{pid, int(port), ip.String()})
		}
		if scanner.Err() != nil {
			ok = false
		}
		f.Close()
	}
	return result, ok
}

// /proc/PID/stat fields 7 and 22 are the controlling device and start ticks.
// The parenthesized command name may itself contain spaces and parentheses.
func ownerStart(pid, uid int, tty uint32) uint64 {
	b, err := os.ReadFile(proc(pid) + "stat")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(b[bytes.LastIndexByte(b, ')')+1:]))
	if len(fields) < 20 || fields[0] == "Z" {
		return 0
	}
	ttyID, err := strconv.ParseInt(fields[4], 10, 32)
	if err != nil || uint32(ttyID) != tty {
		return 0
	}
	status, err := os.ReadFile(proc(pid) + "status")
	if err != nil {
		return 0
	}
	for line := range strings.SplitSeq(string(status), "\n") {
		if values, ok := strings.CutPrefix(line, "Uid:"); ok {
			ids := strings.Fields(values)
			if len(ids) != 4 {
				return 0
			}
			for _, id := range ids {
				if id != strconv.Itoa(uid) {
					return 0
				}
			}
			ticks, _ := strconv.ParseUint(fields[19], 10, 64)
			return ticks
		}
	}
	return 0
}

func processArgv(pid int) []string {
	f, err := os.Open(proc(pid) + "cmdline")
	if err != nil {
		return nil
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 65537))
	if err != nil || len(b) > 65536 {
		return nil
	}
	return splitArgv(b)
}

func processSettings(pid int, allowed map[string][]string) object {
	f, err := os.Open(proc(pid) + "environ")
	if err != nil {
		return nil
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if err != nil || len(data) > 1<<20 || len(data) == 0 || data[len(data)-1] != 0 {
		return nil
	}
	env := object{}
	for entry := range bytes.SplitSeq(data, []byte{0}) {
		key, value, ok := bytes.Cut(entry, []byte{'='})
		if ok && allowed[string(key)] != nil {
			if env[string(key)] != nil || len(value) > 4096 {
				return nil
			}
			env[string(key)] = string(value)
		}
	}
	return env
}
