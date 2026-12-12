// Package cli implements the command-line control and data clients.
package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"rootplex/internal/wire"
)

type M = map[string]any

const terminal = wire.Terminal
const version = wire.Version
const revision = wire.Revision

func str(m M, k string) string { v, _ := m[k].(string); return v }

func obj(a any) M { m, _ := a.(M); return m }

func arr(a any) []any { v, _ := a.([]any); return v }

func put(m M, k, v string) {
	if v != "" {
		m[k] = v
	}
}

func output(v any) error { return json.NewEncoder(os.Stdout).Encode(v) }

// One synchronous request at a time. Data connections do not need the
// control mutex and can stream concurrently.
type client struct {
	endpoint string
	clientID string
	timeout  time.Duration
	conn     *websocket.Conn
	mu       sync.Mutex
	serial   int
	events   []M
	options
}

func endpointURL(endpoint string) (*url.URL, error) {
	if filepath.IsAbs(endpoint) {
		return &url.URL{Scheme: "unix", Path: endpoint}, nil
	}
	if !strings.Contains(endpoint, "://") {
		endpoint = "http://" + endpoint
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, err
	}
	switch u.Scheme {
	case "unix":
		if u.Host != "" || !filepath.IsAbs(u.Path) {
			return nil, errors.New("expected an absolute Unix socket path")
		}
	case "http", "https", "ws", "wss":
		if u.Host == "" {
			return nil, errors.New("missing host")
		}
	default:
		return nil, fmt.Errorf("unknown endpoint scheme %q", u.Scheme)
	}
	return u, nil
}

var accountName = regexp.MustCompile("^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,63}$")

func (c *client) dial(ctx context.Context, path, protocol string) (*websocket.Conn, error) {
	u, err := endpointURL(c.endpoint)
	if err != nil {
		return nil, err
	}
	opts := &websocket.DialOptions{Subprotocols: []string{protocol}}
	account := c.flags["account"]
	if u.User != nil {
		if _, ok := u.User.Password(); ok {
			return nil, errors.New("server URLs cannot contain passwords")
		}
		if account != "" && account != u.User.Username() {
			return nil, errors.New("conflicting account selectors")
		}
		account = u.User.Username()
		if account == "" {
			return nil, errors.New("missing account name")
		}
		u.User = nil
	}
	if account != "" {
		if !accountName.MatchString(account) {
			return nil, errors.New("invalid account name")
		}
		opts.Subprotocols = append(opts.Subprotocols, wire.AccountPrefix+account)
	}
	if u.Scheme == "unix" {
		socket := u.Path
		opts.HTTPClient = &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}}}
		u = &url.URL{Scheme: "http", Host: "localhost"}
	}
	u.Path = strings.TrimSuffix(u.Path, "/") + path
	ws, _, err := websocket.Dial(ctx, u.String(), opts)
	if err != nil {
		return nil, err
	}
	if ws.Subprotocol() != protocol {
		ws.CloseNow()
		return nil, errors.New("unexpected server protocol")
	}
	ws.SetReadLimit(1 << 20)
	return ws, nil
}

func (c *client) connectSelected(label string) error {
	if label == "" {
		return c.connect()
	}
	account := c.flags["account"]
	delete(c.flags, "account")
	err := c.connect()
	if account != "" {
		c.flags["account"] = account
	}
	if err != nil {
		return err
	}
	return c.useHost(label)
}

func (c *client) connect() error {
	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	defer cancel()
	const protocol = wire.Control
	conn, e := c.dial(ctx, "/api/control", protocol)
	if e != nil {
		return e
	}
	c.conn = conn
	platform := runtime.GOOS
	if platform == "darwin" {
		platform = "macos"
	}
	info := M{"kind": "cli", "platform": platform, "name": "rootplex", "version": version}
	if c.command == "attach" {
		info["kind"] = "app"
		info["label"] = "rootplex attach"
	}
	if e = c.send(ctx, M{"type": "hello", "api_revision": revision, "api_min_revision": revision, "client": info}); e != nil {
		return e
	}
	welcome, e := c.read(ctx)
	if e != nil {
		return e
	}
	if welcome["type"] != "welcome" || welcome["protocol"] != protocol {
		return errors.New("invalid welcome")
	}
	c.clientID = str(obj(welcome["client"]), "id")
	return nil
}

