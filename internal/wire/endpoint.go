package wire

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
)

// ParseEndpoint resolves a client address. Only an explicit scheme may
// select plaintext transport, including when a port or account is present.
func ParseEndpoint(address string) (*url.URL, error) {
	if address == "" || strings.ContainsAny(address, "\x00\r\n") {
		return nil, errors.New("invalid server address")
	}
	if filepath.IsAbs(address) {
		return &url.URL{Scheme: "unix", Path: address}, nil
	}
	if !strings.Contains(address, "://") {
		address = "https://" + address
	}
	u, err := url.Parse(address)
	if err != nil {
		return nil, err
	}
	switch u.Scheme {
	case "unix":
		if u.Host != "" || !filepath.IsAbs(u.Path) || strings.ContainsAny(u.Path, "\x00\r\n") {
			return nil, errors.New("expected an absolute Unix socket path")
		}
	case "http", "https", "ws", "wss":
		if u.Hostname() == "" {
			return nil, errors.New("missing host")
		}
	default:
		return nil, fmt.Errorf("unknown endpoint scheme %q", u.Scheme)
	}
	return u, nil
}
