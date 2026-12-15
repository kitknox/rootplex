package login

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/kitknox/rootplex/internal/wire"
)

func testAccount(name string) (account, error) {
	if name == "missing" {
		return account{}, fmt.Errorf("unknown user")
	}
	return account{name: name, home: "/home/" + name, creds: syscall.Credential{Uid: 1001, Gid: 1002, Groups: []uint32{1002, 1003}}}, nil
}

func TestStrictAccounts(t *testing.T) {
	for _, input := range []string{
		"{}", "{\"accounts\":{},\"unknown\":true}",
		"{\"accounts\":{\"a\":\"alice\",\"a\":\"bob\"}}",
		"{\"accounts\":{},\"accounts\":{}}",
		"{\"accounts\":{\"a\":\"missing\"}}",
		"{\"accounts\":{\"../a\":\"alice\"}}",
		"{\"accounts\":{},\"default\":\"a\"}",
		"{\"accounts\":{}}{}",
	} {
		if _, err := parsePolicy(strings.NewReader(input), testAccount); err == nil {
			t.Errorf("accepted %s", input)
		}
	}
	if _, err := lookup("root"); err == nil {
		t.Error("accepted root account")
	}
	if os.Getuid() != 0 {
		if err := Run([]string{}); err == nil {
			t.Error("non-root invocation accepted")
		}
	}
}

func TestChildPlan(t *testing.T) {
	a, _ := testAccount("alice")
	l := launcher{binary: "/usr/bin/rootplex"}
	t.Setenv("ROOTPLEX_SERVER", "http://invalid.example")
	cmd := l.command(a, "/run/private/test.sock", nil)
	if cmd.SysProcAttr.Credential.Uid != 1001 || cmd.SysProcAttr.Credential.Gid != 1002 || !slices.Equal(cmd.SysProcAttr.Credential.Groups, []uint32{1002, 1003}) || len(cmd.ExtraFiles) != 1 {
		t.Fatal("incorrect account credentials or inherited descriptor")
	}
	if !slices.Contains(cmd.Env, "HOME=/home/alice") || strings.Contains(strings.Join(cmd.Env, " "), "invalid.example") {
		t.Fatal("incorrect environment")
	}
	if !slices.Contains(cmd.Args, "login-server:///run/private/test.sock") {
		t.Fatal("missing inherited listener")
	}
}

func TestGatewayAccess(t *testing.T) {
	a, _ := testAccount("alice")
	g := &gateway{policy: &policy{accounts: map[string]account{"a": a}}, active: make(map[net.Conn]string)}
	server, client := net.Pipe()
	defer client.Close()
	defer server.Close()
	for _, tc := range []struct {
		protocol string
		fixture  bool
		code     int
	}{
		{wire.AccountPrefix + "a", false, 403},
		{"", true, 403},
		{wire.AccountPrefix + "missing", true, 403},
		{wire.AccountPrefix + "a," + wire.AccountPrefix + "b", true, 400},
	} {
		r := httptest.NewRequest("GET", "http://localhost/api/control", nil)
		r.Header.Set("Sec-WebSocket-Protocol", tc.protocol)
		ctx := rootConnection(r.Context(), server)
		if tc.fixture {
			ctx = context.WithValue(ctx, origin{}, origin{server})
		}
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r.WithContext(ctx))
		if w.Code != tc.code {
			t.Errorf("unexpected status %d", w.Code)
		}
	}
}

// Use in-memory listeners. No process is started and no user is changed.
type pipeListener struct {
	next chan net.Conn
	done chan struct{}
	once sync.Once
}
type pipeAddr struct{}

func (pipeAddr) Network() string       { return "pipe" }
func (pipeAddr) String() string        { return "test" }
func (l *pipeListener) Addr() net.Addr { return pipeAddr{} }
func (l *pipeListener) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.next:
		return conn, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) dial(ctx context.Context) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.next <- server:
		return client, nil
	case <-ctx.Done():
		client.Close()
		server.Close()
		return nil, ctx.Err()
	}
}

func servePipe(t *testing.T, s *http.Server) *pipeListener {
	l := &pipeListener{next: make(chan net.Conn), done: make(chan struct{})}
	go s.Serve(l)
	t.Cleanup(func() { l.Close(); s.Close() })
	return l
}

func TestAccountProxy(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	backend := servePipe(t, &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/llms.txt" {
			io.WriteString(w, "served")
			return
		}
		if r.Header.Get("Sec-WebSocket-Protocol") != wire.Control {
			http.Error(w, "gateway leaked selector", 400)
			return
		}
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{wire.Control}})
		if err != nil {
			return
		}
		defer conn.CloseNow()
		conn.Write(ctx, websocket.MessageText, []byte("back"))
		conn.Read(ctx)
	})})
	p, err := parsePolicy(strings.NewReader("{\"accounts\":{\"work\":\"alice\"},\"default\":\"work\"}"), testAccount)
	if err != nil {
		t.Fatal(err)
	}
	g := &gateway{policy: p, active: make(map[net.Conn]string), dial: func(ctx context.Context, a account) (net.Conn, error) {
		if a.name != "alice" {
			return nil, fmt.Errorf("wrong account")
		}
		return backend.dial(ctx)
	}}
	front := servePipe(t, &http.Server{Handler: g, ConnContext: func(ctx context.Context, c net.Conn) context.Context {
		return context.WithValue(ctx, origin{}, origin{c})
	}})
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return front.dial(ctx) }}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr}
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://gateway.test/llms.txt", nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || string(body) != "served" {
		t.Fatal("failed HTTP proxy", err)
	}
	ws, upgraded, err := websocket.Dial(ctx, "ws://gateway.test/api/control", &websocket.DialOptions{HTTPClient: client, Subprotocols: []string{wire.Control, wire.AccountPrefix + "work"}})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	if upgraded.Header.Get("Rootplex-Account-Gateway") != "1" {
		t.Error("proxied WebSocket did not identify the account gateway")
	}
	_, message, err := ws.Read(ctx)
	if err != nil || string(message) != "back" {
		t.Fatal("failed WebSocket proxy", err)
	}
	g.replace(&policy{})
	if _, _, err := ws.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatal("revoked connection not dropped promptly")
	}
}
