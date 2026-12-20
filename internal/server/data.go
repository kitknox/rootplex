package server

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	ws "github.com/coder/websocket"

	"github.com/kitknox/rootplex/internal/layout"
	"github.com/kitknox/rootplex/internal/transfer"
)

const (
	blockClosed    ws.StatusCode = 4000
	streamLifetime               = time.Minute
)

// Only unclaimed drop references share an idle deadline. Tickets issued by
// data.connect retain their own absolute expiry, including for a drop.
func (t ticket) expired(now time.Time) bool {
	if t.drop != nil && !t.invalid {
		return now.Sub(t.drop.LastProgress()) > streamLifetime
	}
	return now.After(t.until)
}

type ticket struct {
	drop                               *transfer.DropBatch
	sid, bid, ref, proto, user, client string
	until                              time.Time
	invalid                            bool
	transferJob
}

type transferJob struct {
	nonce    uint64
	run      transfer.Stream
	ctx      context.Context
	cancel   context.CancelFunc
	download bool
}

func (s *Server) issue(c *client, sid, bid, ref, proto string, job transferJob) M {
	key := token()
	s.tickets[key] = ticket{sid: sid, bid: bid, ref: ref, proto: proto, user: principal(c.peer), client: c.id, until: time.Now().Add(streamLifetime), transferJob: job}
	return M{"ticket": key, "expires_in_ms": streamLifetime.Milliseconds()}
}

func validateDataRef(ref, proto string) error {
	if len(ref) == 0 || len(ref) > 256 {
		return bad("Data source names must be 1 to 256 bytes long")
	}
	if len(proto) > 128 {
		return bad("The stream subprotocol exceeds 128 bytes")
	}
	for _, r := range proto {
		if r < 33 || r > 126 || strings.ContainsRune("()<>@,;:\\\"/[]?={} ", r) {
			return bad("Choose a valid WebSocket protocol token")
		}
	}
	return nil
}

// A stream retains only unsent output. The first chunk is the snapshot and
// does not count against the allowance for live output arriving alongside it.
type stream struct {
	key, sid, bid, user, client string
	nonce                       uint64
	until                       time.Time
	unsubscribe                 func()
	active                      *ws.Conn
	transferJob

	delivery                    sync.Mutex // serializes successful writes and reconnect handoffs
	mu                          sync.Mutex
	chunks                      [][]byte
	sent, produced, snapshotEnd uint64
	wake                        chan struct{}
	closed                      ws.StatusCode
}

