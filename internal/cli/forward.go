package cli

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/coder/websocket"

	"github.com/kitknox/rootplex/internal/transfer"
	"github.com/kitknox/rootplex/internal/wire"
)

const tunnelCreator = wire.Tunnel

type forwardSpec struct {
	listen, dial M
	reverse      bool
	target       *url.URL
}

type forwardBlock struct {
	id      string
	local   *transfer.Block
	reverse bool
}

type forwardConn struct {
	block *forwardBlock
	ref   string
}

// Split [bind:]port:host:port with optional bracketed IPv6 literals or a Unix
// socket on either side. Colons are not valid inside socket path arguments.
func parseForward(raw string, reverse bool) (forwardSpec, error) {
	var parts []string
	start := 0
	inBracket := false
	for i, r := range raw {
		switch r {
		case '[':
			inBracket = true
		case ']':
			inBracket = false
		case ':':
			if !inBracket {
				parts = append(parts, raw[start:i])
				start = i + 1
			}
		}
	}
	parts = append(parts, raw[start:])
	spec := forwardSpec{listen: M{}, dial: M{}, reverse: reverse}
	invalid := fmt.Errorf("invalid forward %q", raw)
	if inBracket || len(parts) < 2 {
		return spec, invalid
	}
	last := len(parts) - 1
	if strings.Contains(parts[last], "/") {
		spec.dial["path"] = parts[last]
		parts = parts[:last]
	} else {
		port, err := strconv.Atoi(parts[last])
		if err != nil || port < 1 || port > 65535 || last < 2 || parts[last-1] == "" {
			return spec, invalid
		}
		spec.dial["host"], spec.dial["port"] = strings.Trim(parts[last-1], "[]"), port
		parts = parts[:last-1]
	}
	if len(parts) == 1 && strings.Contains(parts[0], "/") {
		spec.listen["path"] = parts[0]
	} else {
		if len(parts) == 0 || len(parts) > 2 {
			return spec, invalid
		}
		port, err := strconv.Atoi(parts[len(parts)-1])
		if err != nil || port < 0 || port > 65535 {
			return spec, invalid
		}
		spec.listen["port"] = port
		if len(parts) == 2 {
			ip := strings.Trim(parts[0], "[]")
			if ip == "*" {
				ip = "0.0.0.0"
			}
			if net.ParseIP(ip) == nil {
				return spec, invalid
			}
			spec.listen["address"] = ip
		}
	}
	return spec, nil
}

func (c *client) singleForward(raw string, reverse bool) (forwardSpec, error) {
	bind := cmp.Or(c.flags["bind"], "127.0.0.1")
	if bind == "*" {
		bind = "0.0.0.0"
	}
	port, err := strconv.Atoi(cmp.Or(c.flags["port"], "0"))
	if err != nil || port < 0 || port > 65535 {
		return forwardSpec{}, errors.New("invalid --port")
	}
	spec := forwardSpec{listen: M{"address": bind, "port": port}, dial: M{}, reverse: reverse}
	explicit := strings.Contains(raw, "://")
	if !explicit {
		if _, err := strconv.Atoi(raw); err == nil {
			raw = "localhost:" + raw
		} else if _, port, err := net.SplitHostPort(raw); !reverse && (err != nil || !numericPort(port)) {
			ref, err := c.target("block", raw)
			if err != nil {
				return spec, err
			}
			c.flags["session"] = str(ref, "session_id")
			ref["args"] = M{}
			data, err := c.call(terminal+".ports", ref)
			if err != nil {
				return spec, err
			}
			ports := arr(data["ports"])
			if len(ports) != 1 {
				return spec, fmt.Errorf("expected one TCP port on %q, found %v", raw, ports)
			}
			item := obj(ports[0])
			host := str(item, "address")
			if ip := net.ParseIP(host); ip == nil || ip.IsUnspecified() {
				host = "localhost"
			}
			raw = net.JoinHostPort(host, fmt.Sprint(item["port"]))
		}
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return spec, errors.New("invalid forward target")
	}
	if u.Port() != "" {
		port, err = strconv.Atoi(u.Port())
	} else {
		port, err = net.LookupPort("tcp", u.Scheme)
	}
	if err != nil || port < 1 || port > 65535 {
		return spec, fmt.Errorf("unknown port for %s", u.Scheme)
	}
	spec.dial["host"], spec.dial["port"] = u.Hostname(), port
	if !reverse || explicit {
		spec.target = u
	}
	return spec, nil
}

