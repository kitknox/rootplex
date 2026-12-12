//go:build !tailscale

package server

import (
	"net"
	"net/url"
)

func (s *Server) listenTailnet(string, *url.URL) (net.Listener, error) {
	return nil, unsupported("tailnet listeners require a build with -tags tailscale")
}
