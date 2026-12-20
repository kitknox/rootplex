package cli

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/kitknox/rootplex/internal/wire"
)

func TestRemoteEndpointDefaults(t *testing.T) {
	for address, want := range map[string]string{
		"server.example":                   "https://server.example",
		"server.example:7297":              "https://server.example:7297",
		"[::1]:7297":                       "https://[::1]:7297",
		"alice@server.example:7297/prefix": "https://alice@server.example:7297/prefix",
		"https://host:443":                 "https://host:443",
		"http://host:80":                   "http://host:80",
		"ws://host:80":                     "ws://host:80",
		"wss://host:443":                   "wss://host:443",
		"/tmp/example.sock":                "unix:///tmp/example.sock",
		"unix:///tmp/example.sock":         "unix:///tmp/example.sock",
	} {
		u, err := endpointURL(address)
		if err != nil || u.String() != want {
			t.Errorf("%s resolved to %v, %v, want %s", address, u, err, want)
		}
	}
}

func TestTransportRedirects(t *testing.T) {
	secure := httptest.NewRequest("GET", "https://server.example/api/control", nil)
	plain := httptest.NewRequest("GET", "http://server.example/api/control", nil)
	if checkRedirect(plain, []*http.Request{secure}) == nil ||
		checkRedirect(plain, []*http.Request{plain, secure}) == nil {
		t.Fatal("accepted transport downgrade")
	}
	if checkRedirect(secure, []*http.Request{secure}) != nil ||
		checkRedirect(secure, []*http.Request{plain}) != nil ||
		checkRedirect(plain, []*http.Request{plain}) != nil {
		t.Fatal("blocked an ordinary redirect")
	}
}

func TestEnrollmentLocalPeer(t *testing.T) {
	_, socket := startTestServer(t)
	stop := errors.New("stop before enrollment")
	_, err := AdminCallWithPayload(socket, "", "", 3*time.Second, "server.tailscale.enable", func() (M, error) {
		return nil, stop
	})
	if !errors.Is(err, stop) {
		t.Fatalf("private server rejected before key input: %v", err)
	}
}

func loopbackPeer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if errors.Is(err, syscall.EPERM) {
		t.Skip("sandbox prohibits loopback sockets")
	}
	if err != nil {
		t.Fatal(err)
	}
	s := &httptest.Server{Listener: ln, Config: &http.Server{Handler: handler}}
	s.Start()
	t.Cleanup(s.Close)
	return s
}

func replyServer(t *testing.T, reply M) *client {
	t.Helper()
	server := loopbackPeer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{wire.Control}})
		if err != nil {
			t.Error(err)
			return
		}
		defer ws.CloseNow()
		for _, response := range []M{{"type": "welcome", "protocol": wire.Control, "api_revision": wire.MinimumClientRevision}, reply} {
			if _, _, err := ws.Read(r.Context()); err != nil {
				t.Error(err)
				return
			}
			data, _ := json.Marshal(response)
			if err := ws.Write(r.Context(), websocket.MessageText, data); err != nil {
				t.Error(err)
				return
			}
		}
	}))
	c := &client{endpoint: server.URL, timeout: 3 * time.Second}
	if err := c.connect(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.conn.CloseNow() })
	return c
}

func TestSavedHostTransport(t *testing.T) {
	var requests atomic.Int32
	peer := loopbackPeer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	for _, endpoint := range []string{peer.URL, strings.TrimPrefix(peer.URL, "http://")} {
		requests.Store(0)
		host := M{"label": "test", "endpoints": []string{endpoint}}
		c := replyServer(t, M{"type": "response", "id": "1", "payload": M{"hosts": []M{host}}})
		if err := c.useHost("test"); err == nil {
			t.Fatal("connected to a rejecting peer")
		}
		if (requests.Load() > 0) != (endpoint == peer.URL) {
			t.Errorf("%s sent %d plaintext requests", endpoint, requests.Load())
		}
	}
}

func TestRemoteErrorText(t *testing.T) {
	t.Run("resolution", func(t *testing.T) {
		result := M{"status": "missing\t", "reason": "first\r\n\x1b[2K"}
		c := replyServer(t, M{"type": "response", "id": "1", "payload": M{"results": []M{result}}})
		if _, err := c.resolve("session", "session"); err == nil || strings.ContainsAny(err.Error(), "\t\r\n\x1b") {
			t.Fatalf("unsafe resolution diagnostic %q", err)
		}
	})
	for _, text := range []string{"use a different name", "a\x1b[2Kz\r\n\u009b\u009d\x07", "abc\u202e\u2028\u2066"} {
		errFields := M{"message": text, "code": "bad" + text}
		c := replyServer(t, M{"type": "response", "id": "1", "error": errFields})
		_, err := c.call("test", nil)
		if err == nil || strings.ContainsAny(err.Error(), "\x1b\r\n\u009b\u009d\x07\u202e\u2028\u2066") || !strings.Contains(err.Error(), "bad") {
			t.Errorf("unsafe or missing diagnostic %q", err)
		}
		if text == "use a different name" && err.Error() != "test: use a different name (baduse a different name)" {
			t.Errorf("changed ordinary diagnostic %q", err)
		}
	}
}

func TestSavedHostNegotiation(t *testing.T) {
	for _, rev := range []int{31, 57} {
		peer := loopbackPeer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{wire.Control}})
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.CloseNow()
			if _, _, err = conn.Read(r.Context()); err != nil {
				t.Error(err)
				return
			}
			data, _ := json.Marshal(M{"type": "welcome", "protocol": wire.Control, "api_revision": rev, "limits": M{"max_message_bytes": 65536}, "client": M{"id": "destination"}})
			if err = conn.Write(r.Context(), websocket.MessageText, data); err != nil {
				t.Error(err)
			}
		}))
		host := M{"label": "other", "endpoints": []string{peer.URL}}
		c := replyServer(t, M{"type": "response", "id": "1", "payload": M{"hosts": []M{host}}})
		c.revision = 88 - rev
		c.clientID = "source"
		if err := c.useHost("other"); err != nil {
			t.Fatal(err)
		}
		if c.revision != rev || c.messageLimit != 65536 || c.clientID != "destination" {
			t.Fatalf("saved host kept stale connection state: %d %d %s", c.revision, c.messageLimit, c.clientID)
		}
	}
}