func numericPort(s string) bool {
	_, err := strconv.ParseUint(s, 10, 64)
	return err == nil
}

func (c *client) forwardSpecs() ([]forwardSpec, error) {
	var specs []forwardSpec
	switch c.arg(0) {
	case "new":
		for _, k := range []string{"local", "remote"} {
			for _, raw := range c.repeated[k] {
				spec, err := parseForward(raw, k == "remote")
				if err != nil {
					return nil, err
				}
				specs = append(specs, spec)
			}
		}
		if len(specs) == 0 || len(c.args) != 1 {
			return nil, errors.New("usage: rootplex forward new -L [bind:]port:host:port or -R [bind:]port:host:port")
		}
	case "open", "share":
		if len(c.args) != 2 {
			return nil, errors.New("expected a URL, host:port or port")
		}
		spec, err := c.singleForward(c.arg(1), c.arg(0) == "share")
		if err != nil {
			return nil, err
		}
		specs = append(specs, spec)
	case "ssh-agent":
		path := cmp.Or(c.flags["agent"], os.Getenv("SSH_AUTH_SOCK"))
		if path == "" {
			return nil, errors.New("set SSH_AUTH_SOCK or pass --agent PATH")
		}
		specs = append(specs, forwardSpec{listen: M{"ssh_agent": true}, dial: M{"path": path}, reverse: true})
	default:
		return nil, errors.New("usage: rootplex forward new|open|share|ssh-agent|ls|close")
	}
	return specs, nil
}

func (c *client) forward() error {
	if c.arg(0) == "ls" || c.arg(0) == "list" || c.arg(0) == "close" {
		return c.listForwards()
	}
	specs, err := c.forwardSpecs()
	if err != nil {
		return err
	}
	sid, err := c.session()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	active := map[string]*forwardBlock{}
	pending := make(chan forwardConn, 128)
	defer func() {
		for _, f := range active {
			f.local.Close()
			c.call("block.close", M{"session_id": sid, "block_id": f.id})
		}
	}()
	for _, spec := range specs {
		f, err := c.startForward(ctx, sid, spec, pending)
		if err != nil {
			return err
		}
		active[f.id] = f
	}
	return c.runForwards(ctx, sid, active, pending)
}

func (c *client) startForward(ctx context.Context, sid string, spec forwardSpec, queue chan<- forwardConn) (*forwardBlock, error) {
	kind, remote, local, other := "listen", "dial", spec.listen, spec.dial
	if spec.reverse {
		kind, remote, local, other = "dial", "listen", spec.dial, spec.listen
	}
	if path := str(local, "path"); path != "" {
		if strings.HasPrefix(path, "~/") {
			home, err := os.UserHomeDir()
			if err != nil {
				return nil, err
			}
			path = filepath.Join(home, path[2:])
		}
		full, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		local["path"] = full
	}
	f := &forwardBlock{reverse: spec.reverse}
	t, err := transfer.New(kind, local, func(name string, args M) {
		if name == "connection_requested" {
			select {
			case queue <- forwardConn{f, str(args, "ref")}:
			case <-ctx.Done():
			}
		}
	})
	if err != nil {
		return nil, err
	}
	f.local = t
	info, _, _ := t.Call("local", "info", nil)
	if spec.reverse {
		other["client_target"] = info["target"]
	} else {
		other["client_address"] = info["address"]
	}
	f.id, err = c.forwardID(sid, remote, other)
	if err != nil {
		t.Close()
		return nil, err
	}
	t.SetOwner("local")
	ref := M{"session_id": sid, "block_id": f.id}
	defer func() {
		if err != nil {
			t.Close()
			c.call("block.close", ref)
		}
	}()
	remoteInfo, err := c.call(tunnelCreator+".info", M{"session_id": sid, "block_id": f.id, "args": M{}})
	if err != nil {
		return nil, err
	}
	addr, target := str(info, "address"), str(remoteInfo, "target")
	if spec.reverse {
		addr, target = str(remoteInfo, "address"), str(info, "target")
	}
	if c.on("verbose") {
		fmt.Fprintf(os.Stderr, "%s -> %s\n", wire.DisplayLine(addr), wire.DisplayLine(target))
	}
	if spec.target != nil {
		spec.target.Host = addr
		fmt.Println(spec.target.String())
		if !spec.reverse && !c.on("url-only") {
			err = openForward(spec.target)
			if err != nil {
				return nil, err
			}
		}
	} else if c.arg(0) == "share" {
		fmt.Println(wire.DisplayLine(addr))
	}
	return f, nil
}

