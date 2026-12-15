package terminal

/*
#include <arpa/inet.h>
#include <libproc.h>
#include <sys/sysctl.h>
#include <sys/proc_info.h>
#include <stdlib.h>
#include <string.h>

static int listener(int pid, int fd, char *out) {
    struct socket_fdinfo s;
    if (proc_pidfdinfo(pid,fd,PROC_PIDFDSOCKETINFO,&s,sizeof(s))!=sizeof(s)) return -1;
    if (s.psi.soi_kind!=SOCKINFO_TCP||s.psi.soi_proto.pri_tcp.tcpsi_state!=TSI_S_LISTEN) return 0;
    struct in_sockinfo *in=&s.psi.soi_proto.pri_tcp.tcpsi_ini;
    int family=s.psi.soi_family;
    const void *ip=&in->insi_laddr.ina_6;
    if (family==AF_INET) ip=&in->insi_laddr.ina_46.i46a_addr4;
    if (!inet_ntop(family,ip,out,INET6_ADDRSTRLEN)) return -1;
    return ntohs(in->insi_lport);
}

// KERN_PROCARGS2 starts with argc, the resolved path and padding, then
// argv. Copy at most argc NUL-terminated words, excluding the environment.
// When collecting the invocation path, return just argv[0].
static size_t read_argv(int pid, char *dst, size_t n, char *invoked) {
    int mib[]={CTL_KERN,KERN_PROCARGS2,pid};
    size_t len=0;
    if(sysctl(mib,3,NULL,&len,NULL,0)||len<=sizeof(int)||len>1024*1024)return 0;
    char *p=malloc(len);
    if (!p)return 0;
    size_t copied=0;
    if(sysctl(mib,3,p,&len,NULL,0)==0&&len>sizeof(int)){
        int argc;
        memcpy(&argc,p,sizeof(argc));
        if (invoked && argc>0) argc=1;
        size_t i=sizeof(int);
        while(i<len&&p[i])i++;
        if (invoked && i<len && i-sizeof(int)<n)
            memcpy(invoked,p+sizeof(int),i-sizeof(int)+1);
        while(i<len&&!p[i])i++;
        if(i<len && argc>0 && argc<=256) {
            size_t start=i;
            while (argc && i<len) {
                if (!p[i++]) argc--;
            }
            if (!argc && i-start<=n) {
                copied=i-start;
                memcpy(dst,p+start,copied);
            }
        }
    }
    free(p);
    return copied;
}

// Copy only the requested application setting after the argument vector.
// Reject incomplete or ambiguous entries.
static int read_setting(int pid, const char *key, char *dst, size_t capacity) {
    int mib[] = {CTL_KERN, KERN_PROCARGS2, pid};
    size_t len = 0;
    if (sysctl(mib, 3, NULL, &len, NULL, 0) || len <= sizeof(int) || len > 1024*1024) return 0;
    char *buf = malloc(len);
    if (!buf) return 0;
    int result = 0, argc;
    if (sysctl(mib, 3, buf, &len, NULL, 0) || len <= sizeof(int)) goto done;
    memcpy(&argc, buf, sizeof(argc));
    if (argc <= 0 || argc > 256) goto done;
    const char *p = buf + sizeof(int), *end = buf + len;
    while (p < end && *p) p++;
    while (p < end && !*p) p++;
    while (p < end && argc) {
        if (!*p++) argc--;
    }
    if (argc) goto done;
    // Distinguish a missing optional setting (-1) from an unreadable
    // environment (0) and a copied value (1).
    result = -1;
    size_t n = strlen(key);
    while (p < end && *p) {
        const char *stop = memchr(p, 0, end-p);
        if (!stop) { result = 0; break; }
        if ((size_t)(stop-p) > n && p[n]=='=' && !memcmp(p, key, n)) {
            size_t size = stop-p-n;
            if (result == 1 || size > capacity) { result = 0; break; }
            memcpy(dst, p+n+1, size);
            result = 1;
        }
        p = stop+1;
    }
done:
    free(buf);
    return result;
}
*/
import "C"
import "unsafe"

func processSettings(pid int, allowed map[string][]string) object {
	env := object{}
	for name := range allowed {
		key := C.CString(name)
		var value [4097]C.char
		ok := C.read_setting(C.int(pid), key, &value[0], C.size_t(len(value)))
		C.free(unsafe.Pointer(key))
		if ok == 0 {
			return nil
		}
		if ok == 1 {
			env[name] = C.GoString(&value[0])
		}
	}
	return env
}

func processArgv(pid int) []string {
	var buf [65536]byte
	n := C.read_argv(C.int(pid), (*C.char)(unsafe.Pointer(&buf[0])), C.size_t(len(buf)), nil)
	return splitArgv(buf[:n])
}

func executablePath(pid int) string {
	var path [C.PROC_PIDPATHINFO_MAXSIZE]C.char
	if C.proc_pidpath(C.int(pid), unsafe.Pointer(&path[0]), C.PROC_PIDPATHINFO_MAXSIZE) > 0 {
		return C.GoString(&path[0])
	}
	return ""
}

