//go:build tailscale

package server

import (
	"net/http/httptest"
	"net/netip"
	"testing"

	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
)

func TestHostTailnetSelfPolicy(t *testing.T) {
	for _, proxy := range []bool{false, true} {
		for _, allow := range []bool{false, true} {
			api := &localWho{}
			self := &ipnstate.PeerStatus{ID: "local", NodeID: 21, UserID: 7, DNSName: "studio.test."}
			api.status = &ipnstate.Status{BackendState: "Running", Self: self, TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.80.0.2")}}
			node := &tailcfg.Node{User: 7, ID: 21, StableID: "local", Name: "studio.test."}
			api.who = &apitype.WhoIsResponse{Node: node}
			conn := &tailnetConn{api: api, proxied: proxy, allow: allow}
			check := func(addr string, want bool) {
				t.Helper()
				r := httptest.NewRequest("GET", "http://studio.test/api/help", nil)
				r.RemoteAddr = netip.AddrPortFrom(netip.MustParseAddr(addr), 1234).String()
				r.Header.Set("X-Forwarded-Proto", "https")
				r.Header.Set("X-Forwarded-For", addr)
				if got := conn.TailnetPrincipal(r) != nil; got != want {
					t.Errorf("proxy=%v allow=%v source=%s node=%s admitted=%v, want %v", proxy, allow, addr, node.StableID, got, want)
				}
			}
			check("100.80.0.2", true)
			conn.denySelf = true
			check("100.80.0.2", false)
			check("100.80.0.3", false)
			node.ID = 22
			check("100.80.0.3", false)
			node.StableID = "other"
			node.Name = "laptop.test."
			check("100.80.0.3", true)
			check("100.80.0.2", false)
			node.User = 8
			check("100.80.0.3", allow)
			node.User = 7
			self.ID, self.NodeID = "", 0
			api.status.TailscaleIPs = nil
			check("100.80.0.3", false)
			self.TailscaleIPs = []netip.Addr{netip.MustParseAddr("fd7a:115c:a1e0::1"), netip.MustParseAddr("100.80.0.2")}
			check("fd7a:115c:a1e0::1", false)
			check("fd7a:115c:a1e0::2", true)
			check("::ffff:100.80.0.2", false)
		}
	}
}
