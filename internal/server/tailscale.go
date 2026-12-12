//go:build tailscale

package server

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"
	"tailscale.com/types/logger"
)

// Persist only non-secret preferences. tsnet itself manages the enrolled
// node's state, separately from sessions and API results.
type tailPrefs struct {
	Hostname   string `json:"hostname"`
	ControlURL string `json:"control_url,omitempty"`
}

type tailNetwork struct {
	server  *Server
	prefs   tailPrefs
	current M
	node    *tailNode
	loadErr error
}

type tailLocal interface {
	StatusWithoutPeers(context.Context) (*ipnstate.Status, error)
	WhoIs(context.Context, string) (*apitype.WhoIsResponse, error)
	StartLoginInteractive(context.Context) error
	Logout(context.Context) error
	EditPrefs(context.Context, *ipn.MaskedPrefs) (*ipn.Prefs, error)
}

type tailConnKey struct{}

type tailNode struct {
	ts                *tsnet.Server
	api               tailLocal
	http              *http.Server
	cancel            context.CancelFunc
	ready             bool
	loginPendingUntil time.Time
}

const tailPrefsFile = "tailscale.json"

func newTail(s *Server) network {
	t := &tailNetwork{server: s, prefs: tailPrefs{Hostname: "rootplex"}, current: inactive("tailscale").status()}
	t.loadErr = s.read(tailPrefsFile, &t.prefs)
	return t
}

func (t *tailNetwork) status() M { return t.current }

var hostLabel = regexp.MustCompile("^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$")

func (t *tailNetwork) options(args M) (tailPrefs, []string, error) {
	cfg := t.prefs
	if name := str(args, "hostname"); name != "" {
		cfg.Hostname = name
	}
	if !hostLabel.MatchString(cfg.Hostname) {
		return cfg, nil, bad("invalid Tailscale hostname")
	}
	if u := str(args, "control_url"); u != "" {
		cfg.ControlURL = u
	}
	if cfg.ControlURL != "" {
		u, err := url.Parse(cfg.ControlURL)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return cfg, nil, bad("invalid HTTPS control server URL")
		}
	}
	var tags []string
	switch v := args["advertise_tags"].(type) {
	case []string:
		tags = append(tags, v...)
	case []any:
		for _, a := range v {
			tag, _ := a.(string)
			tags = append(tags, tag)
		}
	case nil:
	default:
		return cfg, nil, bad("invalid tag list")
	}
	for _, tag := range tags {
		if err := tailcfg.CheckTag(tag); err != nil {
			return cfg, nil, bad(err.Error())
		}
	}
	if len(tags) > 0 && !flag(args, "allow_tailnet_members") {
		return cfg, nil, bad("tagged devices require allow_tailnet_members")
	}
	return cfg, tags, nil
}

