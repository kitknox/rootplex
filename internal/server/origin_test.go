package server

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	ws "github.com/coder/websocket"
)

type originNode string

func (n originNode) browserHost() string { return string(n) }

func TestBrowserListenerIdentity(t *testing.T) {
	s := newServer(Config{})
	addr := &net.TCPAddr{IP: net.ParseIP("fd7a:115c:a1e0::1"), Port: 7297}
	ctx := context.WithValue(t.Context(), http.LocalAddrContextKey, addr)
	ctx = context.WithValue(ctx, identity{}, originNode("studio.test"))
	for host, want := range map[string]bool{
		"[fd7a:115c:a1e0::1]:7297": true,
		"[fd7a:115c:a1e0::2]:7297": false,
		"Studio.Test.:7297":        true,
		"another.test:7297":        false,
		"studio.test:80":           false,
	} {
		r := httptest.NewRequestWithContext(ctx, "GET", "http://"+host+"/api/control", nil)
		r.Header.Set("Origin", "http://"+host)
		r.Header.Set("X-Forwarded-Host", "studio.test:7297")
		r.Header.Set("X-Forwarded-Proto", "https")
		if s.allowBrowserHost(r) != want {
			t.Errorf("browser host %s, want admission %v", host, want)
		}
	}
}

func TestBrowserProtectedTransports(t *testing.T) {
	s := newServer(Config{})
	ctx := context.WithValue(t.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8888})
	paired := context.WithValue(ctx, identity{}, M{"kind": "paired_device"})
	proxy := context.WithValue(ctx, http.LocalAddrContextKey, &net.UnixAddr{Name: "/private/proxy", Net: "unix"})
	for _, r := range []*http.Request{
		httptest.NewRequestWithContext(ctx, "GET", "https://studio.test/api/control", nil),
		httptest.NewRequestWithContext(paired, "GET", "http://studio.test/api/control", nil),
		httptest.NewRequestWithContext(proxy, "GET", "http://studio.test/api/control", nil),
	} {
		r.Header.Set("Origin", r.URL.Scheme+"://"+r.Host)
		if !s.allowBrowserHost(r) {
			t.Errorf("checked a protected transport against its backend address, %v", r.URL)
		}
	}
}

func TestSocketModeAccessPolicy(t *testing.T) {
	for _, tc := range []struct {
		mode os.FileMode
		uid  int
		want int
	}{
		{0600, os.Getuid(), 200},
		{0600, os.Getuid() + 1, 403},
		{0660, os.Getuid() + 1, 200},
	} {
		s := newServer(Config{SocketMode: tc.mode})
		s.initCatalog()
		ctx := context.WithValue(t.Context(), identity{}, peer(tc.uid, 0, 1))
		r := httptest.NewRequestWithContext(ctx, "GET", "/api/help", nil)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != tc.want || w.Code == 200 && !strings.Contains(w.Body.String(), "server.stop") {
			t.Errorf("mode %o, uid %d: got status %d, want %d and local help for admitted users", tc.mode, tc.uid, w.Code, tc.want)
		}
	}
}

// Verify both upgrades. A plain HTTP listener cannot use matching names
// from two browser-supplied headers as proof of its own identity.
func TestBrowserOriginPolicy(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if errors.Is(err, syscall.EPERM) {
		t.Skip("sandbox prohibits loopback sockets")
	}
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_, port, _ := net.SplitHostPort(addr)
	s := newServer(Config{Anonymous: true, Endpoints: []string{"http://studio.test:" + port}, Origins: []string{"https://web.test", "*.trusted.test"}})
	httpd := &http.Server{Handler: s, ConnContext: connection}
	go httpd.Serve(ln)
	defer httpd.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	for _, tc := range []struct {
		name, host string
		origins    []string
		allow      bool
	}{
		{"native alias", "proxy.example", nil, true},
		{"native address", addr, nil, true},
		{"same IP", addr, []string{"http://" + addr}, true},
		{"loopback", "localhost:" + port, []string{"http://localhost:" + port}, true},
		{"configured name", "studio.test:" + port, []string{"http://studio.test:" + port}, true},
		{"allowed origin", addr, []string{"https://web.test"}, true},
		{"allowed alias", "console.trusted.test", []string{"https://console.trusted.test"}, true},
		{"unknown alias", "outside.test:" + port, []string{"http://outside.test:" + port}, false},
		{"wrong address", "192.0.2.1:" + port, []string{"http://192.0.2.1:" + port}, false},
		{"wrong port", "localhost:1", []string{"http://localhost:1"}, false},
		{"ambiguous", addr, []string{"http://" + addr, "https://outside.test"}, false},
		{"opaque", addr, []string{"null"}, false},
		{"different origin", addr, []string{"https://outside.test"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for route, proto := range map[string]string{"control": control, "data": termProto} {
				header := http.Header{}
				for _, origin := range tc.origins {
					header.Add("Origin", origin)
				}
				conn, res, err := ws.Dial(ctx, "http://"+addr+"/api/"+route, &ws.DialOptions{Host: tc.host, HTTPHeader: header, Subprotocols: []string{proto}})
				if conn != nil {
					conn.CloseNow()
				}
				if tc.allow && err != nil || !tc.allow && (err == nil || res == nil || res.StatusCode != http.StatusForbidden) {
					t.Errorf("%s allow=%v, got %v", route, tc.allow, err)
				}
			}
		})
	}
}