func (c *client) send(ctx context.Context, p M) error {
	b, e := json.Marshal(p)
	if e != nil {
		return e
	}
	return c.conn.Write(ctx, websocket.MessageText, b)
}

func (c *client) read(ctx context.Context) (M, error) {
	_, b, e := c.conn.Read(ctx)
	if e != nil {
		return nil, e
	}
	var m M
	e = json.Unmarshal(b, &m)
	return m, e
}

func (c *client) call(method string, payload M) (M, error) {
	return c.callReading(method, payload, c.read)
}

func (c *client) callReading(method string, payload M, read func(context.Context) (M, error)) (M, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	defer cancel()
	c.serial++
	id := strconv.Itoa(c.serial)
	if payload == nil {
		payload = M{}
	}
	if e := c.send(ctx, M{"type": "request", "id": id, "method": method, "payload": payload}); e != nil {
		return nil, e
	}
	for {
		r, e := read(ctx)
		if e != nil {
			return nil, e
		}
		if r["type"] == "event" {
			if c.command == "forward" || c.command == "fwd" || c.command == "wait" || c.command == "events" || c.on("wait") || c.command == "do" && c.listens() {
				c.events = append(c.events, obj(r["payload"]))
			}
			continue
		}
		if r["type"] != "response" || r["id"] != id {
			continue
		}
		if err := obj(r["error"]); err != nil {
			return nil, fmt.Errorf("%s: %s (%s)", method, str(err, "message"), str(err, "code"))
		}
		p := obj(r["payload"])
		if p == nil {
			p = M{}
		}
		return p, nil
	}
}

func (c *client) data(ticket, protocol string) (*websocket.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	defer cancel()
	token, e := base64.RawURLEncoding.DecodeString(ticket)
	if e != nil || len(token) != 16 {
		return nil, errors.New("bad data ticket")
	}
	ws, e := c.dial(ctx, "/api/data", protocol)
	if e != nil {
		return nil, e
	}
	if e = ws.Write(ctx, websocket.MessageBinary, append([]byte{1}, token...)); e == nil {
		var b []byte
		_, b, e = ws.Read(ctx)
		if e == nil && len(b) == 32 && b[0] == 0x81 {
			return ws, nil
		}
		if e == nil {
			e = errors.New("server rejected data connection")
		}
	}
	ws.CloseNow()
	return nil, e
}

func envContext() M {
	ctx := M{}
	for _, name := range []string{"SESSION", "BLOCK", "CLIENT"} {
		for _, key := range []string{"ROOTPLEX_" + name + "_ID", "REX_" + name + "_ID", "REX_" + name} {
			if value := os.Getenv(key); value != "" {
				ctx[strings.ToLower(name)+"_id"] = value
				break
			}
		}
	}
	return ctx
}

func (c *client) resolve(query string, kinds ...string) (M, error) {
	scope := M{}
	if len(kinds) == 1 && kinds[0] == "block" {
		put(scope, "window", c.flags["window"])
	}
	if kinds[0] != "session" {
		put(scope, "session", c.flags["session"])
	}
	a := M{"queries": []string{query}, "kinds": kinds, "context": envContext()}
	if len(scope) > 0 {
		a["scope"] = scope
	}
	r, e := c.call("target.resolve", a)
	if e != nil {
		return nil, e
	}
	results := arr(r["results"])
	if len(results) != 1 {
		return nil, errors.New("missing target result")
	}
	result := obj(results[0])
	if result["status"] != "resolved" {
		return nil, fmt.Errorf("%s %q: %s %s", strings.Join(kinds, " or "), query, str(result, "status"), str(result, "reason"))
	}
	return obj(result["target"]), nil
}

func (c *client) attach(sid string) (M, error) {
	r, e := c.call("session.attach", M{"session_id": sid})
	return obj(r["view"]), e
}

func (c *client) session() (string, error) {
	t, e := c.resolve(c.flags["session"], "session")
	if e != nil {
		return "", e
	}
	sid := str(t, "session_id")
	_, e = c.attach(sid)
	return sid, e
}

func (c *client) target(kind, query string) (M, error) {
	t, e := c.resolve(query, kind)
	if e != nil {
		return nil, e
	}
	sid := str(t, "session_id")
	if _, e = c.attach(sid); e != nil {
		return nil, e
	}
	p := M{"session_id": sid}
	if kind != "session" {
		p[kind+"_id"] = t[kind+"_id"]
	}
	return p, nil
}
