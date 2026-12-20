//go:build tailcat

package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/tailscale/tailcat"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"
)

const pairFile = "pairing.json"

type pairRelay struct {
	ID                uint16
	State, Host, Name string
	Port              int
	STUNPort          int `json:"stun_port"`
}

// Links name relays by numeric ID. A client must resolve the same ID to the
// same relay. Keep the bootstrap relay stable across restarts.
func fetchRelay(ctx context.Context) (pairRelay, error) {
	endpoint := os.Getenv("ROOTPLEX_RELAY_LIST")
	if endpoint == "" {
		// Pairing IDs name specific DERP nodes, not interchangeable regions.
		// Keep this mapping in sync with rootshell's bundled RexRelayList.
		return pairRelay{ID: 1001, Name: "New York City", Host: "derp1f.tailscale.com", State: "active"}, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return pairRelay{}, errors.New("invalid relay directory URL")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return pairRelay{}, ctx.Err()
		}
		return pairRelay{}, errors.New("cannot reach relay directory")
	}
	defer resp.Body.Close()
	var list struct{ Relays []pairRelay }
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&list) != nil {
		return pairRelay{}, errors.New("cannot load relay directory")
	}
	for _, r := range list.Relays {
		if r.ID != 0 && r.Host != "" && (r.State == "" || r.State == "active") {
			return r, nil
		}
	}
	return pairRelay{}, errors.New("no active relay")
}

func (r pairRelay) region() *tailcfg.DERPRegion {
	id := tailcfg.DERPRegionID(r.ID)
	return &tailcfg.DERPRegion{RegionID: id, RegionCode: fmt.Sprintf("r%d", id), RegionName: r.Name,
		Nodes: []*tailcfg.DERPNode{{RegionID: id, Name: fmt.Sprintf("%da", id), HostName: r.Host, DERPPort: r.Port, STUNPort: r.STUNPort}}}
}

type pairStore struct {
	Key     key.NodePrivate
	PSK     tailcat.PresharedKey
	Relay   pairRelay
	Devices []M
}

// Version 1 encodes three fixed-width keys and big-endian relay numbers as
// length-prefixed fields. Only the public node and disco keys go in the link.
func (st pairStore) address() string {
	node := st.Key.Public().Raw32()
	disco := tailcat.DiscoPublicForNode(st.Key).Raw32()
	raw := []byte{1}
	for i, field := range [][]byte{node[:], disco[:], st.PSK[:], binary.BigEndian.AppendUint16(nil, st.Relay.ID)} {
		raw = append(raw, byte(i+1), byte(len(field)))
		raw = append(raw, field...)
	}
	return "rx" + base64.RawURLEncoding.EncodeToString(raw)
}

type pairRequest struct {
	fields M
	done   chan struct{}
	result string
}

type pairRun struct {
	node   *tailcat.Server
	http   *http.Server
	cancel context.CancelFunc
	ready  chan struct{}
	err    error
}

type pairing struct {
	s           *Server
	mu          sync.Mutex
	store       pairStore
	loadErr     error
	run         *pairRun
	conns       map[net.Conn]string
	until       time.Time
	expireTimer *time.Timer
	// Opening can release mu during network startup. A newer request or
	// close invalidates every older open, even before a token is issued.
	window  uint64
	closed  bool
	secret  string
	request *pairRequest
	refused map[string]bool
}

func newPairing(s *Server) network {
	p := &pairing{s: s, conns: map[net.Conn]string{}}
	if err := s.read(pairFile, &p.store); err != nil {
		// Key decoding errors can include key material.
		p.loadErr = conflict("cannot read paired devices")
		p.store = pairStore{}
	} else if len(p.store.Devices) > 0 {
		if p.store.Key.IsZero() || p.store.PSK.IsZero() || p.store.Relay.ID == 0 {
			p.loadErr = conflict("incomplete pairing state")
		} else {
			p.mu.Lock()
			p.start()
			p.mu.Unlock()
		}
	}
	return p
}

func (p *pairing) device(id string) int {
	return slices.IndexFunc(p.store.Devices, func(d M) bool { return str(d, "id") == id })
}

