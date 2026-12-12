//go:build tailscale

package server

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
	"tailscale.com/types/views"
)

// No node is enrolled in these tests. Exercise access decisions using the
// same status and WhoIs values that tsnet returns to the HTTPS handler.
type tailTestAPI struct {
	tailLocal
	status   *ipnstate.Status
	who      *apitype.WhoIsResponse
	hostname string
	logins   int
}

func (a *tailTestAPI) StatusWithoutPeers(context.Context) (*ipnstate.Status, error) {
	return a.status, nil
}

func (a *tailTestAPI) WhoIs(context.Context, string) (*apitype.WhoIsResponse, error) {
	return a.who, nil
}

func (a *tailTestAPI) StartLoginInteractive(context.Context) error { a.logins++; return nil }
func (a *tailTestAPI) EditPrefs(_ context.Context, m *ipn.MaskedPrefs) (*ipn.Prefs, error) {
	if m.HostnameSet {
		a.hostname = m.Hostname
	}
	return &m.Prefs, nil
}

func TestTailIdentity(t *testing.T) {
	s := newServer(Config{Dir: t.TempDir()})
	s.initCatalog()
	tail := newTail(s).(*tailNetwork)
	api := &tailTestAPI{status: &ipnstate.Status{BackendState: "Running", Self: &ipnstate.PeerStatus{UserID: 7}}}
	node := &tailNode{api: api}
	tail.node = node
	tail.current = tail.describe(api.status, true, false)
	check := func(want int) {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "https://rootplex.example.test/llms.txt", nil)
		r.Header.Set("Tailscale-User-Login", "not-an-identity")
		tail.serve(node, w, r)
		if w.Code != want {
			t.Errorf("expected HTTP %d, got %d", want, w.Code)
		}
	}
	check(403)
	api.who = &apitype.WhoIsResponse{Node: &tailcfg.Node{User: 7, Name: "laptop.example.test."}}
	check(200)
	api.who.Node.User = 8
	check(403)
	api.who.Node.User = 7
	api.who.Node.Tags = []string{"tag:server"}
	check(403)
	api.who.Node.Tags = nil
	tags := views.SliceOf([]string{"tag:server"})
	api.status.Self.Tags = &tags
	check(403)
	if _, err := tail.call("server.tailscale.enable", M{"allow_tailnet_members": true}); err != nil {
		t.Fatal(err)
	}
	check(200)
	api.status.BackendState = "NeedsLogin"
	check(403)
	api.status.BackendState = "Running"
	tail.node = nil
	check(403)
}

func TestTailStatus(t *testing.T) {
	s := newServer(Config{Dir: t.TempDir()})
	s.initCatalog()
	tail := newTail(s).(*tailNetwork)
	local, remote := make(chan []byte, 1), make(chan []byte, 1)
	s.clients["local"] = &client{scope: "session", peer: M{"kind": "peer"}, conn: &connectionState{out: local}}
	s.clients["remote"] = &client{scope: "session", peer: M{"kind": "paired_device"}, conn: &connectionState{out: remote}}
	st := &ipnstate.Status{BackendState: "NeedsLogin", AuthURL: "https://example.test/private"}
	tail.publish(tail.describe(st, false, false))
	if !strings.Contains(string(<-local), st.AuthURL) {
		t.Error("missing login URL")
	}
	if strings.Contains(string(<-remote), "private") {
		t.Error("login URL visible remotely")
	}
	st.BackendState = "Running"
	st.Self = &ipnstate.PeerStatus{DNSName: "rootplex.example.test."}
	m := tail.describe(st, true, false)
	if str(obj(m["https"]), "url") != "https://rootplex.example.test" || str(m, "auth_url") != "" {
		t.Fatal(m)
	}
}

func TestTailPrefs(t *testing.T) {
	s := newServer(Config{Dir: t.TempDir()})
	s.initCatalog()
	tail := newTail(s).(*tailNetwork)
	for _, args := range []M{
		{"hostname": "-invalid"},
		{"hostname": strings.Repeat("x", 64)},
		{"control_url": "https://me:secret@example.test"},
		{"advertise_tags": []string{"tag:ok"}},
		{"advertise_tags": []any{"broken"}, "allow_tailnet_members": true},
	} {
		if _, _, err := tail.options(args); err == nil {
			t.Errorf("expected rejection for %v", args)
		}
	}
	if _, err := tail.call("server.tailscale.login", nil); err == nil {
		t.Error("login allowed while disabled")
	}
	api := &tailTestAPI{}
	tail.node = &tailNode{api: api}
	if _, err := tail.call("server.tailscale.login", nil); err != nil || api.logins != 1 {
		t.Error("login request not delivered")
	}
	if _, err := tail.call("server.tailscale.login", nil); err != nil || api.logins != 1 {
		t.Error("started a second sign-in before the link appeared")
	}
	if _, err := tail.call("server.tailscale.rename", M{"hostname": "studio-1", "auth_key": "never-save"}); err != nil {
		t.Fatal(err)
	}
	if api.hostname != "studio-1" {
		t.Error("missing node rename")
	}
	path := filepath.Join(s.cfg.Dir, tailPrefsFile)
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0600 {
		t.Fatal("preferences must be owner-only")
	}
	data, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(data), "never-save") {
		t.Fatal("preferences included credentials")
	}
	restored := newTail(s).(*tailNetwork)
	if restored.prefs.Hostname != "studio-1" || restored.node != nil {
		t.Fatal("unexpected restored node state")
	}
}