func (st *stream) push(b []byte) {
	if len(b) == 0 {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.closed != 0 {
		return
	}
	if st.produced == 0 {
		st.snapshotEnd = uint64(len(b))
	}
	st.produced += uint64(len(b))
	if st.produced-max(st.snapshotEnd, st.sent) > 8<<20 || len(st.chunks) >= 65536 {
		st.closed = ws.StatusTryAgainLater
		st.chunks = nil
	} else {
		st.chunks = append(st.chunks, b)
	}
	select {
	case st.wake <- struct{}{}:
	default:
	}
}

func (st *stream) sendNext(sock *ws.Conn, write func([]byte) error) (bool, ws.StatusCode, error) {
	st.delivery.Lock()
	defer st.delivery.Unlock()
	st.mu.Lock()
	if st.active != sock {
		st.mu.Unlock()
		return false, 0, context.Canceled
	}
	if len(st.chunks) == 0 {
		code := st.closed
		st.mu.Unlock()
		return false, code, nil
	}
	const frameSize = 64 << 10
	b := st.chunks[0]
	b = b[:min(len(b), frameSize)]
	// Pack the initial terminal reports after the last snapshot record
	// when they fit. Preserve the original queue until the write succeeds
	// so a reconnect can still pick up every unsent byte.
	count := 1
	if st.sent < st.snapshotEnd && len(b) < frameSize {
		total := len(b)
		for count < len(st.chunks) && len(st.chunks[count]) <= frameSize-total {
			total += len(st.chunks[count])
			count++
		}
		if count > 1 {
			b = make([]byte, 0, total)
			for _, chunk := range st.chunks[:count] {
				b = append(b, chunk...)
			}
		}
	}
	st.mu.Unlock()
	if err := write(b); err != nil {
		return false, 0, err
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.sent += uint64(len(b))
	if st.closed == 0 {
		if count > 1 || len(st.chunks[0]) == len(b) {
			clear(st.chunks[:count])
			st.chunks = st.chunks[count:]
		} else {
			st.chunks[0] = st.chunks[0][len(b):]
		}
	}
	return true, st.closed, nil
}

// Retire all access granted through the old placement even when the block
// keeps running in another session or is waiting for an undo.
func (s *Server) invalidateBlock(b *layout.Block) {
	for _, st := range s.streams {
		if st.bid == b.ID {
			s.endStream(st)
		}
	}
	for k, t := range s.tickets {
		if t.bid == b.ID {
			if t.cancel != nil {
				t.cancel()
			}
			t.transferJob = transferJob{}
			t.invalid = true
			s.tickets[k] = t
		}
	}
}

func (s *Server) releaseData(clientID, sid string) {
	for _, st := range s.streams {
		if st.client == clientID && (sid == "" || st.sid == sid) {
			s.closeStream(st, ws.StatusGoingAway)
		}
	}
	for k, t := range s.tickets {
		if t.client == clientID && (sid == "" || t.sid == sid) {
			if t.cancel != nil {
				t.cancel()
			}
			delete(s.tickets, k)
		}
	}
}

func (s *Server) endStream(st *stream) {
	if s.closing {
		s.closeStream(st, ws.StatusGoingAway)
	} else {
		s.closeStream(st, blockClosed)
	}
}

// Called with the model locked. All socket I/O happens on the connection's
// goroutine, including close handshakes with a slow peer.
func (s *Server) closeStream(st *stream, code ws.StatusCode) {
	if s.streams[st.key] != st {
		return
	}
	delete(s.streams, st.key)
	if st.unsubscribe != nil {
		st.unsubscribe()
	}
	st.mu.Lock()
	st.closed = code
	st.chunks = nil
	close(st.wake)
	st.mu.Unlock()
	if st.cancel != nil {
		st.cancel()
	}
}

func (s *Server) resumeData(sock *ws.Conn, user, k string, offset uint64) (*stream, byte) {
	st := s.streams[k]
	if st == nil || st.user != user || st.unsubscribe == nil || (!st.until.IsZero() && time.Now().After(st.until)) {
		return nil, 1
	}
	if sock.Subprotocol() != termProto {
		return nil, 7
	}
	if old := st.active; old != nil {
		// A peer can reconnect before the old read notices EOF. Stop its
		// writer and settle the last write without blocking unrelated calls.
		s.mu.Unlock()
		old.CloseNow()
		st.delivery.Lock()
		defer st.delivery.Unlock()
		s.mu.Lock()
		if s.closing || s.streams[k] != st {
			return nil, 1
		}
	}
	st.mu.Lock()
	sent, closed := st.sent, st.closed
	st.mu.Unlock()
	if offset != sent || closed != 0 {
		s.endStream(st)
		if offset > sent {
			return nil, 5
		}
		return nil, 3
	}
	delete(s.streams, k)
	st.key = token()
	st.mu.Lock()
	st.active = sock
	st.mu.Unlock()
	st.until = time.Time{}
	s.streams[st.key] = st
	return st, 0
}

func (s *Server) openData(sock *ws.Conn, p M, hello []byte) (*stream, byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing || len(hello) < 17 {
		return nil, 5
	}
	k := base64.RawURLEncoding.EncodeToString(hello[1:17])
	proto, user := sock.Subprotocol(), principal(p)
	if hello[0] == 2 && len(hello) >= 25 {
		return s.resumeData(sock, user, k, binary.LittleEndian.Uint64(hello[17:]))
	}
	if hello[0] != 1 {
		return nil, 5
	}
	t, ok := s.tickets[k]
	delete(s.tickets, k)
	if !ok || t.user != user || time.Now().After(t.until) {
		return nil, 1
	}
	if t.proto != "" && t.proto != proto {
		return nil, 7
	}
	b := s.blocks[t.bid]
	if t.invalid || b == nil || s.model.Block(t.sid, t.bid) == nil {
		return nil, 3
	}
	if t.nonce == 0 {
		var n [8]byte
		rand.Read(n[:])
		t.nonce = max(1, binary.LittleEndian.Uint64(n[:]))
	}
	st := &stream{active: sock, user: user, key: token(), sid: t.sid, bid: t.bid, client: t.client, nonce: t.nonce, wake: make(chan struct{}, 1)}
	if proto == byteProto && t.run != nil {
		st.transferJob = t.transferJob
		s.streams[st.key] = st
		return st, 0
	}
	if proto != termProto || b.term == nil || t.ref != "terminal" {
		return st, 0
	}
	for _, prior := range s.streams {
		if prior.unsubscribe != nil && prior.bid == t.bid && prior.client == t.client {
			if prior.active != nil {
				return nil, 2
			}
			s.endStream(prior)
		}
	}
	stop, err := b.term.Subscribe(st.nonce, "", st.push)
	if err != nil {
		return nil, 6
	}
	st.unsubscribe = stop
	s.streams[st.key] = st
	return st, 0
}

func rejectData(sock *ws.Conn, reject byte) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sock.Write(ctx, ws.MessageBinary, []byte{0x82, reject})
	code := ws.StatusPolicyViolation
	switch reject {
	case 4:
		code = ws.StatusTryAgainLater
	case 5:
		code = ws.StatusProtocolError
	case 6:
		code = ws.StatusInternalError
	}
	sock.Close(code, "Unable to open the requested stream")
}

func (s *Server) data(w http.ResponseWriter, r *http.Request, p M) {
	sock := s.accept(w, r, termProto, byteProto)
	if sock == nil {
		return
	}
	defer sock.CloseNow()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sock.SetReadLimit(maxMessage)
	timeout := time.AfterFunc(5*time.Second, func() { rejectData(sock, 5) })
	typ, hello, err := sock.Read(ctx)
	if !timeout.Stop() || err != nil {
		return
	}
	if typ != ws.MessageBinary {
		rejectData(sock, 5)
		return
	}
	st, reject := s.openData(sock, p, hello)
	if reject != 0 {
		rejectData(sock, reject)
		return
	}
	write := func(data []byte) error {
		deadline, done := context.WithTimeout(ctx, 30*time.Second)
		defer done()
		return sock.Write(deadline, ws.MessageBinary, data)
	}
	welcome := make([]byte, 32)
	welcome[0] = 0x81
	s.mu.Lock()
	raw, _ := base64.RawURLEncoding.DecodeString(st.key)
	s.mu.Unlock()
	copy(welcome[1:], raw)
	binary.LittleEndian.PutUint64(welcome[24:], st.nonce)
	if st.unsubscribe != nil {
		binary.LittleEndian.PutUint32(welcome[20:], uint32(streamLifetime.Milliseconds()))
	}
	clean := st.unsubscribe == nil
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if st.active == sock {
			st.mu.Lock()
			st.active = nil
			st.mu.Unlock()
			if clean {
				s.endStream(st)
			} else {
				st.until = time.Now().Add(streamLifetime)
			}
		}
	}()
	if write(welcome) != nil {
		return
	}
	go ping(ctx, sock, nil)
	if st.run != nil {
		st.transfer(ctx, sock, write)
		return
	}
	if st.unsubscribe == nil {
		sock.Close(1008, "This block does not offer the selected stream")
		return
	}
	done := make(chan error, 1)
	go func() {
		for {
			if _, _, err := sock.Read(ctx); err != nil {
				done <- err
				return
			}
		}
	}()
	for {
		sent, code, err := st.sendNext(sock, write)
		if err != nil {
			return
		}
		if code != 0 {
			clean = true
			sock.Close(code, "Terminal stream retired")
			return
		}
		if sent {
			continue
		}
		select {
		case <-st.wake:
			// A reader replaced by RESUME may have consumed its successor's
			// notification. Give the current reader another chance to drain.
			s.mu.Lock()
			replaced := st.active != sock
			if replaced && s.streams[st.key] == st {
				select {
				case st.wake <- struct{}{}:
				default:
				}
			}
			s.mu.Unlock()
			if replaced {
				return
			}
		case err := <-done:
			clean = ws.CloseStatus(err) == ws.StatusNormalClosure
			return
		}
	}
}

