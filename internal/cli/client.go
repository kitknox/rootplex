// Package cli implements the command-line control and data clients.
package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/kitknox/rootplex/internal/login"
	"github.com/kitknox/rootplex/internal/wire"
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
	endpoint     string
	clientID     string
	revision     int
	messageLimit int
	timeout      time.Duration
	conn         *websocket.Conn
	localControl *websocket.Conn
	enrollment   *websocket.Conn
	mu           sync.Mutex
	serial       int
	events       []M
	options
}

func endpointURL(endpoint string) (*url.URL, error) {
	return wire.ParseEndpoint(endpoint)
}

func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("too many server redirects")
	}
	if via[len(via)-1].URL.Scheme == "https" && req.URL.Scheme != "https" {
		return errors.New("refusing an unencrypted server redirect")
	}
	return nil
}

var accountName = regexp.MustCompile("^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,63}$")

func (c *client) dial(ctx context.Context, path, protocol string) (*websocket.Conn, error) {
	u, err := endpointURL(c.endpoint)
	if err != nil {
		return nil, err
	}
	httpClient := &http.Client{CheckRedirect: checkRedirect}
	opts := &websocket.DialOptions{Subprotocols: []string{protocol}, HTTPClient: httpClient}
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
	var sameUser atomic.Bool
	if u.Scheme == "unix" {
		socket := u.Path
		if protocol == wire.Control && account == "" {
			// Check the socket actually used for the upgrade. A pathname
			// can be replaced between a filesystem check and the handshake.
			ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
				uid, err := login.PeerUID(info.Conn)
				sameUser.Store(err == nil && int(uid) == os.Geteuid())
			}})
		}
		httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		httpClient.Transport = &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}}
		u = &url.URL{Scheme: "http", Host: "localhost"}
	}
	u.Path = strings.TrimSuffix(u.Path, "/") + path
	ws, response, err := websocket.Dial(ctx, u.String(), opts)
	if err != nil {
		return nil, err
	}
	if ws.Subprotocol() != protocol {
		ws.CloseNow()
		return nil, errors.New("unexpected server protocol")
	}
	ws.SetReadLimit(1 << 20)
	if protocol == wire.Control && sameUser.Load() && response.Header.Get(wire.GatewayHeader) == "" {
		c.localControl = ws
	}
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
	c.localControl, c.enrollment = nil, nil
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
	if e = c.send(ctx, M{"type": "hello", "api_revision": revision, "api_min_revision": wire.MinimumClientRevision, "client": info}); e != nil {
		return e
	}
	welcome, e := c.read(ctx)
	if e != nil {
		return e
	}
	if welcome["type"] != "welcome" || welcome["protocol"] != protocol {
		return errors.New("invalid welcome")
	}
	rev, _ := welcome["api_revision"].(float64)
	if rev < wire.MinimumClientRevision || rev > revision || float64(int(rev)) != rev {
		return errors.New("unsupported negotiated API revision")
	}
	c.revision = int(rev)
	c.messageLimit = 1 << 20
	if limit, ok := obj(welcome["limits"])["max_message_bytes"].(float64); ok && limit > 0 && limit < float64(c.messageLimit) {
		c.messageLimit = int(limit)
	}
	c.clientID = str(obj(welcome["client"]), "id")
	return nil
}

func needsLocalControl(method string, payload M) bool {
	// The top-level auth_key is reserved for enrollment. Protect it even
	// on a misspelled method, without interpreting nested user data.
	_, hasKey := payload["auth_key"]
	return method == "server.tailscale.enable" || hasKey
}

func (c *client) checkDestination(method string, payload M) error {
	if !needsLocalControl(method, payload) {
		return nil
	}
	if c.conn == nil || c.localControl != c.conn || c.flags["account"] != "" {
		return errors.New("Tailscale enrollment requires a Unix socket served by your user without an account selector")
	}
	if c.enrollment == c.conn {
		return nil
	}
	// Older gateways do not mark the upgrade. Check the backend's view
	// of this connection too, before reading any key material.
	who, err := c.exchange("server.whoami", nil, c.read)
	if err != nil {
		return err
	}
	principal := obj(who["principal"])
	if principal["kind"] != "peer" || principal["transport"] != "unix" || principal["path"] != nil {
		return errors.New("Tailscale enrollment needs a direct Unix peer")
	}
	c.enrollment = c.conn
	return nil
}

func (c *client) send(ctx context.Context, p M) error {
	if needsLocalControl(str(p, "method"), obj(p["payload"])) && (c.enrollment == nil || c.enrollment != c.conn) {
		return errors.New("unverified enrollment destination")
	}
	// Translate legacy close requests after negotiation, including on reconnect.
	switch str(p, "method") {
	case "block.close", "session.close_window", "session.destroy":
		payload := obj(p["payload"])
		if _, legacy := payload["undoable"]; legacy {
			if _, timed := payload["undoable_for_secs"]; timed {
				return errors.New("choose one undo option")
			}
		}
		if undo, ok := payload["undoable"].(bool); ok && c.revision >= 33 {
			p = maps.Clone(p)
			payload = maps.Clone(payload)
			p["payload"] = payload
			delete(payload, "undoable")
			if undo {
				payload["undoable_for_secs"] = 60
			}
		}
	}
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
	if err := c.checkDestination(method, payload); err != nil {
		return nil, err
	}
	return c.exchange(method, payload, read)
}

func (c *client) exchange(method string, payload M, read func(context.Context) (M, error)) (M, error) {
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
			failure := fmt.Errorf("%s: %s (%s)", method, wire.DisplayLine(str(err, "message")), wire.DisplayLine(str(err, "code")))
			if err["status"] == float64(http.StatusNotFound) {
				return nil, lookupError{failure}
			}
			return nil, failure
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

func contextVariables(name string) []string {
	return []string{"ROOTPLEX_" + name + "_ID", "REX_" + name + "_ID", "REX_" + name}
}

func envContext() M {
	ctx := M{}
	for _, name := range []string{"SESSION", "BLOCK", "CLIENT"} {
		for _, key := range contextVariables(name) {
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
		return nil, lookupError{fmt.Errorf("%s %q: %s %s", strings.Join(kinds, " or "), query, wire.DisplayLine(str(result, "status")), wire.DisplayLine(str(result, "reason")))}
	}
	return obj(result["target"]), nil
}

func (c *client) attach(sid string) (M, error) {
	r, e := c.call("session.attach", M{"session_id": sid})
	return obj(r["view"]), e
}

func (c *client) singleApp(sid string) (string, error) {
	query := M{"kinds": []string{"app"}}
	put(query, "session_id", sid)
	result, err := c.call("client.list", query)
	if err != nil {
		return "", err
	}
	clients := arr(result["clients"])
	if len(clients) != 1 {
		return "", lookupError{errors.New("select a connected client with -C")}
	}
	return str(obj(clients[0]), "client_id"), nil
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
