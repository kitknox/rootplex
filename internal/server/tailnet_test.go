//go:build tailscale

package server

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
)

type localWho struct {
	tailTestAPI
	addr string
}

func (api *localWho) WhoIs(ctx context.Context, addr string) (*apitype.WhoIsResponse, error) {
	api.addr = addr
	return api.tailTestAPI.WhoIs(ctx, addr)
}

func TestHostTailnetPrincipal(t *testing.T) {
	api := &localWho{}
	api.status = &ipnstate.Status{BackendState: "Running", Self: &ipnstate.PeerStatus{UserID: 7}}
	api.who = &apitype.WhoIsResponse{Node: &tailcfg.Node{User: 7, Name: "device.test."}}
	conn := &tailnetConn{api: api}
	r := httptest.NewRequest("GET", "http://server.test/api/help", nil)
	r.RemoteAddr = "100.80.0.2:34567"
	r.Header.Set("X-Forwarded-For", "100.80.0.3")
	r.Header.Set("X-Forwarded-Proto", "https")
	if p := conn.TailnetPrincipal(r); p == nil || api.addr != r.RemoteAddr || p["path"].([]string)[0] != "tailnet" {
		t.Fatal("direct connection trusted a proxy header")
	}
	r.RemoteAddr = "127.0.0.1:3333"
	if p := conn.TailnetPrincipal(r); p != nil {
		t.Fatal("accepted non-tailnet source")
	}
	conn.proxied = true
	if p := conn.TailnetPrincipal(r); p == nil || api.addr != "100.80.0.3" || p["path"].([]string)[0] != "tailnet-serve" {
		t.Fatal("failed proxy source lookup")
	}
	api.who.Node.User = 8
	if p := conn.TailnetPrincipal(r); p != nil {
		t.Fatal("other user admitted by default")
	}
	conn.allow = true
	if p := conn.TailnetPrincipal(r); p == nil {
		t.Fatal("explicitly permitted user rejected")
	}
	r.Header.Set("Tailscale-Funnel-Request", "1")
	if p := conn.TailnetPrincipal(r); p != nil {
		t.Fatal("public Funnel request admitted")
	}
	r.Header.Del("Tailscale-Funnel-Request")
	r.Header.Add("X-Forwarded-For", "100.80.0.4")
	if p := conn.TailnetPrincipal(r); p != nil {
		t.Fatal("ambiguous proxy source")
	}
}

func TestForegroundServeRule(t *testing.T) {
	sc := &ipn.ServeConfig{ETag: "before", TCP: map[uint16]*ipn.TCPPortHandler{443: {HTTPS: true}}}
	if err := addServeRule(sc, "test", "node.test", 443, "/socket"); err == nil {
		t.Fatal("replaced existing port")
	}
	if err := addServeRule(sc, "test", "node.test", 8443, "/socket"); err != nil {
		t.Fatal(err)
	}
	fg := sc.Foreground["test"]
	if !fg.IsServingHTTPS(8443, "") || fg.Web["node.test:8443"].Handlers["/"].Proxy != "unix:/socket" || sc.ETag != "before" || !sc.TCP[443].HTTPS {
		t.Fatal("wrong foreground rule")
	}
	if err := addServeRule(sc, "other", "node.test", 8443, "/socket"); err == nil {
		t.Fatal("replaced existing foreground serve rule")
	}
}

// Stand in for tailscaled via a temporary LocalAPI socket. This exercises
// actual daemon request paths without changing any system serve config.
func TestHostTailnetServe(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "rp-daemon-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "api")
	daemon, err := net.Listen("unix", sock)
	if errors.Is(err, syscall.EPERM) {
		t.Skip("sandbox prohibits sockets")
	}
	if err != nil {
		t.Fatal(err)
	}
	registered := make(chan string, 1)
	ended := make(chan struct{})
	fake := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/localapi/v0/") {
		case "status":
			json.NewEncoder(w).Encode(ipnstate.Status{BackendState: "Running", Self: &ipnstate.PeerStatus{ID: "here", UserID: 7, DNSName: "node.test."}})
		case "watch-ipn-bus":
			json.NewEncoder(w).Encode(ipn.Notify{SessionID: "test"})
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			close(ended)
		case "serve-config":
			if r.Method == "GET" {
				w.Header().Set("ETag", "unchanged")
				w.Write([]byte("{}"))
				return
			}
			var sc ipn.ServeConfig
			if err := json.NewDecoder(r.Body).Decode(&sc); err != nil || r.Header.Get("If-Match") != "unchanged" {
				http.Error(w, "invalid", 400)
				return
			}
			registered <- strings.TrimPrefix(sc.Foreground["test"].Web["node.test:443"].Handlers["/"].Proxy, "unix:")
		case "whois":
			node := &tailcfg.Node{StableID: "there", User: 7, Name: "device.test."}
			switch r.URL.Query().Get("addr") {
			case "100.64.0.11":
			case "100.64.0.13":
				node.StableID = "here"
			default:
				http.NotFound(w, r)
				return
			}
			json.NewEncoder(w).Encode(apitype.WhoIsResponse{Node: node})
		default:
			http.NotFound(w, r)
		}
	})}
	go fake.Serve(daemon)
	defer fake.Close()

	s := newServer(Config{TailscaledSocket: sock, TailnetDenySelf: true})
	s.initCatalog()
	endpoint := "tailnet-serve://:443"
	ln, err := s.listen(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	srv := &http.Server{Handler: s, ConnContext: connection}
	go srv.Serve(ln)
	defer srv.Close()
	var path string
	select {
	case path = <-registered:
	case <-time.After(time.Second):
		t.Fatal("no foreground rule")
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}
	defer transport.CloseIdleConnections()
	for remote, want := range map[string]int{"100.64.0.11": 200, "100.64.0.12": 403, "100.64.0.13": 403} {
		r, _ := http.NewRequest("GET", "http://node.test/llms.txt", nil)
		r.Header.Set("X-Forwarded-For", remote)
		r.Header.Set("X-Forwarded-Proto", "https")
		resp, err := transport.RoundTrip(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("got %d for %s, expected %d", resp.StatusCode, remote, want)
		}
	}
	ln.Close()
	select {
	case <-ended:
	case <-time.After(time.Second):
		t.Fatal("foreground rule outlived listener")
	}
}