// The reader services WebSocket control frames even for downloads and after
// the sender has finished its half of a batch upload.
func (st *stream) transfer(ctx context.Context, sock *ws.Conn, write func([]byte) error) {
	input := make(chan []byte, 1)
	go func() {
		defer st.cancel()
		reading := !st.download
		for {
			typ, b, err := sock.Read(ctx)
			if err != nil {
				return
			}
			if !reading {
				continue
			}
			if typ != ws.MessageBinary {
				return
			}
			select {
			case input <- b:
				reading = len(b) > 0
			case <-st.ctx.Done():
				return
			}
		}
	}()
	ended := false
	err := st.run(func() ([]byte, error) {
		select {
		case <-st.ctx.Done():
			return nil, st.ctx.Err()
		case b := <-input:
			return b, nil
		}
	}, func(b []byte) error {
		if err := st.ctx.Err(); err != nil {
			return err
		}
		if len(b) == 0 {
			ended = true
		}
		return write(b)
	})
	st.mu.Lock()
	code := st.closed
	st.mu.Unlock()
	switch {
	case code != 0:
		if !ended {
			write(nil)
		}
		sock.Close(code, "Transfer ended with its block or client")
	case err == nil:
		sock.Close(1000, "ok")
	default:
		msg := err.Error()
		if errors.Is(err, context.Canceled) {
			msg = "Transfer interrupted"
		}
		if len(msg) > 120 {
			msg = msg[:120]
			for !utf8.ValidString(msg) && len(msg) > 0 {
				msg = msg[:len(msg)-1]
			}
		}
		sock.Close(4006, msg)
	}
}