// start is called with mu held. A server with no paired devices does no
// networking until its local operator explicitly opens a pairing window.
func (p *pairing) start() *pairRun {
	if p.run != nil && p.run.err == nil {
		return p.run
	}
	if p.store.Key.IsZero() {
		p.store.Key = key.NewNode()
		p.store.PSK = tailcat.NewPresharedKey()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 29*time.Second)
	run := &pairRun{cancel: cancel, ready: make(chan struct{})}
	p.run = run
	st := p.store
	go func() {
		defer cancel()
		relay := st.Relay
		var err error
		if relay.ID == 0 {
			relay, err = fetchRelay(ctx)
		}
		tc := &tailcat.Server{Key: st.Key, PresharedKey: st.PSK, Region: relay.region(), Logf: logger.Discard,
			AllowClient: func(k key.NodePublic) bool {
				p.mu.Lock()
				defer p.mu.Unlock()
				return p.run == run && (time.Now().Before(p.until) || p.device(k.String()) >= 0)
			}}
		var ln net.Listener
		if err == nil {
			ln, err = tc.Listen(ctx, "tcp", ":80")
		}
		p.mu.Lock()
		if p.run != run {
			err = context.Canceled
		}
		run.err = err
		if err == nil {
			p.store.Relay = relay
			run.node = tc
			run.http = &http.Server{
				ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: time.Minute,
				ConnContext: func(ctx context.Context, c net.Conn) context.Context {
					k, ok := tc.PeerKey(c.RemoteAddr())
					if !ok {
						return ctx
					}
					return context.WithValue(ctx, pairPeer{}, pairPeer{run, c, k.String()})
				}, Handler: p,
			}
		}
		close(run.ready)
		p.mu.Unlock()
		if err != nil {
			tc.Close()
			return
		}
		err = run.http.Serve(ln)
		p.mu.Lock()
		if p.run == run {
			run.err = err
		}
		p.mu.Unlock()
		tc.Close()
	}()
	return run
}

func (p *pairing) status() M {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.view()
}

func (p *pairing) view() M {
	v := M{"state": "off"}
	if p.loadErr != nil {
		v["error"] = "cannot read paired devices"
	}
	if p.run != nil {
		v["state"] = "starting"
		if p.run.err != nil {
			v["error"] = p.run.err.Error()
		} else if p.run.node != nil {
			v["state"] = "on"
		}
	}
	if !p.until.IsZero() {
		v["open_until"] = p.until.UTC().Format(time.RFC3339Nano)
	}
	if p.request != nil {
		v["request"] = p.request.fields
	}
	var devices []M
	for _, d := range p.store.Devices {
		item := M{"id": d["id"], "name": d["name"], "paired_at": d["paired_at"]}
		for _, id := range p.conns {
			if id == str(d, "id") {
				item["connected"] = true
				break
			}
		}
		devices = append(devices, item)
	}
	if len(devices) > 0 {
		v["devices"] = devices
	}
	return v
}

func (p *pairing) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	p.endWindow("not_pairing")
	p.stop()
}

func (p *pairing) stop() {
	if run := p.run; run != nil {
		p.run = nil
		run.cancel()
		for c := range p.conns {
			c.Close()
		}
		if run.http != nil {
			go run.http.Close()
		}
	}
}

func (p *pairing) answer(result string) {
	if q := p.request; q != nil {
		q.result = result
		close(q.done)
		p.request = nil
	}
}

func (p *pairing) endWindow(result string) {
	p.window++
	if p.expireTimer != nil {
		p.expireTimer.Stop()
		p.expireTimer = nil
	}
	p.answer(result)
	p.secret = ""
	p.until = time.Time{}
	p.refused = nil
}

func (p *pairing) stopIfIdle() {
	if len(p.store.Devices) != 0 || !p.until.IsZero() || p.run == nil {
		return
	}
	// Give any held GET /pair time to return the final status.
	run := p.run
	time.AfterFunc(time.Second, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.run == run && len(p.store.Devices) == 0 && p.until.IsZero() {
			p.stop()
		}
	})
}