func TestExtraServeWatchEnds(t *testing.T) {
	dir := testDir(t)
	sock := filepath.Join(dir, "fake")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	endWatch := make(chan struct{})
	fake := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/localapi/v0/") {
		case "status":
			json.NewEncoder(w).Encode(ipnstate.Status{BackendState: "Running", Self: &ipnstate.PeerStatus{UserID: 7, DNSName: "fake.test."}})
		case "watch-ipn-bus":
			json.NewEncoder(w).Encode(ipn.Notify{SessionID: "watch"})
			w.(http.Flusher).Flush()
			select {
			case <-endWatch:
			case <-r.Context().Done():
			}
		case "serve-config":
			if r.Method == "GET" {
				w.Write([]byte("{}"))
			}
		default:
			http.NotFound(w, r)
		}
	})}
	go fake.Serve(ln)
	defer fake.Close()
	ready := make(chan struct{})
	cfg := Config{Dir: dir, Endpoints: []string{filepath.Join(dir, "main"), "tailnet-serve://:443"}, SocketMode: 0600, Restore: true, TailscaledSocket: sock, Ready: func() error { close(ready); return nil }}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg) }()
	select {
	case err := <-done:
		t.Fatal(err)
	case <-ready:
	case <-time.After(4 * time.Second):
		t.Fatal("server did not start")
	}
	c := newWire(t, cfg.Endpoints[0], "")
	c.call("session.create", M{"label": "demo"})
	if len(arr(c.call("server.status", M{})["listeners"])) != 2 {
		t.Fatal("missing Serve listener")
	}
	close(endWatch)
	for end := time.Now().Add(time.Second); ; {
		status := c.call("server.status", M{})
		if len(arr(status["listeners"])) == 1 && num(status, "session_count") == 1 {
			break
		}
		if time.Now().After(end) {
			t.Fatal(status)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "sessions.json")); err != nil {
		t.Fatal(err)
	}
}

func TestRexTailnetLifecycle(t *testing.T) {
	dir := testDir(t)
	sock := filepath.Join(dir, "daemon")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var online atomic.Bool
	fake := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		state := "Stopped"
		if online.Load() {
			state = "Running"
		}
		json.NewEncoder(w).Encode(ipnstate.Status{BackendState: state, Self: &ipnstate.PeerStatus{UserID: 7, DNSName: "mac.test."}, TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.64.0.11")}})
	})}
	go fake.Serve(ln)
	defer fake.Close()
	cfg := Config{Dir: dir, RexSocket: filepath.Join(dir, "rex.sock"), TailscaledSocket: sock, TailnetAllowIdentified: true}
	cfg.listenTailnetTCP = func(network, addr string) (net.Listener, error) {
		if network != "tcp" || addr != "100.64.0.11:7297" {
			t.Errorf("unexpected bind %s %s", network, addr)
		}
		return net.Listen("tcp", "127.0.0.1:0")
	}
	server := func() *Server {
		s := newServer(cfg)
		s.httpd = &http.Server{Handler: s, ConnContext: connection}
		t.Cleanup(func() { s.mu.Lock(); s.closeRex(); s.mu.Unlock(); s.httpd.Close() })
		s.restoreRex()
		return s
	}
	mode := func(s *Server, args M) M {
		t.Helper()
		for deadline := time.Now().Add(3 * time.Second); ; {
			s.mu.Lock()
			out, err := s.rexMode(args)
			s.mu.Unlock()
			if err != nil || time.Now().After(deadline) {
				t.Fatal(out, err)
			}
			if !flag(out, "connecting") {
				return out
			}
			args = M{}
			time.Sleep(10 * time.Millisecond)
		}
	}
	s := server()
	if out := mode(s, M{"enabled": true}); !flag(out, "active") || str(out, "tailnet_error") == "" {
		t.Fatal(out)
	}
	online.Store(true)
	if out := mode(s, M{"enabled": true}); out["url"] != "http://mac.test:7297" {
		t.Fatal(out)
	}
	s.mu.Lock()
	l := s.rexTail.listener.(*hostTailnet)
	s.mu.Unlock()
	if l.allow {
		t.Fatal("Rex inherited wider admission")
	}
	if out := mode(s, M{"enabled": true, "local_only": true}); !flag(out, "local_only") || !flag(out, "active") || out["url"] != nil {
		t.Fatal(out)
	}
	select {
	case <-l.done:
	default:
		t.Fatal("listener survived local-only transition")
	}
	mode(s, M{"enabled": true})
	s.mu.Lock()
	s.closeRex()
	s.mu.Unlock()
	s = server()
	if out := mode(s, M{}); out["url"] != "http://mac.test:7297" {
		t.Fatal(out)
	}
	if out := mode(s, M{"enabled": false}); flag(out, "active") || out["url"] != nil {
		t.Fatal(out)
	}
}