// call and publish run under server.mu. The HTTP serving goroutine never
// holds that lock while waiting for a network request or a TLS handshake.
func (t *tailNetwork) call(method string, args M) (M, error) {
	if t.server.closing {
		return nil, conflict("server shutting down")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	switch method {
	case "server.tailscale.enable":
		if t.loadErr != nil {
			return nil, fmt.Errorf("read Tailscale preferences: %w", t.loadErr)
		}
		if t.node != nil {
			updated := maps.Clone(t.current)
			updated["allow_tailnet_members"] = flag(args, "allow_tailnet_members")
			t.publish(updated)
			break
		}
		cfg, tags, err := t.options(args)
		if err != nil {
			return nil, err
		}
		parent, closeDir, err := t.server.stateDirectory()
		if err != nil {
			return nil, err
		}
		defer closeDir()
		private, err := privateStateChild(parent, "tsnet", true)
		if err != nil {
			return nil, err
		}
		defer private.Close()
		dir := private.Name()
		// tsnet takes a path, so verify that it still identifies the
		// directory we just opened before handing control to tsnet.
		current, err := os.Lstat(dir)
		if info, e := private.Stat(); err != nil || e != nil || !os.SameFile(current, info) {
			return nil, errors.New("Tailscale state directory changed")
		}
		node := &tsnet.Server{Dir: dir, Hostname: cfg.Hostname, ControlURL: cfg.ControlURL, AdvertiseTags: tags,
			AuthKey: str(args, "auth_key"), UserLogf: logger.Discard, Logf: logger.Discard}
		api, err := node.LocalClient()
		// The key is only used by tsnet during initialization.
		node.AuthKey = ""
		if err != nil {
			node.Close()
			return nil, errors.New("could not start the Tailscale node")
		}
		if err = t.server.write(tailPrefsFile, cfg); err != nil {
			node.Close()
			return nil, err
		}
		t.prefs = cfg
		run, stop := context.WithCancel(context.Background())
		n := &tailNode{ts: node, api: api, cancel: stop}
		n.http = &http.Server{ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute,
			ConnContext: func(ctx context.Context, c net.Conn) context.Context { return context.WithValue(ctx, tailConnKey{}, c) },
			Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// WebSockets are hijacked, hence http.Server.Close alone would
				// leave connected shells alive when Tailscale is disabled.
				c := r.Context().Value(tailConnKey{}).(net.Conn)
				stop := context.AfterFunc(run, func() { c.Close() })
				defer stop()
				t.serve(n, w, r)
			})}
		t.node = n
		t.publish(t.describe(nil, false, flag(args, "allow_tailnet_members")))
		go t.watch(run, n)
	case "server.tailscale.disable", "server.tailscale.logout":
		if t.node == nil {
			break
		}
		if method == "server.tailscale.logout" {
			if err := t.node.api.Logout(ctx); err != nil {
				return nil, errors.New("Tailscale logout failed")
			}
		}
		t.disable("")
	case "server.tailscale.login":
		if t.node == nil {
			return nil, conflict("enable Tailscale before signing in")
		}
		// The daemon can accept a login request before its sign-in link
		// reaches the status stream. Coalesce retries during that interval.
		if str(t.current, "auth_url") == "" && time.Now().After(t.node.loginPendingUntil) {
			if err := t.node.api.StartLoginInteractive(ctx); err != nil {
				return nil, errors.New("Tailscale login failed")
			}
			t.node.loginPendingUntil = time.Now().Add(10 * time.Second)
		}
	case "server.tailscale.rename":
		name := str(args, "hostname")
		if !hostLabel.MatchString(name) {
			return nil, bad("invalid Tailscale hostname")
		}
		if t.node == nil {
			return nil, conflict("enable Tailscale before renaming")
		}
		if _, err := t.node.api.EditPrefs(ctx, &ipn.MaskedPrefs{Prefs: ipn.Prefs{Hostname: name}, HostnameSet: true}); err != nil {
			return nil, errors.New("could not rename Tailscale node")
		}
		t.prefs.Hostname = name
		if err := t.server.write(tailPrefsFile, t.prefs); err != nil {
			return nil, err
		}
	default:
		return nil, unknown(method)
	}
	return M{"tailscale": t.status()}, nil
}

func (t *tailNetwork) describe(st *ipnstate.Status, ready, allow bool) M {
	https := M{"state": "pending"}
	m := M{"state": "starting", "allow_tailnet_members": allow, "https": https}
	if t.prefs.ControlURL != "" {
		m["control_url"] = t.prefs.ControlURL
	}
	if st == nil {
		return m
	}
	switch st.BackendState {
	case "NeedsLogin":
		m["state"] = "needs_login"
		if st.AuthURL != "" {
			m["auth_url"] = st.AuthURL
		}
	case "NeedsMachineAuth":
		m["state"] = "needs_machine_approval"
	case "Running":
		m["state"] = "running"
	}
	if net := st.CurrentTailnet; net != nil {
		if net.Name != "" {
			m["tailnet_name"] = net.Name
		} else {
			m["tailnet_name"] = net.MagicDNSSuffix
		}
	}
	if self := st.Self; self != nil {
		if self.Tags != nil && self.Tags.Len() > 0 {
			m["tags"] = self.Tags.AsSlice()
		}
		if profile, ok := st.User[self.UserID]; ok {
			m["account"] = M{"login_name": profile.LoginName}
		}
		if host := strings.TrimSuffix(self.DNSName, "."); host != "" {
			m["dns_name"] = host
			if ready && st.BackendState == "Running" {
				https["state"] = "available"
				https["url"] = "https://" + host
			}
		}
	}
	return m
}

