//go:build tailcat

package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/tailscale/tailcat"
	"tailscale.com/types/key"
)

// Provide a ready listener identity without starting a relay or a VPN.
func offlinePairing(t *testing.T) *pairing {
	t.Helper()
	s := newServer(Config{Dir: t.TempDir()})
	s.initCatalog()
	p := newPairing(s).(*pairing)
	p.store = pairStore{Key: key.NewNode(), PSK: tailcat.NewPresharedKey(), Relay: pairRelay{ID: 513}}
	p.run = &pairRun{node: &tailcat.Server{}, ready: make(chan struct{}), cancel: func() {}}
	close(p.run.ready)
	t.Cleanup(p.close)
	return p
}

func askPair(t *testing.T, p *pairing, peer, method, secret string) M {
	t.Helper()
	body, _ := json.Marshal(M{"name": "Sample device", "token": secret})
	r := httptest.NewRequest(method, "/pair", bytes.NewReader(body))
	r = r.WithContext(context.WithValue(r.Context(), pairPeer{}, pairPeer{run: p.run, id: peer}))
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	var response M
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil {
		t.Fatalf("%s /pair: %d %s", method, w.Code, w.Body.String())
	}
	return response
}

func pairCommand(t *testing.T, p *pairing, cmd, id string) M {
	t.Helper()
	result, err := p.call("server.pairing."+cmd, M{"device_id": id, "name": "Test Server+\n"})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestPairingLinkAndApproval(t *testing.T) {
	p := offlinePairing(t)
	id := key.NewNode().Public().String()
	other := key.NewNode().Public().String()
	opened := pairCommand(t, p, "open", "")
	link, err := url.Parse(str(opened, "link"))
	if err != nil || link.Scheme != "rex" || link.Host != "pair" || link.Query().Get("n") != "Test Server+" || strings.Contains(link.RawQuery, "+") {
		t.Fatal("invalid pairing link")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(link.Query().Get("a"), "rx"))
	node := p.store.Key.Public().Raw32()
	disco := tailcat.DiscoPublicForNode(p.store.Key).Raw32()
	if err != nil || len(raw) != 107 || !bytes.Equal(raw[:3], []byte{1, 1, 32}) || !bytes.Equal(raw[3:35], node[:]) ||
		!bytes.Equal(raw[37:69], disco[:]) || !bytes.Equal(raw[71:103], p.store.PSK[:]) || binary.BigEndian.Uint16(raw[105:]) != 513 {
		t.Fatal("incorrect pairing address fields")
	}
	if len(pairName(strings.Repeat("a", 63)+"©")) != 63 || !utf8.ValidString(pairName(strings.Repeat("a", 63)+"©")) {
		t.Fatal("split Unicode server name")
	}
	secret := link.Query().Get("t")
	if secret == "" {
		t.Fatal("missing pairing token")
	}
	if askPair(t, p, id, "POST", secret+"x")["state"] != "not_pairing" || p.request != nil {
		t.Fatal("accepted an invalid token")
	}
	resp := askPair(t, p, id, "POST", secret)
	if resp["state"] != "waiting" || len(str(resp, "code")) != 6 {
		t.Fatal("missing verification code")
	}
	request := obj(p.status()["request"])
	if request["code"] != resp["code"] || request["device_id"] != id {
		t.Fatal("incorrect pending device")
	}
	if askPair(t, p, other, "POST", secret)["state"] != "busy" {
		t.Fatal("concurrent request replaced first device")
	}
	if _, err = p.call("server.pairing.confirm", M{"device_id": other}); err == nil {
		t.Fatal("approved wrong device")
	}

	// A peer must not enter the main HTTP server on its token alone.
	check := func(peer string, want int) {
		t.Helper()
		r := httptest.NewRequest("GET", "/api/help", nil)
		r.Header.Set("X-Device-Id", id)
		if peer != "" {
			r = r.WithContext(context.WithValue(r.Context(), pairPeer{}, pairPeer{run: p.run, id: peer}))
		}
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("device returned HTTP %d, expected %d", w.Code, want)
		}
	}
	check(id, 403)
	pairCommand(t, p, "confirm", id)
	check(id, 200)
	check(other, 403)
	check("", 403)
	if askPair(t, p, id, "GET", "")["state"] != "allowed" || askPair(t, p, other, "POST", secret)["state"] != "not_pairing" {
		t.Fatal("confirmation did not consume one link")
	}
	var saved pairStore
	if err := p.s.read(pairFile, &saved); err != nil || len(saved.Devices) != 1 || saved.address() != p.store.address() {
		t.Fatal("paired identity not persisted")
	}
	path := filepath.Join(p.s.cfg.Dir, pairFile)
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0600 {
		t.Fatal("pairing file not private")
	}
	if data, err := os.ReadFile(path); err != nil || bytes.Contains(data, []byte(secret)) {
		t.Fatal("one-time token saved")
	}
	server, peer := net.Pipe()
	defer peer.Close()
	p.conns[server] = id
	if !flag(p.status()["devices"].([]M)[0], "connected") {
		t.Fatal("incorrect live connection count")
	}
	pairCommand(t, p, "remove", id)
	check(id, 403)
	peer.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := peer.Read(make([]byte, 1)); err == nil || os.IsTimeout(err) {
		t.Fatal("removal did not terminate device connections")
	}
}

