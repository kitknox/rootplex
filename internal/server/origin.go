package server

import (
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
)

// On a plaintext socket, matching Host and Origin alone cannot establish
// that the browser intended to contact this listener. Keep native clients
// free to connect by an alias, including through forwarded ports.
func (s *Server) allowBrowserHost(r *http.Request) bool {
	origins := r.Header.Values("Origin")
	if len(origins) == 0 || r.TLS != nil {
		return true
	}
	if p, ok := r.Context().Value(identity{}).(M); ok && str(p, "kind") == "paired_device" {
		// A paired tunnel has already authenticated the device. Its
		// internal TCP address is not the host selected by the client.
		return true
	}
	addr, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	if !ok {
		// Unix connections include the private backend of HTTPS Serve.
		return true
	}
	if len(origins) != 1 {
		return false
	}
	u, err := url.Parse(origins[0])
	if err != nil || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return false
	}
	if !strings.EqualFold(r.Host, u.Host) {
		// The WebSocket acceptor enforces the configured cross-origin rules.
		return true
	}
	if u.Scheme == "http" && s.listenerHost(r, u, addr) {
		return true
	}
	// The acceptor always permits matching Host and Origin. Require an
	// explicit origin pattern for any other same-host name.
	for _, pattern := range s.cfg.Origins {
		target := u.Host
		if strings.Contains(pattern, "://") {
			target = u.Scheme + "://" + target
		}
		if ok, err := path.Match(strings.ToLower(pattern), strings.ToLower(target)); err == nil && ok {
			return true
		}
	}
	return false
}

func (s *Server) listenerHost(r *http.Request, origin *url.URL, addr *net.TCPAddr) bool {
	port := origin.Port()
	if port == "" {
		port = "80"
	}
	if port != strconv.Itoa(addr.Port) {
		return false
	}
	host := strings.TrimSuffix(origin.Hostname(), ".")
	if addr.IP.Equal(net.ParseIP(host)) || addr.IP.IsLoopback() && strings.EqualFold(host, "localhost") {
		return true
	}
	if node, ok := r.Context().Value(identity{}).(interface{ browserHost() string }); ok {
		return host != "" && strings.EqualFold(host, node.browserHost())
	}
	for _, endpoint := range s.cfg.Endpoints {
		u, err := url.Parse(endpoint)
		if err != nil || u.Scheme != "http" && u.Scheme != "tcp" || u.Port() != port && u.Port() != "0" {
			continue
		}
		if host != "" && net.ParseIP(u.Hostname()) == nil && strings.EqualFold(host, strings.TrimSuffix(u.Hostname(), ".")) {
			return true
		}
	}
	return false
}
