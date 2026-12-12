package main

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"strings"

	"rootplex/internal/setup"
)

type serverChoice struct {
	name, endpoint, source string
}

func socketURL(path string) string {
	return (&url.URL{Scheme: "unix", Path: path}).String()
}

// Named local sockets resolve without contacting the host directory.
func selectServer(base, flag, env, saved string) serverChoice {
	value, source := flag, "-S"
	if value == "" {
		value, source = env, "ROOTPLEX_SERVER"
	}
	if value == "" {
		value, source = saved, "saved"
	}
	if value == "" {
		value, source = "rootplex", "default"
	}
	if filepath.IsAbs(value) {
		value = socketURL(value)
	}
	// A pane can inherit its server's full socket URL in ROOTPLEX_SERVER.
	for _, name := range setup.LocalServers() {
		endpoint := socketURL(filepath.Join(filepath.Dir(base), name, "server.sock"))
		if strings.EqualFold(value, name) || value == endpoint {
			return serverChoice{name, endpoint, source}
		}
	}
	return serverChoice{"", value, source}
}

func (s serverChoice) display() string {
	if !strings.Contains(s.endpoint, ":") {
		return fmt.Sprintf("host %q (%s)", s.endpoint, s.source)
	}
	address := s.endpoint
	if !strings.Contains(address, "://") {
		address = "http://" + address
	}
	u, err := url.Parse(address)
	if err == nil && u.Scheme == "unix" && u.Host == "" {
		name := s.name
		if name == "" {
			name = "custom"
		}
		return fmt.Sprintf("%s (%s)  %s", name, s.source, u.Path)
	}
	// A custom URL can contain credentials, a gateway path or a query.
	if err == nil && u.Host != "" {
		return fmt.Sprintf("custom (%s)  %s://%s", s.source, u.Scheme, u.Host)
	}
	return fmt.Sprintf("custom (%s)", s.source)
}

func useServer(out io.Writer, base, flag, env string, args []string) error {
	if len(args) > 1 {
		return errors.New("usage: rootplex use [rootplex|rex|default]")
	}
	if len(args) == 1 {
		name := strings.ToLower(args[0])
		if err := setup.SetServerPreference(name); err != nil {
			return err
		}
		if name == "default" {
			fmt.Fprintln(out, "Cleared server preference.")
		}
	}
	saved, err := setup.ServerPreference()
	if err != nil {
		return err
	}
	if saved != "" && (flag != "" || env != "") {
		fmt.Fprintf(out, "Saved preference is %s.\n", saved)
	}
	_, err = fmt.Fprintln(out, selectServer(base, flag, env, saved).display())
	return err
}
