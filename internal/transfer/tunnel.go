package transfer

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type tunnel struct {
	sessionID     string
	emit          func(string, object)
	network, addr string
	listener      net.Listener
	socket        os.FileInfo
	agent         bool
	closed        sync.Once

	mu      sync.Mutex
	details object
	owner   string
	pending map[string]*queuedConn
	active  int
	ctx     context.Context
	cancel  context.CancelFunc
}

type queuedConn struct {
	conn   net.Conn
	expiry *time.Timer
}

func newTunnel(b *Block, args object, emit func(string, object)) (*tunnel, error) {
	t := &tunnel{sessionID: str(args, "session_id"), emit: emit, details: object{"flavor": b.flavor}, pending: make(map[string]*queuedConn)}
	listen := b.flavor == "listen"
	for _, key := range []string{"client_address", "client_target"} {
		if label := str(args, key); label != "" {
			if len(label) > 255 {
				return nil, fmt.Errorf("%s exceeds 255 bytes", key)
			}
			t.details[key] = label
		}
	}
	path := str(args, "path")
	host, ip := str(args, "host"), str(args, "address")
	port := number(args, "port")
	switch {
	case args["ssh_agent"] == true:
		if !listen || path != "" || ip != "" || args["port"] != nil || t.sessionID == "" {
			return nil, errors.New("invalid SSH agent listener")
		}
		t.agent = true
		t.details["ssh_agent"] = true
		agents.Lock()
		addr, err := agentPath("agent", rand.Text())
		agents.Unlock()
		if err != nil {
			return nil, err
		}
		t.network, t.addr = "unix", addr
	case path != "":
		if host != "" || ip != "" || port > 0 || (!filepath.IsAbs(path) && !strings.HasPrefix(path, "~/")) {
			return nil, errors.New("expected an absolute socket path without a host or port")
		}
		t.network, t.addr = "unix", b.resolve(path)
		t.details["requested_path"] = path
	default:
		if listen {
			host = ip
			if host == "" {
				host = "127.0.0.1"
			}
			if net.ParseIP(host) == nil {
				return nil, errors.New("listen address must be an IP address")
			}
			if args["port"] == nil {
				port = 0
			}
		}
		if host == "" || port < 0 || port > 65535 || (port == 0 && !listen) {
			return nil, errors.New("invalid tunnel host or port")
		}
		t.network, t.addr = "tcp", net.JoinHostPort(host, strconv.FormatInt(port, 10))
	}
	t.ctx, t.cancel = context.WithCancel(b.ctx)
	if !listen {
		t.details["target"] = t.addr
		return t, nil
	}
	var err error
	if t.network == "unix" {
		t.listener, t.socket, err = listenUnix(t.addr)
	} else {
		t.listener, err = net.Listen("tcp", t.addr)
	}
	if err != nil {
		t.cancel()
		return nil, err
	}
	if t.agent {
		if err = registerAgent(t); err != nil {
			t.close()
			return nil, err
		}
	}
	t.details["address"] = t.listener.Addr().String()
	go t.accept()
	return t, nil
}

func listenUnix(path string) (net.Listener, os.FileInfo, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, nil, err
	}
	if prev, err := os.Lstat(path); err == nil {
		if prev.Mode()&os.ModeSocket == 0 {
			return nil, nil, fmt.Errorf("not a socket: %s", path)
		}
		if prev.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			return nil, nil, fmt.Errorf("socket belongs to another user: %s", path)
		}
		conn, err := net.DialTimeout("unix", path, time.Second)
		if err == nil {
			conn.Close()
			return nil, nil, fmt.Errorf("socket in use: %s", path)
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			return nil, nil, err
		}
		unlinkSocket(path, prev)
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Net: "unix", Name: path})
	if err != nil {
		return nil, nil, err
	}
	ln.SetUnlinkOnClose(false)
	info, err := os.Lstat(path)
	if err == nil {
		err = os.Chmod(path, 0600)
	}
	if err != nil {
		ln.Close()
		unlinkSocket(path, info)
		return nil, nil, err
	}
	return ln, info, nil
}