// A stopped client can leave a listener behind. Match the original request,
// including its bind address and local target, before trying to claim it.
func (c *client) forwardID(sid, kind string, opts M) (string, error) {
	flavor := tunnelCreator + "." + kind
	label := "rootplex forward"
	host, err := os.Hostname()
	if err == nil && host != "" && opts["port"] != 0 && opts["ssh_agent"] != true {
		key, err := json.Marshal([]any{host, os.Getuid(), flavor, opts})
		if err != nil {
			return "", err
		}
		sum := sha256.Sum256(key)
		label = fmt.Sprintf("%s %x", label, sum[:12])
		list, err := c.call("session.list_blocks", M{"session_id": sid})
		if err != nil {
			return "", err
		}
		for _, item := range arr(list["blocks"]) {
			b := obj(item)
			if b["label"] != label || b["flavor"] != flavor || str(b, "owner") != "" || b["placement"] != "detached" {
				continue
			}
			id := str(b, "block_id")
			info, err := c.call(tunnelCreator+".info", M{"session_id": sid, "block_id": id, "args": M{}})
			if err != nil || !sameForward(kind, opts, info) {
				continue
			}
			attached, err := c.call("session.attach", M{"session_id": sid})
			if err != nil {
				return "", err
			}
			claim, err := c.call("session.own_block", M{"session_id": sid, "block_ids": []string{id}, "mode": "request"})
			if err != nil {
				return "", err
			}
			if claimed := arr(claim["blocks"]); len(claimed) == 1 && obj(claimed[0])["owner"] == attached["client_id"] {
				return id, nil
			}
			return "", errors.New("another client is using this forward")
		}
	}
	created, err := c.call("session.new_block", M{"session_id": sid, "flavor": flavor, "options": opts, "label": label})
	return str(created, "block_id"), err
}

func sameForward(kind string, opts, info M) bool {
	if info["flavor"] != kind || info["ssh_agent"] == true {
		return false
	}
	if kind == "listen" && info["client_target"] != opts["client_target"] || kind == "dial" && info["client_address"] != opts["client_address"] {
		return false
	}
	if path := str(opts, "path"); path != "" {
		return path == str(info, "requested_path")
	}
	port := fmt.Sprint(opts["port"])
	if kind == "listen" {
		addr := cmp.Or(str(opts, "address"), "127.0.0.1")
		return info["address"] == net.JoinHostPort(addr, port)
	}
	return info["target"] == net.JoinHostPort(str(opts, "host"), port)
}

func openForward(u *url.URL) error {
	if u.Scheme == "http" || u.Scheme == "https" {
		for _, browser := range strings.Split(os.Getenv("BROWSER"), ":") {
			argv := strings.Fields(browser)
			if len(argv) == 0 {
				continue
			}
			if !strings.Contains(browser, "%s") {
				argv = append(argv, "%s")
			}
			for i := 1; i < len(argv); i++ {
				argv[i] = strings.ReplaceAll(argv[i], "%s", u.String())
			}
			if cmd := exec.Command(argv[0], argv[1:]...); cmd.Start() == nil {
				go cmd.Wait()
				return nil
			}
		}
	}
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	return exec.Command(opener, u.String()).Run()
}

// A listener can accept a new connection while another waits for its data
// ticket. Keep one control reader and correlate those replies by request ID.
func (c *client) runForwards(ctx context.Context, sid string, active map[string]*forwardBlock, queue <-chan forwardConn) error {
	for {
		attached, err := c.call("session.attach", M{"session_id": sid})
		if err != nil {
			return err
		}
		clientID := str(attached, "client_id")
		for id, f := range active {
			claim, err := c.call("session.own_block", M{"session_id": sid, "block_ids": []string{id}, "mode": "request"})
			blocks := arr(claim["blocks"])
			if err != nil || len(blocks) == 0 || str(obj(blocks[0]), "owner") != clientID {
				f.local.Close()
				delete(active, id)
				continue
			}
			f.local.SetOwner("local")
		}
		if len(active) == 0 {
			return nil
		}
		err = c.forwardLoop(ctx, sid, clientID, active, queue)
		if err == nil || err == ExitError(3) || ctx.Err() != nil {
			return err
		}
		c.conn.CloseNow()
		for _, f := range active {
			f.local.SetOwner("")
		}
		c.events = nil
		if c.on("verbose") {
			fmt.Fprintf(os.Stderr, "forward control connection lost: %s\n", wire.DisplayLine(err.Error()))
		}
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(time.Second):
			}
			if c.connect() == nil {
				break
			}
			if c.conn != nil {
				c.conn.CloseNow()
			}
		}
	}
}

