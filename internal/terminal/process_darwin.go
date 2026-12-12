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
// argv. Process metadata reads only argv[0]. Detection copies at most
// argc NUL-terminated words, excluding the following environment.
static size_t read_argv(int pid, char *dst, size_t n, int full) {
    int mib[]={CTL_KERN,KERN_PROCARGS2,pid};
    size_t len=0;
    if(sysctl(mib,3,NULL,&len,NULL,0)||len<=sizeof(int)||len>1024*1024)return 0;
    char *p=malloc(len);
    if (!p)return 0;
    size_t copied=0;
    if(sysctl(mib,3,p,&len,NULL,0)==0&&len>sizeof(int)){
        int argc;
        memcpy(&argc,p,sizeof(argc));
        if (!full && argc>0) argc=1;
        size_t i=sizeof(int);
        while(i<len&&p[i])i++;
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
*/
import "C"
import "unsafe"

func processArgv(pid int) []string {
	var buf [65536]byte
	n := C.read_argv(C.int(pid), (*C.char)(unsafe.Pointer(&buf[0])), C.size_t(len(buf)), 1)
	return splitArgv(buf[:n])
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
	var path [C.PROC_PIDPATHINFO_MAXSIZE]C.char
	if C.proc_pidpath(C.int(pid), unsafe.Pointer(&path[0]), C.PROC_PIDPATHINFO_MAXSIZE) > 0 {
		info["path"] = C.GoString(&path[0])
	}
	path[0] = 0
	if C.read_argv(C.int(pid), &path[0], C.PROC_PIDPATHINFO_MAXSIZE, 0) != 0 {
		info["argv0"] = C.GoString(&path[0])
	}
	var v C.struct_proc_vnodepathinfo
	if C.proc_pidinfo(C.int(pid), C.PROC_PIDVNODEPATHINFO, 0, unsafe.Pointer(&v), C.sizeof_struct_proc_vnodepathinfo) == C.sizeof_struct_proc_vnodepathinfo {
		info["cwd"] = C.GoString(&v.pvi_cdir.vip_path[0])
	}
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

func sockets(pids []int) ([]listener, bool) {
	var result []listener
	ok := true
	for _, pid := range pids {
		n := int(C.proc_pidinfo(C.int(pid), C.PROC_PIDLISTFDS, 0, nil, 0))
		if n <= 0 {
			ok = false
			continue
		}
		fds := make([]C.struct_proc_fdinfo, min(65536, n/C.sizeof_struct_proc_fdinfo+16))
		n = int(C.proc_pidinfo(C.int(pid), C.PROC_PIDLISTFDS, 0, unsafe.Pointer(&fds[0]), C.int(len(fds)*C.sizeof_struct_proc_fdinfo)))
		for _, fd := range fds[:max(0, min(len(fds), n/C.sizeof_struct_proc_fdinfo))] {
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