// If the socket has been replaced, its replacement belongs to someone else.
func unlinkSocket(path string, original os.FileInfo) {
	if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSocket != 0 && os.SameFile(fi, original) {
		os.Remove(path)
	}
}

func (t *tunnel) info() object {
	t.mu.Lock()
	defer t.mu.Unlock()
	result := maps.Clone(t.details)
	result["connections"] = t.active
	return result
}

func (t *tunnel) setOwner(client string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if client == t.owner {
		return
	}
	t.cancel()
	for ref, pending := range t.pending {
		pending.expiry.Stop()
		pending.conn.Close()
		delete(t.pending, ref)
	}
	t.owner = client
	if client != "" {
		t.details["last_owner"] = client
		t.ctx, t.cancel = context.WithCancel(context.Background())
	}
}

func (t *tunnel) close() {
	t.closed.Do(func() {
		if t.listener != nil {
			t.listener.Close()
		}
		if t.socket != nil {
			unlinkSocket(t.addr, t.socket)
		}
		if t.agent {
			removeAgent(t)
		}
		t.setOwner("")
	})
}

func (t *tunnel) accept() {
	for {
		conn, err := t.listener.Accept()
		if err != nil {
			return
		}
		t.mu.Lock()
		owner := t.owner
		if owner == "" || len(t.pending) >= 128 || t.emit == nil {
			t.mu.Unlock()
			conn.Close()
			continue
		}
		var id [16]byte
		rand.Read(id[:])
		id[6] = id[6]&0x0f | 0x40
		id[8] = id[8]&0x3f | 0x80
		ref := fmt.Sprintf("conn:%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
		pending := &queuedConn{conn: conn}
		t.pending[ref] = pending
		pending.expiry = time.AfterFunc(time.Minute, func() {
			t.mu.Lock()
			defer t.mu.Unlock()
			if t.pending[ref] == pending {
				delete(t.pending, ref)
				conn.Close()
			}
		})
		t.mu.Unlock()
		peer := ""
		if t.network == "tcp" {
			peer = conn.RemoteAddr().String()
		}
		t.emit("connection_requested", object{"ref": ref, "peer": peer, "client": owner})
	}
}

func (t *tunnel) connect(client, ref string) Stream {
	return func(read func() ([]byte, error), write func([]byte) error) error {
		t.mu.Lock()
		if t.owner == "" || t.owner != client || ref == "" {
			t.mu.Unlock()
			return errors.New("only the owner can open a tunnel stream")
		}
		ctx := t.ctx
		var conn net.Conn
		if pending := t.pending[ref]; pending != nil {
			delete(t.pending, ref)
			pending.expiry.Stop()
			conn = pending.conn
		}
		t.mu.Unlock()
		if t.listener == nil {
			d := net.Dialer{Timeout: 15 * time.Second}
			var err error
			conn, err = d.DialContext(ctx, t.network, t.addr)
			if err != nil {
				return err
			}
		} else if conn == nil {
			return errors.New("connection no longer pending")
		}
		t.mu.Lock()
		t.active++
		t.mu.Unlock()
		defer func() { t.mu.Lock(); t.active--; t.mu.Unlock() }()
		return relay(ctx, conn, read, write)
	}
}

func relay(ctx context.Context, conn net.Conn, read func() ([]byte, error), write func([]byte) error) error {
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	// Each direction can finish independently. In particular a request can
	// end its input and still receive the rest of a large response.
	done := make(chan error, 1)
	go func() {
		_, err := io.Copy(conn, &frameReader{ctx: ctx, read: read})
		if err == nil {
			if closer, ok := conn.(interface{ CloseWrite() error }); ok {
				err = closer.CloseWrite()
			}
		}
		if err != nil {
			conn.Close()
		}
		done <- err
	}()
	if _, err := io.Copy(frameWriter{ctx, write}, conn); err != nil {
		return err
	}
	if err := write(nil); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-done:
		return err
	}
}