func processInfo(pid int) (object, int) {
	var p C.struct_proc_bsdinfo
	if C.proc_pidinfo(C.int(pid), C.PROC_PIDTBSDINFO, 0, unsafe.Pointer(&p), C.sizeof_struct_proc_bsdinfo) != C.sizeof_struct_proc_bsdinfo {
		return nil, 0
	}
	name := C.GoString(&p.pbi_name[0])
	if name == "" {
		name = C.GoString(&p.pbi_comm[0])
	}
	info := object{"name": name, "pid": pid, "user_id": int(p.pbi_uid)}
	if path := executablePath(pid); path != "" {
		info["path"] = path
	}
	var argv0, invoked [C.PROC_PIDPATHINFO_MAXSIZE]C.char
	if C.read_argv(C.int(pid), &argv0[0], C.PROC_PIDPATHINFO_MAXSIZE, &invoked[0]) != 0 {
		info["argv0"] = C.GoString(&argv0[0])
	}
	var v C.struct_proc_vnodepathinfo
	if C.proc_pidinfo(C.int(pid), C.PROC_PIDVNODEPATHINFO, 0, unsafe.Pointer(&v), C.sizeof_struct_proc_vnodepathinfo) == C.sizeof_struct_proc_vnodepathinfo {
		info["cwd"] = C.GoString(&v.pvi_cdir.vip_path[0])
	}
	describeProcess(info, C.GoString(&invoked[0]))
	return info, int(p.pbi_ppid)
}

func children(pid int) []int {
	var pids [512]C.int
	n := int(C.proc_listchildpids(C.int(pid), unsafe.Pointer(&pids[0]), C.int(unsafe.Sizeof(pids))))
	var result []int
	for _, p := range pids[:max(0, min(n, len(pids)))] {
		if p > 0 {
			result = append(result, int(p))
		}
	}
	return result
}

func processFDs(pid int) []C.struct_proc_fdinfo {
	n := int(C.proc_pidinfo(C.int(pid), C.PROC_PIDLISTFDS, 0, nil, 0))
	if n <= 0 {
		return nil
	}
	fds := make([]C.struct_proc_fdinfo, min(65536, n/C.sizeof_struct_proc_fdinfo+16))
	n = int(C.proc_pidinfo(C.int(pid), C.PROC_PIDLISTFDS, 0, unsafe.Pointer(&fds[0]), C.int(len(fds)*C.sizeof_struct_proc_fdinfo)))
	if n <= 0 || n >= len(fds)*C.sizeof_struct_proc_fdinfo {
		return nil
	}
	return fds[:n/C.sizeof_struct_proc_fdinfo]
}

func visitOpenPaths(pid int, visit func(string)) bool {
	fds := processFDs(pid)
	var path C.struct_vnode_fdinfowithpath
	for _, fd := range fds {
		if fd.proc_fdtype != C.PROX_FDTYPE_VNODE {
			continue
		}
		if C.proc_pidfdinfo(C.int(pid), fd.proc_fd, C.PROC_PIDFDVNODEPATHINFO, unsafe.Pointer(&path), C.sizeof_struct_vnode_fdinfowithpath) != C.sizeof_struct_vnode_fdinfowithpath {
			return false
		}
		visit(C.GoString(&path.pvip.vip_path[0]))
	}
	return len(fds) > 0
}

func sockets(pids []int) ([]listener, bool) {
	var result []listener
	ok := true
	for _, pid := range pids {
		fds := processFDs(pid)
		if len(fds) == 0 {
			ok = false
			continue
		}
		for _, fd := range fds {
			if fd.proc_fdtype != C.PROX_FDTYPE_SOCKET {
				continue
			}
			var addr [C.INET6_ADDRSTRLEN]C.char
			port := int(C.listener(C.int(pid), C.int(fd.proc_fd), &addr[0]))
			if port < 0 {
				ok = false
			}
			if port > 0 {
				result = append(result, listener{pid, port, C.GoString(&addr[0])})
			}
		}
	}
	return result, ok
}

// These process attributes are private checks for PID reuse and PTY ownership.
// They are deliberately absent from the public process metadata.
func ownerStart(pid, uid int, tty uint32) uint64 {
	var p C.struct_proc_bsdinfo
	if C.proc_pidinfo(C.int(pid), C.PROC_PIDTBSDINFO, 0, unsafe.Pointer(&p), C.sizeof_struct_proc_bsdinfo) != C.sizeof_struct_proc_bsdinfo ||
		int(p.pbi_uid) != uid || int(p.pbi_ruid) != uid || int(p.pbi_svuid) != uid || uint32(p.e_tdev) != tty {
		return 0
	}
	return uint64(p.pbi_start_tvsec)*1000000 + uint64(p.pbi_start_tvusec)
}