func (c *client) forwardLoop(ctx context.Context, sid, clientID string, active map[string]*forwardBlock, queue <-chan forwardConn) error {
	readCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	responses := make(chan M, 16)
	failed := make(chan error, 1)
	reader := &client{conn: c.conn}
	go func() {
		for {
			r, err := reader.read(readCtx)
			if err != nil {
				failed <- err
				return
			}
			select {
			case responses <- r:
			case <-readCtx.Done():
				return
			}
		}
	}()
	pending := map[string]forwardConn{}
	send := func(id, method string, payload M) error {
		deadline, done := context.WithTimeout(readCtx, c.timeout)
		defer done()
		return c.send(deadline, M{"type": "request", "id": id, "method": method, "payload": payload})
	}
	request := func(conn forwardConn) error {
		f := conn.block
		if active[f.id] != f {
			return nil
		}
		ref := conn.ref
		if !f.reverse {
			ref = dataRef("conn")
		}
		c.serial++
		id := strconv.Itoa(c.serial)
		pending[id] = conn
		return send(id, "data.connect", M{"session_id": sid, "block_id": f.id, "data_ref_id": ref, "subprotocol": bytesProtocol})
	}
	for len(active) > 0 {
		var event M
		if len(c.events) > 0 {
			event = c.events[0]
			c.events = c.events[1:]
		} else {
			select {
			case <-ctx.Done():
				for id, f := range active {
					f.local.Close()
					if err := send("close-"+id, "block.close", M{"session_id": sid, "block_id": id}); err != nil {
						return err
					}
				}
				// A final matched reply ensures the server consumed the close requests.
				if err := send("finished", "server.status", M{}); err != nil {
					return err
				}
				deadline := time.After(c.timeout)
				for {
					select {
					case r := <-responses:
						if r["id"] == "finished" {
							clear(active)
							return nil
						}
					case err := <-failed:
						return err
					case <-deadline:
						return errors.New("timed out closing forwards")
					}
				}
			case conn := <-queue:
				if err := request(conn); err != nil {
					return err
				}
				continue
			case err := <-failed:
				return err
			case r := <-responses:
				if r["type"] == "response" {
					id := str(r, "id")
					conn, ok := pending[id]
					delete(pending, id)
					if !ok {
						continue
					}
					token := str(obj(r["payload"]), "ticket")
					if token != "" {
						go c.bridgeForward(readCtx, conn, token)
					}
					continue
				}
				event = obj(r["payload"])
			}
		}
		if event["type"] == "session_event" {
			event = obj(obj(event["payload"])["event"])
		}
		p := obj(event["payload"])
		if event["type"] == "session_destroyed" && p["session_id"] == sid {
			for _, f := range active {
				f.local.Close()
			}
			clear(active)
			return ExitError(3)
		}
		f := active[str(p, "block_id")]
		if f == nil {
			continue
		}
		if event["type"] == "block_closed" || (event["type"] == "block_owner_changed" && p["owner"] != clientID) {
			f.local.Close()
			delete(active, f.id)
		} else if event["type"] == "block_event" && p["name"] == "connection_requested" && f.reverse {
			payload := obj(p["payload"])
			if payload["client"] != clientID {
				continue
			}
			if err := request(forwardConn{f, str(payload, "ref")}); err != nil {
				return err
			}
		}
	}
	// Destruction can close the last block before session_destroyed arrives.
	// The following response comes after both events on the control stream.
	if err := send("check-session", "session.list", M{}); err != nil {
		return err
	}
	deadline := time.After(c.timeout)
	for {
		select {
		case r := <-responses:
			if r["id"] != "check-session" {
				continue
			}
			for _, entry := range arr(obj(r["payload"])["sessions"]) {
				if obj(entry)["session_id"] == sid {
					return nil
				}
			}
			return ExitError(3)
		case err := <-failed:
			return err
		case <-ctx.Done():
			return nil
		case <-deadline:
			return errors.New("timed out checking the forward's session")
		}
	}
}

