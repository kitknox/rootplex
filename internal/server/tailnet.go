//go:build tailscale

package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/net/tsaddr"
)

type tailnetAPI interface {
	WhoIs(context.Context, string) (*apitype.WhoIsResponse, error)
	StatusWithoutPeers(context.Context) (*ipnstate.Status, error)
}

type tailnetConn struct {
	net.Conn
	api            tailnetAPI
	proxied, allow bool
	denySelf       bool
	dnsName        string
}

func (c *tailnetConn) browserHost() string { return c.dnsName }

// Host networking identifies devices, not local processes. When the
// operator excludes this node, require evidence that the source differs.
func otherTailnetNode(st *ipnstate.Status, who *apitype.WhoIsResponse, src netip.Addr) bool {
	if st.Self == nil || who == nil || who.Node == nil {
		return false
	}
	self, node := st.Self, who.Node
	stable := self.ID != "" && node.StableID != ""
	numeric := self.NodeID != 0 && node.ID != 0
	key := !self.PublicKey.IsZero() && !node.Key.IsZero()
	if stable && self.ID == node.StableID || numeric && self.NodeID == node.ID || key && self.PublicKey == node.Key {
		return false
	}
	comparable := stable || numeric || key
	for _, ips := range [][]netip.Addr{st.TailscaleIPs, self.TailscaleIPs} {
		for _, ip := range ips {
			if ip.Unmap() == src {
				return false
			}
			if ip.Unmap().BitLen() == src.BitLen() {
				comparable = true
			}
		}
	}
	return comparable
}

func (c *tailnetConn) TailnetPrincipal(r *http.Request) M {
	remote := r.RemoteAddr
	var source netip.Addr
	if c.proxied {
		// Only a foreground Serve proxy on a private Unix socket may
		// supply the source address. Ignore all identity headers.
		ips := r.Header.Values("X-Forwarded-For")
		if len(ips) != 1 || r.Header.Get("Tailscale-Funnel-Request") != "" || r.Header.Get("X-Forwarded-Proto") != "https" {
			return nil
		}
		ip, err := netip.ParseAddr(ips[0])
		if err != nil || !tsaddr.IsTailscaleIP(ip) {
			return nil
		}
		remote = ip.String()
		source = ip.Unmap()
	} else {
		src, err := netip.ParseAddrPort(remote)
		if err != nil || !tsaddr.IsTailscaleIP(src.Addr().Unmap()) {
			return nil
		}
		source = src.Addr().Unmap()
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	who, err := c.api.WhoIs(ctx, remote)
	if err != nil {
		return nil
	}
	status, err := c.api.StatusWithoutPeers(ctx)
	if err != nil || status == nil || status.BackendState != "Running" {
		return nil
	}
	if c.denySelf && !otherTailnetNode(status, who, source) {
		return nil
	}
	p := tailIdentity(status.Self, who, remote, c.allow)
	if p != nil {
		route := "tailnet"
		if c.proxied {
			route = "tailnet-serve"
		}
		p["path"] = []string{route}
	}
	return p
}

type tailnetAccept struct {
	conn net.Conn
	err  error
}

// One endpoint may listen on both node IP families. The application never
// binds a wildcard address as a fallback when the daemon is unavailable.
type hostTailnet struct {
	api            *local.Client
	allow, proxied bool
	denySelf       bool
	dnsName        string
	addresses      []string
	listeners      []net.Listener
	incoming       chan tailnetAccept
	done           chan struct{}
	closeOnce      sync.Once
	cleanup        func()
}

func (l *hostTailnet) acceptFrom(source net.Listener) {
	for {
		c, err := source.Accept()
		select {
		case l.incoming <- tailnetAccept{c, err}:
		case <-l.done:
			if c != nil {
				c.Close()
			}
			return
		}
		if err != nil {
			return
		}
	}
}

func (l *hostTailnet) Accept() (net.Conn, error) {
	select {
	case <-l.done:
		return nil, net.ErrClosed
	case a := <-l.incoming:
		if a.err != nil {
			return nil, a.err
		}
		return &tailnetConn{Conn: a.conn, api: l.api, proxied: l.proxied, allow: l.allow, denySelf: l.denySelf, dnsName: l.dnsName}, nil
	}
}

func (l *hostTailnet) Close() error {
	l.closeOnce.Do(func() {
		close(l.done)
		for _, ln := range l.listeners {
			ln.Close()
		}
		if l.cleanup != nil {
			l.cleanup()
		}
	})
	return nil
}

func (l *hostTailnet) Addr() net.Addr { return l.listeners[0].Addr() }

func (s *Server) listenTailnet(raw string, u *url.URL) (net.Listener, error) {
	l, err := openTailnet(context.Background(), s.cfg, u)
	if err != nil {
		return nil, err
	}
	s.listeners = append(s.listeners, l.status(raw, len(s.listeners) == 0))
	return l, nil
}

func openRexTailnet(ctx context.Context, cfg Config) (net.Listener, M, string, error) {
	// Rex never inherits a broader admission policy from other listeners.
	cfg.TailnetAllowIdentified = false
	u := &url.URL{Scheme: "tailnet", Host: ":7297"}
	l, err := openTailnet(ctx, cfg, u)
	if err != nil {
		return nil, nil, "", err
	}
	addr := l.Addr().String()
	if l.dnsName != "" {
		addr = net.JoinHostPort(l.dnsName, u.Port())
	}
	return l, l.status(u.String(), false), "http://" + addr, nil
}

func openTailnet(parent context.Context, cfg Config, u *url.URL) (*hostTailnet, error) {
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("expected a tailnet endpoint and port")
	}
	proxied := u.Scheme == "tailnet-serve"
	port := 7297
	if proxied {
		port = 443
	}
	if u.Port() != "" {
		n, err := strconv.ParseUint(u.Port(), 10, 16)
		if err != nil || (proxied && n == 0) {
			return nil, errors.New("invalid tailnet port")
		}
		port = int(n)
	}
	sock := cfg.TailscaledSocket
	api := &local.Client{Socket: sock, UseSocketOnly: sock != "", OmitAuth: sock != ""}
	l := &hostTailnet{api: api, allow: cfg.TailnetAllowIdentified, proxied: proxied, done: make(chan struct{}), incoming: make(chan tailnetAccept)}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	st, err := api.StatusWithoutPeers(ctx)
	if err != nil {
		return nil, fmt.Errorf("query tailscaled: %w", err)
	}
	if st == nil || st.Self == nil || st.BackendState != "Running" {
		return nil, errors.New("tailscaled is not connected")
	}
	l.denySelf = cfg.TailnetDenySelf
	l.dnsName = strings.TrimSuffix(st.Self.DNSName, ".")

	if proxied {
		host := l.dnsName
		if host == "" || (u.Hostname() != "" && u.Hostname() != host) {
			return nil, errors.New("tailnet-serve requires this node's DNS name")
		}
		l.addresses = []string{net.JoinHostPort(host, strconv.Itoa(port))}
		if err := l.serve(ctx, host, uint16(port)); err != nil {
			l.Close()
			return nil, err
		}
	} else {
		listen := cfg.listenTailnetTCP
		if listen == nil {
			listen = net.Listen
		}
		for _, ip := range st.TailscaleIPs {
			if !tsaddr.IsTailscaleIP(ip) || u.Hostname() != "" && u.Hostname() != ip.String() {
				continue
			}
			ln, err := listen("tcp", net.JoinHostPort(ip.String(), strconv.Itoa(port)))
			if err != nil {
				l.Close()
				return nil, err
			}
			port = ln.Addr().(*net.TCPAddr).Port
			l.listeners = append(l.listeners, ln)
			l.addresses = append(l.addresses, ln.Addr().String())
		}
		if len(l.listeners) == 0 {
			return nil, errors.New("no matching Tailscale IP on this node")
		}
	}
	for _, ln := range l.listeners {
		go l.acceptFrom(ln)
	}
	return l, nil
}