func TestPairingRejectionAndRotation(t *testing.T) {
	p := offlinePairing(t)
	id := key.NewNode().Public().String()
	other := key.NewNode().Public().String()
	pairCommand(t, p, "open", "")
	old := p.secret
	askPair(t, p, id, "POST", old)
	pairCommand(t, p, "open", "")
	if p.request != nil || askPair(t, p, id, "POST", old)["state"] != "not_pairing" {
		t.Fatal("link not rotated")
	}
	askPair(t, p, id, "POST", p.secret)
	pairCommand(t, p, "reject", id)
	if askPair(t, p, id, "POST", p.secret)["state"] != "refused" {
		t.Fatal("rejected key reused link")
	}
	if askPair(t, p, other, "POST", p.secret)["state"] != "waiting" {
		t.Fatal("rejection blocked next device")
	}
	askPair(t, p, other, "DELETE", "")
	if p.request != nil {
		t.Fatal("withdrawal ignored")
	}
	pairCommand(t, p, "close", "")
	if p.status()["open_until"] != nil || p.secret != "" {
		t.Fatal("window remained open")
	}
}

func TestPairingCloseDuringStartup(t *testing.T) {
	p := offlinePairing(t)
	ready := make(chan struct{})
	p.run.ready = ready
	result := make(chan error, 1)
	go func() { _, err := p.call("server.pairing.open", M{}); result <- err }()
	deadline := time.Now().Add(time.Second)
	for {
		p.mu.Lock()
		started := p.window != 0
		p.mu.Unlock()
		if started {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("pairing startup did not begin")
		}
		time.Sleep(time.Millisecond)
	}
	pairCommand(t, p, "close", "")
	close(ready)
	if err := <-result; err == nil {
		t.Error("a late open survived closing pairing")
	}
	if p.status()["open_until"] != nil {
		t.Fatal("closed pairing reopened unexpectedly")
	}
	p.close()
	if _, err := p.call("server.pairing.open", M{}); err == nil {
		t.Fatal("pairing restarted after shutdown")
	}
}

func TestBundledRelay(t *testing.T) {
	t.Setenv("ROOTPLEX_RELAY_LIST", "")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r, err := fetchRelay(ctx)
	if err != nil || r.ID != 1001 || r.Host != "derp1f.tailscale.com" {
		t.Fatal(r, err)
	}
	t.Setenv("ROOTPLEX_RELAY_LIST", ":invalid")
	if _, err = fetchRelay(t.Context()); err == nil {
		t.Fatal("ignored explicit relay override")
	}
}