func (c *client) bridgeForward(ctx context.Context, conn forwardConn, ticket string) {
	ws, err := c.data(ticket, bytesProtocol)
	if err != nil {
		if c.on("verbose") {
			fmt.Fprintln(os.Stderr, wire.DisplayLine(err.Error()))
		}
		return
	}
	defer ws.CloseNow()
	_, stream, err := conn.block.local.Call("local", "connect", M{"data_ref_id": conn.ref})
	if err != nil {
		return
	}
	err = stream(func() ([]byte, error) {
		kind, b, e := ws.Read(ctx)
		if e == nil && kind != websocket.MessageBinary {
			return nil, errors.New("expected binary tunnel data")
		}
		return b, e
	}, func(b []byte) error { return ws.Write(ctx, websocket.MessageBinary, b) })
	if err != nil && c.on("verbose") {
		fmt.Fprintln(os.Stderr, wire.DisplayLine(err.Error()))
	}
	if err == nil {
		ws.Close(websocket.StatusNormalClosure, "")
	}
}

func (c *client) listForwards() error {
	closing := c.arg(0) == "close"
	var sessions []string
	if !closing && c.on("all") {
		list, err := c.call("session.list", nil)
		if err != nil {
			return err
		}
		for _, v := range arr(list["sessions"]) {
			sessions = append(sessions, str(obj(v), "session_id"))
		}
	} else {
		sid, err := c.session()
		if err != nil {
			return err
		}
		sessions = []string{sid}
	}
	rows := []M{}
	for _, sid := range sessions {
		if _, err := c.attach(sid); err != nil {
			return err
		}
		list, err := c.call("session.list_blocks", M{"session_id": sid})
		if err != nil {
			return err
		}
		clients, err := c.call("client.list", nil)
		if err != nil {
			return err
		}
		state := map[string]string{}
		labels := map[string]string{}
		for _, v := range arr(clients["clients"]) {
			cl := obj(v)
			id := str(cl, "client_id")
			labels[id] = str(obj(cl["info"]), "label")
			if cl["connection_state"] == "lost" {
				state[id] = "away"
			} else {
				state[id] = "active"
			}
		}
		for _, v := range arr(list["blocks"]) {
			block := obj(v)
			if block["creator_name"] != tunnelCreator {
				continue
			}
			data, err := c.call(tunnelCreator+".info", M{"session_id": sid, "block_id": block["block_id"], "args": M{}})
			if err != nil {
				return err
			}
			owner := str(block, "owner")
			if owner == "" && state[str(data, "last_owner")] == "away" {
				owner = str(data, "last_owner")
			}
			row := M{"block_id": block["block_id"], "session_id": sid, "connections": data["connections"], "state": cmp.Or(state[owner], "orphaned")}
			put(row, "client", owner)
			put(row, "client_label", labels[owner])
			if data["flavor"] == "listen" {
				row["direction"], row["listen"], row["connect"] = "remote", data["address"], data["client_target"]
			} else {
				row["direction"], row["listen"], row["connect"] = "local", data["client_address"], data["target"]
			}
			rows = append(rows, row)
		}
	}
	if closing {
		wanted := map[string]bool{}
		if len(c.args) < 2 && !c.on("all") && !c.on("orphaned") {
			return errors.New("specify a forward ID, --all or --orphaned")
		}
		for _, query := range c.args[1:] {
			match := ""
			for _, row := range rows {
				id := str(row, "block_id")
				if id == query || len(query) >= 4 && strings.HasSuffix(id, query) {
					if match != "" {
						return fmt.Errorf("ambiguous forward %q", query)
					}
					match = id
				}
			}
			if match == "" {
				return fmt.Errorf("unknown forward %q", query)
			}
			wanted[match] = true
		}
		for _, row := range rows {
			if wanted[str(row, "block_id")] || c.on("all") || c.on("orphaned") && row["state"] == "orphaned" {
				if _, err := c.call("block.close", M{"session_id": row["session_id"], "block_id": row["block_id"]}); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if c.on("json") {
		return output(M{"forwards": rows})
	}
	if !c.on("quiet") {
		fmt.Println(c.heading("ID\tSTATE\tDIRECTION\tLISTEN\tCONNECT"))
	}
	for _, row := range rows {
		id := str(row, "block_id")
		if c.on("short") && !c.on("quiet") && len(id) > 6 {
			id = id[len(id)-6:]
		}
		if c.on("quiet") {
			fmt.Println(wire.DisplayLine(id))
			continue
		}
		dir, from, to := "client -> server", str(row, "listen"), str(row, "connect")
		if row["direction"] == "remote" {
			dir = "server -> client"
		}
		fmt.Printf("%s\t%s\t%s\t%s\t%s\n", cell(id), cell(row["state"]), dir, cell(from), cell(to))
	}
	return nil
}
