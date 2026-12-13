//go:build !tailscale

package server

import (
	"context"
	"net"
	"net/url"
)

func (s *Server) listenTailnet(string, *url.URL) (net.Listener, error) {
	return nil, unsupported("tailnet listeners require a build with -tags tailscale")
}

func openRexTailnet(context.Context, Config) (net.Listener, M, string, error) {
	return nil, nil, "", unsupported("rebuild with -tags tailscale for direct Rex connections")
}