func (t *tailNetwork) publish(m M) {
	if reflect.DeepEqual(t.current, m) {
		return
	}
	t.current = m
	// A sign-in link can authorize the node. Never send it to remote peers.
	public := maps.Clone(m)
	delete(public, "auth_url")
	for _, c := range t.server.clients {
		if c.conn == nil || c.scope != "all" && c.scope != "session" {
			continue
		}
		payload := public
		if isLocal(c.peer) {
			payload = m
		}
		c.conn.event("tailscale_status_changed", M{"tailscale": payload})
	}
}

func (t *tailNetwork) watch(ctx context.Context, n *tailNode) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		check, cancel := context.WithTimeout(ctx, 5*time.Second)
		st, err := n.api.StatusWithoutPeers(check)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err == nil && st != nil {
			t.server.mu.Lock()
			if t.node != n {
				t.server.mu.Unlock()
				return
			}
			if st.AuthURL != "" || st.BackendState == "Running" {
				n.loginPendingUntil = time.Time{}
			}
			t.publish(t.describe(st, n.ready, flag(t.current, "allow_tailnet_members")))
			t.server.mu.Unlock()
			if !n.ready && st.BackendState == "Running" && st.CurrentTailnet != nil {
				ln, err := n.ts.ListenTLS("tcp", ":443")
				if err != nil {
					t.failed(n, "could not start Tailscale HTTPS, check MagicDNS and HTTPS on the tailnet")
					return
				}
				t.server.mu.Lock()
				if t.node != n {
					t.server.mu.Unlock()
					ln.Close()
					return
				}
				n.ready = true
				t.publish(t.describe(st, true, flag(t.current, "allow_tailnet_members")))
				t.server.mu.Unlock()
				go func(listener net.Listener) {
					if err := n.http.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
						t.failed(n, "Tailscale HTTPS listener stopped")
					}
				}(ln)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (t *tailNetwork) failed(n *tailNode, reason string) {
	t.server.mu.Lock()
	defer t.server.mu.Unlock()
	if t.node == n {
		t.disable(reason)
	}
}

func (t *tailNetwork) disable(reason string) {
	n := t.node
	t.node = nil
	if n != nil {
		n.cancel()
		n.http.Close()
		n.ts.Close()
	}
	status := inactive("tailscale").status()
	if reason != "" {
		status["error"] = reason
	}
	t.publish(status)
}

func (t *tailNetwork) close() {
	t.server.mu.Lock()
	defer t.server.mu.Unlock()
	t.disable("")
}

func (t *tailNetwork) serve(n *tailNode, w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	who, err := n.api.WhoIs(ctx, r.RemoteAddr)
	var st *ipnstate.Status
	if err == nil {
		st, err = n.api.StatusWithoutPeers(ctx)
	}
	cancel()
	t.server.mu.Lock()
	allow := flag(t.current, "allow_tailnet_members")
	active := t.node == n && !t.server.closing
	t.server.mu.Unlock()
	if err != nil || !active || st == nil || st.BackendState != "Running" {
		http.Error(w, "Tailscale identity unavailable", http.StatusForbidden)
		return
	}
	p := tailIdentity(st.Self, who, r.RemoteAddr, allow)
	if p == nil {
		http.Error(w, "Tailscale access denied", http.StatusForbidden)
		return
	}
	t.server.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), identity{}, p)))
}

func tailIdentity(self *ipnstate.PeerStatus, who *apitype.WhoIsResponse, remote string, allow bool) M {
	if self == nil || who == nil || who.Node == nil {
		return nil
	}
	node := who.Node
	if !allow {
		// Both sides must be ordinary devices owned by the same user.
		// Tagged devices can share a synthetic user ID.
		if self.UserID == 0 || self.Tags != nil && self.Tags.Len() > 0 || len(node.Tags) > 0 || node.User != self.UserID {
			return nil
		}
	}
	if node.User == 0 && len(node.Tags) == 0 {
		return nil
	}
	name := strings.TrimSuffix(node.Name, ".")
	if name == "" {
		name = string(node.StableID)
	}
	if name == "" {
		return nil
	}
	p := M{"kind": "tailscale", "transport": "tailscale", "user_id": strconv.FormatInt(int64(node.User), 10),
		"node": name, "display": name, "remote_addr": remote, "path": []string{"tailscale"}}
	if len(node.Tags) > 0 {
		p["tags"] = node.Tags
	} else if profile := who.UserProfile; profile != nil && profile.LoginName != "" {
		p["login_name"] = profile.LoginName
		p["display"] = profile.LoginName
	}
	return p
}
