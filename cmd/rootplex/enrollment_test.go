package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/kitknox/rootplex/internal/cli"
	"github.com/kitknox/rootplex/internal/wire"
)

// A control peer accepts even requests that the real server would deny.
// Count what arrived, independently of the CLI's final exit status.
type enrollmentPeer struct {
	hosts      []cli.M
	keys       atomic.Int32
	viaGateway bool
}

func (p *enrollmentPeer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{wire.Control}})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var hello cli.M
	if wsjson.Read(ctx, conn, &hello) != nil || hello["type"] != "hello" {
		return
	}
	if wsjson.Write(ctx, conn, cli.M{"type": "welcome", "protocol": wire.Control, "api_revision": wire.MinimumClientRevision}) != nil {
		return
	}
	for {
		var request cli.M
		if wsjson.Read(ctx, conn, &request) != nil {
			return
		}
		payload, _ := request["payload"].(cli.M)
		if payload["auth_key"] == "dummy-enrollment-value" {
			p.keys.Add(1)
		}
		result := cli.M{}
		if request["method"] == "server.whoami" {
			principal := cli.M{"kind": "peer", "transport": "unix"}
			if p.viaGateway {
				principal["path"] = []string{"login-server"}
			}
			result["principal"] = principal
		}
		if request["method"] == "hosts.list" {
			result["hosts"] = p.hosts
		}
		if wsjson.Write(ctx, conn, cli.M{"type": "response", "id": request["id"], "payload": result}) != nil {
			return
		}
	}
}

func enrollmentListener(t *testing.T, network, address string, handler http.Handler) string {
	t.Helper()
	ln, err := net.Listen(network, address)
	if errors.Is(err, syscall.EPERM) {
		t.Skip("sandbox prohibits sockets")
	}
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: handler}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return ln.Addr().String()
}

func TestEnrollmentDestination(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "rp-key-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	t.Setenv("HOME", dir)
	t.Setenv("XDG_STATE_HOME", dir)
	key := filepath.Join(dir, "key")
	if err := os.WriteFile(key, []byte("dummy-enrollment-value\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var peer enrollmentPeer
	remote := "http://" + enrollmentListener(t, "tcp", "127.0.0.1:0", &peer)
	socket := enrollmentListener(t, "unix", filepath.Join(dir, "forwarded.sock"), &peer)
	gateway := &enrollmentPeer{viaGateway: true}
	implicit := enrollmentListener(t, "unix", filepath.Join(dir, "implicit.sock"), gateway)
	marked := enrollmentListener(t, "unix", filepath.Join(dir, "marked.sock"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Rootplex-Account-Gateway", "1")
		peer.ServeHTTP(w, r)
	}))
	redirect := enrollmentListener(t, "unix", filepath.Join(dir, "redirect.sock"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/control" {
			http.Redirect(w, r, remote+"/control", http.StatusTemporaryRedirect)
			return
		}
		peer.ServeHTTP(w, r)
	}))
	base, _, _ := defaults()
	if err := os.MkdirAll(base, 0700); err != nil {
		t.Fatal(err)
	}
	directory := &enrollmentPeer{hosts: []cli.M{
		{"label": "network", "endpoints": []string{remote}},
		{"label": "forwarded", "endpoints": []string{socketURL(socket)}},
	}}
	enrollmentListener(t, "unix", filepath.Join(base, "server.sock"), directory)
	enable := []string{"server", "tailscale", "enable", "--auth-key-file", key}
	api := []string{"api", "call", "server.tailscale.enable", "{\"auth_key\":\"dummy-enrollment-value\",\"allow_tailnet_members\":false}"}
	for _, tc := range []struct {
		name, env        string
		options, command []string
		allow            bool
	}{
		{"direct", "", []string{"-S", remote}, enable, false},
		{"inherited", remote, nil, []string{"server", "tailscale", "on", "--auth-key-file", key}, false},
		{"override", socket, []string{"--server", remote}, enable, false},
		{"label", "", []string{"-S", "network"}, enable, false},
		{"gateway", socket, []string{"--account", "alice"}, enable, false},
		{"gateway-url", "unix://alice@" + socket, nil, enable, false},
		{"default-account", implicit, nil, enable, false},
		{"default-account-generic", implicit, nil, api, false},
		{"gateway-upgrade", marked, nil, enable, false},
		{"redirect", redirect, nil, enable, false},
		{"generic", remote, nil, api, false},
		{"generic-label", "network", nil, api, false},
		{"generic-gateway", socket, []string{"--account", "alice"}, api, false},
		{"generic-alias", remote, nil, []string{"api", "call", "server.tailscale.on", "{\"auth\\u005fkey\":\"dummy-enrollment-value\"}"}, false},
		{"unix", socket, nil, enable, true},
		{"unix-override", remote, []string{"-S", socket}, enable, true},
		{"unix-label", "forwarded", nil, enable, true},
		{"unix-generic", socketURL(socket), nil, api, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ROOTPLEX_SERVER", tc.env)
			before := peer.keys.Load() + gateway.keys.Load()
			args := append([]string{"--autostart=false", "--timeout=2s"}, tc.options...)
			err := run(append(args, tc.command...))
			got := peer.keys.Load() + gateway.keys.Load() - before
			if tc.allow {
				if err != nil || got != 1 {
					t.Fatalf("local command forwarded %d credentials: %v", got, err)
				}
			} else if err == nil || got != 0 || strings.Contains(err.Error(), "dummy-enrollment-value") {
				t.Fatalf("unsafe command forwarded %d credentials: %v", got, err)
			}
			if directory.keys.Load() != 0 {
				t.Error("the host directory received a credential")
			}
		})
	}
	if _, err := cli.AdminCall(remote, "", "", time.Second, "server.status", nil); err != nil {
		t.Fatalf("ordinary server status failed on the network: %v", err)
	}
	if _, err := cli.AdminCall(remote, "", "", time.Second, "client.action", cli.M{"args": cli.M{"auth_key": "user data"}}); err != nil {
		t.Fatalf("nested action data was treated as a credential: %v", err)
	}
	if _, err := cli.AdminCallWithPayload(remote, "", "", time.Second, "server.tailscale.enable", func() (cli.M, error) {
		t.Fatal("read credential input before checking the peer")
		return nil, nil
	}); err == nil {
		t.Fatal("accepted a network destination for enrollment")
	}
}
