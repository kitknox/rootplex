package login

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/kitknox/rootplex/internal/wire"
)

type origin struct{ conn net.Conn }
type gateway struct {
	mu     sync.Mutex
	policy *policy
	active map[net.Conn]string
	dial   func(context.Context, account) (net.Conn, error)
}

func rootConnection(ctx context.Context, c net.Conn) context.Context {
	if uid, err := PeerUID(c); err == nil && uid == 0 {
		return context.WithValue(ctx, origin{}, origin{c})
	}
	return ctx
}

func (g *gateway) replace(next *policy) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for conn, alias := range g.active {
		if a, ok := next.accounts[alias]; !ok || a.key() != g.policy.accounts[alias].key() {
			conn.Close()
		}
	}
	g.policy = next
}

func (g *gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	origin, ok := r.Context().Value(origin{}).(origin)
	if !ok || origin.conn == nil {
		http.Error(w, "local root credentials required", 403)
		return
	}
	if r.Method != "GET" {
		http.Error(w, "GET required", 405)
		return
	}
	switch r.URL.Path {
	case "/api/control", "/api/data", "/api/help", "/llms.txt", "/llms.html":
	default:
		http.NotFound(w, r)
		return
	}
	var alias string
	var protocols []string
	for _, line := range r.Header.Values("Sec-WebSocket-Protocol") {
		for _, v := range strings.Split(line, ",") {
			v = strings.TrimSpace(v)
			if name, account := strings.CutPrefix(v, wire.AccountPrefix); account {
				if alias != "" || !validName.MatchString(name) {
					http.Error(w, "invalid account selector", 400)
					return
				}
				alias = name
			} else {
				protocols = append(protocols, v)
			}
		}
	}
	g.mu.Lock()
	if alias == "" {
		alias = g.policy.fallback
	}
	account, allowed := g.policy.accounts[alias]
	if allowed {
		g.active[origin.conn] = alias
	}
	g.mu.Unlock()
	if !allowed {
		http.Error(w, "account not permitted", 403)
		return
	}
	defer func() { g.mu.Lock(); delete(g.active, origin.conn); g.mu.Unlock() }()

	// Each upgraded WebSocket stays pinned to one account and is tracked until
	// the proxy finishes, including after HTTP hijack.
	proxy := httputil.ReverseProxy{
		// A default account may be selected without a client selector.
		// Mark the upgrade here, independently of the account process.
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Set(wire.GatewayHeader, "1")
			return nil
		},
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = "localhost"
			pr.Out.Host = "localhost"
			pr.Out.Header.Del("Authorization")
			pr.Out.Header.Del("Cookie")
			pr.Out.Header.Del("Sec-WebSocket-Protocol")
			if len(protocols) > 0 {
				pr.Out.Header.Set("Sec-WebSocket-Protocol", strings.Join(protocols, ", "))
			}
		},
		Transport: &http.Transport{
			DisableKeepAlives: true, ResponseHeaderTimeout: 15 * time.Second,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return g.dial(ctx, account) },
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			log.Printf("account %s: %v", alias, err)
			http.Error(w, "account server unavailable", 502)
		},
	}
	proxy.ServeHTTP(w, r)
}

func ensureDir(path string) error {
	if err := trustedDir(filepath.Dir(path)); err != nil {
		return err
	}
	if err := os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	if err := trustedDir(path); err != nil {
		return err
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0700 {
		return fmt.Errorf("expected mode 0700 on %s", path)
	}
	return nil
}

func Run(args []string) error {
	flags := flag.NewFlagSet("login-server", flag.ContinueOnError)
	dir := flags.String("runtime-root", "/var/run/rootplex", "private runtime directory")
	config := flags.String("accounts", "/etc/rootplex/accounts.json", "root-owned account map")
	endpoint := flags.String("listen", "", "root-only Unix socket inside runtime-root")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected login-server arguments")
	}
	if os.Getuid() != 0 || os.Geteuid() != 0 {
		return errors.New("login-server requires local root privileges")
	}
	if !filepath.IsAbs(*dir) || !filepath.IsAbs(*config) {
		return errors.New("expected absolute runtime and accounts paths")
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(*dir))
	if err != nil {
		return err
	}
	runtimeDir := filepath.Join(parent, filepath.Base(*dir))
	parent, err = filepath.EvalSymlinks(filepath.Dir(*config))
	if err != nil {
		return err
	}
	path := filepath.Join(parent, filepath.Base(*config))
	p, err := load(path)
	if err != nil {
		return err
	}
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	binary, err = filepath.EvalSymlinks(binary)
	if err != nil {
		return err
	}
	if err = trustedFile(binary); err != nil {
		return err
	}
	if err = ensureDir(runtimeDir); err != nil {
		return err
	}
	if err = ensureDir(filepath.Join(runtimeDir, "accounts")); err != nil {
		return err
	}
	socket := filepath.Join(runtimeDir, "login-server.sock")
	if *endpoint != "" {
		name := *endpoint
		if !filepath.IsAbs(name) {
			u, err := url.Parse(name)
			if err != nil || u.Scheme != "unix" || u.Host != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || !filepath.IsAbs(u.Path) {
				return errors.New("a local unix:///path is required")
			}
			name = u.Path
		}
		base, e := filepath.EvalSymlinks(filepath.Dir(name))
		if e != nil || base != runtimeDir {
			return errors.New("login socket must be directly inside runtime-root")
		}
		socket = filepath.Join(base, filepath.Base(name))
	}
	listener, err := privateListener(socket)
	if err != nil {
		return err
	}
	defer listener.Close()
	l := &launcher{binary: binary, runtime: runtimeDir}
	g := &gateway{policy: p, active: map[net.Conn]string{}, dial: l.dial}
	srv := &http.Server{Handler: g, ConnContext: rootConnection, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute}
	defer srv.Close()
	defer g.replace(&policy{})
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGHUP, syscall.SIGTERM, os.Interrupt)
	defer signal.Stop(sig)
	stopped := make(chan error, 1)
	go func() { stopped <- srv.Serve(listener) }()
	for {
		select {
		case err := <-stopped:
			return err
		case s := <-sig:
			if s != syscall.SIGHUP {
				return nil
			}
			next, err := load(path)
			if err != nil {
				log.Printf("keeping previous accounts: %v", err)
				continue
			}
			g.replace(next)
		}
	}
}
