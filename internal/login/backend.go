package login

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// PeerUID returns the kernel-reported user of a connected Unix peer.
func PeerUID(c net.Conn) (uint32, error) {
	u, ok := c.(*net.UnixConn)
	if !ok {
		return 0, errors.New("not a Unix socket")
	}
	raw, err := u.SyscallConn()
	if err != nil {
		return 0, err
	}
	var uid uint32
	var e error
	if err = raw.Control(func(fd uintptr) { uid, e = uidForSocket(int(fd)) }); err != nil {
		return 0, err
	}
	return uid, e
}

type accountConn struct{ net.Conn }

func (c accountConn) LoginPrincipal() map[string]any {
	return map[string]any{"kind": "peer", "transport": "unix", "uid": os.Getuid(), "gid": os.Getgid(), "display": "login-server (uid 0)", "path": []string{"login-server"}}
}

type inherited struct{ net.Listener }

func (l inherited) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if uid, err := PeerUID(conn); err == nil && uid == 0 {
			return accountConn{conn}, nil
		}
		conn.Close()
	}
}

// Inherited receives the root-owned listener from the gateway after exec has
// switched credentials. The account never needs access to its parent folder.
func Inherited(u *url.URL) (net.Listener, error) {
	if os.Geteuid() == 0 || u.Host != "" || u.User != nil || !filepath.IsAbs(u.Path) || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("invalid account server endpoint")
	}
	f := os.NewFile(3, "login-server")
	if f == nil {
		return nil, errors.New("missing inherited login listener")
	}
	defer f.Close()
	ln, err := net.FileListener(f)
	if err != nil {
		return nil, err
	}
	if ln.Addr().Network() != "unix" || ln.Addr().String() != u.Path {
		ln.Close()
		return nil, errors.New("unexpected inherited login listener")
	}
	return inherited{ln}, nil
}

func privateListener(path string) (*net.UnixListener, error) {
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSocket == 0 || fi.Sys().(*syscall.Stat_t).Uid != 0 {
			return nil, fmt.Errorf("unsafe socket path %q", path)
		}
		c, err := net.DialTimeout("unix", path, time.Second)
		if err == nil {
			c.Close()
			return nil, fmt.Errorf("socket is in use: %s", path)
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			return nil, err
		}
		if err = os.Remove(path); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err = os.Chmod(path, 0600); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

type launcher struct {
	binary, runtime string
	mu              sync.Mutex
}

func (a account) key() string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%q:%q:%v", a.name, a.home, a.creds)))
	return fmt.Sprintf("%d-%x", a.creds.Uid, sum[:8])
}

func (l *launcher) command(a account, path string, f *os.File) *exec.Cmd {
	// Only the already-unprivileged account process accesses its own home
	// directory, persistent state, and Lua configuration.
	name := fmt.Sprintf("login-%x", sha256.Sum256([]byte(path)))[:18]
	own := filepath.Join(a.home, ".local", "state", "rootplex", name+".sock")
	endpoint := (&url.URL{Scheme: "login-server", Path: path}).String()
	cmd := exec.Command(l.binary, "server", "run", "--listen", own, "--extra-listen", endpoint)
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &a.creds, Setsid: true}
	cmd.ExtraFiles = []*os.File{f}
	cmd.Dir = "/"
	cmd.Env = []string{"HOME=" + a.home, "USER=" + a.name, "LOGNAME=" + a.name, "PATH=/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin", "LANG=en_US.UTF-8"}
	return cmd
}

func (l *launcher) dial(ctx context.Context, a account) (net.Conn, error) {
	if a.creds.Uid == 0 || a.creds.Gid == 0 {
		return nil, errors.New("privileged account disabled")
	}
	path := filepath.Join(l.runtime, "accounts", a.key()+".sock")
	// Serialize first-connection races. No socket in this directory can be
	// created or redirected by the account being served.
	l.mu.Lock()
	defer l.mu.Unlock()
	d := net.Dialer{Timeout: 5 * time.Second}
	c, err := d.DialContext(ctx, "unix", path)
	if err == nil {
		return c, nil
	}
	if !errors.Is(err, syscall.ENOENT) && !errors.Is(err, syscall.ECONNREFUSED) {
		return nil, err
	}
	ln, err := privateListener(path)
	if err != nil {
		return nil, err
	}
	defer ln.Close()
	f, err := ln.File()
	if err != nil {
		return nil, err
	}
	defer f.Close()
	cmd := l.command(a, path, f)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	ln.SetUnlinkOnClose(false)
	go cmd.Wait()
	return d.DialContext(ctx, "unix", path)
}