func (l *hostTailnet) status(raw string, primary bool) M {
	admission := "tailscale_owner"
	if l.allow {
		admission = "tailscale_identified"
	}
	return M{"endpoint": raw, "transport": "tailscale", "addresses": l.addresses, "admission": admission, "primary": primary}
}

// Attach a handler to the lifetime of the daemon watch. No background Serve
// rule survives process exit, and an existing listener is never replaced.
func (l *hostTailnet) serve(ctx context.Context, host string, port uint16) error {
	dir, err := os.MkdirTemp("/tmp", "rootplex-serve-")
	if err != nil {
		return err
	}
	watchCtx, cancel := context.WithCancel(context.Background())
	l.cleanup = func() { cancel(); os.RemoveAll(dir) }
	socket := filepath.Join(dir, "api.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	l.listeners = append(l.listeners, ln)
	if err := os.Chmod(socket, 0600); err != nil {
		return err
	}
	timer := context.AfterFunc(ctx, cancel)
	defer timer()
	watch, err := l.api.WatchIPNBus(watchCtx, ipn.NotifyInitialState)
	if err != nil {
		return err
	}
	l.cleanup = func() { cancel(); watch.Close(); os.RemoveAll(dir) }
	n, err := watch.Next()
	if err != nil {
		return err
	}
	sc, err := l.api.GetServeConfig(ctx)
	if err != nil {
		return err
	}
	if sc == nil {
		sc = &ipn.ServeConfig{}
	}
	if err = addServeRule(sc, n.SessionID, host, port, socket); err != nil {
		return err
	}
	if err = l.api.SetServeConfig(ctx, sc); err != nil {
		return err
	}
	if !timer() {
		return ctx.Err()
	}
	go func() {
		for {
			if _, err := watch.Next(); err != nil {
				l.Close()
				return
			}
		}
	}()
	return nil
}

func addServeRule(sc *ipn.ServeConfig, session, host string, port uint16, socket string) error {
	if session == "" || sc.Foreground[session] != nil {
		return errors.New("missing or reused Tailscale watch session")
	}
	if existing, _ := sc.FindConfig(port); existing != nil {
		return fmt.Errorf("tailscale serve already uses port %d", port)
	}
	target := ipn.HostPort(net.JoinHostPort(host, strconv.Itoa(int(port))))
	if sc.AllowFunnel[target] {
		return errors.New("refusing a public Funnel endpoint")
	}
	if sc.Foreground == nil {
		sc.Foreground = make(map[string]*ipn.ServeConfig)
	}
	fg := new(ipn.ServeConfig)
	fg.SetWebHandler(&ipn.HTTPHandler{Proxy: "unix:" + socket}, host, port, "/", true, "")
	sc.Foreground[session] = fg
	return nil
}