// A drop reference is scoped to one attached client and block. Reuse
// ticket expiry and invalidation until data.connect exchanges the ref.
// Its prefix cannot be the base64url key of a redeemable data ticket.
func (s *Server) terminalDrop(c *client, sid, bid string, files *transfer.Block, items []any) (M, error) {
	if len(items) == 0 {
		return M{}, nil
	}
	if len(items) > 256 {
		return nil, bad("too many drop items")
	}
	if c.attached[sid] == "" {
		return nil, conflict("attach before dropping files")
	}
	send := []M{}
	for _, v := range items {
		item := obj(v)
		kind := str(item, "kind")
		if (kind != "file" && kind != "directory") || item["ref"] != nil || item["data"] != nil || !transfer.ValidDropName(str(item, "name")) {
			return nil, failure("refused", "Expected a named file or directory", 400)
		}
	}
	batch, err := transfer.NewDropBatch(uuid(), items)
	if err != nil {
		return nil, failure("refused", err.Error(), 400)
	}
	for i, v := range items {
		ref := "drop:" + token()
		send = append(send, M{"item": i, "ref": ref})
		t := ticket{drop: batch, sid: sid, bid: bid, client: c.id, until: time.Now().Add(streamLifetime)}
		t.ctx, t.cancel = context.WithCancel(context.Background())
		t.run = files.Drop(t.ctx, c.id, batch, i, obj(v))
		s.tickets[ref] = t
	}
	return M{"send": send}, nil
}