func pairName(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	if len(s) > 64 {
		s = s[:64]
		for !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	return s
}

func (p *pairing) save(devices []M) error {
	st := p.store
	st.Devices = devices
	if err := p.s.write(pairFile, st); err != nil {
		return conflict("cannot save paired devices")
	}
	p.store = st
	return nil
}

func (p *pairing) call(method string, args M) (M, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.loadErr != nil {
		return nil, p.loadErr
	}
	if p.closed {
		return nil, conflict("server shutting down")
	}
	out := M{}
	switch method {
	case "server.pairing.open":
		p.endWindow("not_pairing")
		window := p.window
		run := p.start()
		p.mu.Unlock()
		timedOut := false
		select {
		case <-run.ready:
		case <-time.After(30 * time.Second):
			timedOut = true
		}
		p.mu.Lock()
		if run != p.run || p.window != window {
			return nil, conflict("pairing has stopped")
		}
		if timedOut {
			p.stopIfIdle()
			return nil, failure("timeout", "starting pairing", 504)
		}
		if run.err != nil {
			if errors.Is(run.err, context.DeadlineExceeded) {
				return nil, failure("timeout", "starting pairing", 504)
			}
			return nil, conflict(run.err.Error())
		}
		p.secret = token()
		p.refused = make(map[string]bool)
		p.until = time.Now().Add(5 * time.Minute)
		p.expireTimer = time.AfterFunc(time.Until(p.until), func() {
			p.mu.Lock()
			defer p.mu.Unlock()
			if p.window == window {
				p.endWindow("timeout")
				p.stopIfIdle()
			}
		})
		name := str(args, "name")
		if name == "" {
			name, _ = os.Hostname()
		}
		values := url.Values{"a": {p.store.address()}, "n": {pairName(name)}, "t": {p.secret}}
		out["link"] = "rex://pair?" + strings.ReplaceAll(values.Encode(), "+", "%20")
	case "server.pairing.close":
		p.endWindow("not_pairing")
		p.stopIfIdle()
	case "server.pairing.confirm", "server.pairing.reject", "server.pairing.remove":
		id := str(args, "device_id")
		var node key.NodePublic
		if node.UnmarshalText([]byte(id)) != nil || node.IsZero() {
			return nil, bad("invalid device_id")
		}
		id = node.String()
		if method == "server.pairing.remove" {
			i := p.device(id)
			if i < 0 {
				return nil, missing("device")
			}
			if err := p.save(slices.Delete(slices.Clone(p.store.Devices), i, i+1)); err != nil {
				return nil, err
			}
			for c, peer := range p.conns {
				if peer == id {
					c.Close()
					delete(p.conns, c)
				}
			}
			if run := p.run; run != nil && run.node != nil {
				run.node.DisconnectClient(node)
			}
			p.stopIfIdle()
		} else {
			q := p.request
			if q == nil || str(q.fields, "device_id") != id || !time.Now().Before(p.until) {
				return nil, missing("pairing request")
			}
			if method == "server.pairing.confirm" {
				device := M{"id": id, "name": q.fields["name"], "paired_at": stamp()}
				if err := p.save(append(p.store.Devices, device)); err != nil {
					return nil, err
				}
				p.endWindow("allowed")
			} else {
				p.refused[id] = true
				p.answer("refused")
			}
		}
	default:
		return nil, unknown(method)
	}
	out["pairing"] = p.view()
	return out, nil
}

// pairPeer is populated solely by the authenticated Tailcat connection.
// Neither HTTP headers nor a device ID supplied by a caller can select it.
type pairPeer struct {
	run  *pairRun
	conn net.Conn
	id   string
}

func (p *pairing) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	peer, ok := r.Context().Value(pairPeer{}).(pairPeer)
	if !ok || peer.id == "" {
		http.Error(w, "unknown device", 403)
		return
	}
	if r.URL.Path == "/pair" {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Connection", "close")
		reply := p.exchange(w, r, peer)
		json.NewEncoder(w).Encode(reply)
		return
	}
	p.mu.Lock()
	i := p.device(peer.id)
	if i < 0 || p.run != peer.run || p.run == nil {
		p.mu.Unlock()
		w.Header().Set("Connection", "close")
		http.Error(w, "unpaired device", 403)
		return
	}
	name := str(p.store.Devices[i], "name")
	p.conns[peer.conn] = peer.id
	p.mu.Unlock()
	defer func() { p.mu.Lock(); delete(p.conns, peer.conn); p.mu.Unlock() }()
	principal := M{"kind": "paired_device", "transport": "pairing", "user_id": peer.id, "display": name, "path": []string{"pairing"}}
	p.s.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), identity{}, principal)))
}

func (p *pairing) exchange(w http.ResponseWriter, r *http.Request, peer pairPeer) M {
	var ask struct{ Token, Name string }
	if r.Method == "POST" && json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&ask) != nil {
		w.WriteHeader(400)
		return M{"error": "invalid pairing request"}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.run == nil || p.run != peer.run {
		return M{"state": "not_pairing"}
	}
	id := peer.id
	if p.device(id) >= 0 {
		return M{"state": "allowed"}
	}
	if !time.Now().Before(p.until) {
		return M{"state": "not_pairing"}
	}
	if p.refused[id] {
		return M{"state": "refused"}
	}
	q := p.request
	switch r.Method {
	case "POST":
		if p.secret == "" || subtle.ConstantTimeCompare([]byte(p.secret), []byte(ask.Token)) != 1 {
			return M{"state": "not_pairing"}
		}
		if q == nil {
			n, err := rand.Int(rand.Reader, big.NewInt(1000000))
			if err != nil {
				return M{"error": "could not generate a code"}
			}
			fields := M{"device_id": id, "name": pairName(ask.Name), "code": fmt.Sprintf("%06d", n), "requested_at": stamp()}
			q = &pairRequest{fields: fields, done: make(chan struct{})}
			p.request = q
		}
		if str(q.fields, "device_id") != id {
			return M{"state": "busy"}
		}
		return M{"state": "waiting", "code": q.fields["code"]}
	case "DELETE":
		if q != nil && str(q.fields, "device_id") == id {
			p.answer("none")
		}
		return M{"state": "none"}
	case "GET":
		if q == nil || str(q.fields, "device_id") != id {
			return M{"state": "none"}
		}
		p.mu.Unlock()
		state := "waiting"
		select {
		case <-q.done:
			state = q.result
		case <-time.After(20 * time.Second):
		case <-r.Context().Done():
		}
		p.mu.Lock()
		return M{"state": state}
	default:
		w.WriteHeader(405)
		return M{"error": "invalid method"}
	}
}
