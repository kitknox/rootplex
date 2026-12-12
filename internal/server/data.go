package server

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"net/http"
	"sync"
	"time"
	"unicode/utf8"

	ws "github.com/coder/websocket"

	"rootplex/internal/transfer"
)

type ticket struct {
	bid, ref, proto, user, client string
	until                         time.Time
	run                           transfer.Stream
}

func (s *Server) issue(c *client, bid, ref, proto string, run transfer.Stream) M {
	key := token()
	s.tickets[key] = ticket{bid: bid, ref: ref, proto: proto, user: principal(c.peer), client: c.id, until: time.Now().Add(time.Minute), run: run}
	return M{"ticket": key, "expires_in_ms": 60000}
}

// The subscription stays alive across disconnects. Keep a bounded replay
// window indexed by byte offset, including the initial snapshot and APCs.
type stream struct {
	key, bid, user, client  string
	nonce                   uint64
	until                   time.Time
	unsubscribe             func()
	active                  *ws.Conn
	mu                      sync.Mutex
	chunks                  [][]byte
	start, end, snapshotEnd uint64
	wake                    chan struct{}
	closed                  bool
}

func (st *stream) push(b []byte) {
	if len(b) == 0 {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.end == 0 {
		st.snapshotEnd = uint64(len(b))
	}
	st.chunks = append(st.chunks, b)
	st.end += uint64(len(b))
	for len(st.chunks) > 1 && (st.end-max(st.start, st.snapshotEnd) > 8<<20 || len(st.chunks) > 65536) {
		st.start += uint64(len(st.chunks[0]))
		st.chunks[0] = nil
		st.chunks = st.chunks[1:]
	}
	select {
	case st.wake <- struct{}{}:
	default:
	}
}

func (st *stream) next(offset uint64) ([]byte, ws.StatusCode) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.closed {
		return nil, 4000
	}
	if offset < st.start || offset > st.end {
		return nil, 1013
	}
	// The normal case is a reader at the end of the replay window.
	if offset == st.end {
		return nil, 0
	}
	at := st.end
	for i := len(st.chunks) - 1; i >= 0; i-- {
		b := st.chunks[i]
		at -= uint64(len(b))
		if at <= offset {
			return b[offset-at:], 0
		}
	}
	return nil, 1013
}

func (s *Server) endStream(st *stream) {
	if s.streams[st.key] != st {
		return
	}
	delete(s.streams, st.key)
	st.unsubscribe()
	st.mu.Lock()
	st.closed = true
	st.chunks = nil
	close(st.wake)
	st.mu.Unlock()
}

func (s *Server) openData(sock *ws.Conn, p M, hello []byte) (*stream, uint64, transfer.Stream, byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing || len(hello) < 17 {
		return nil, 0, nil, 5
	}
	k := base64.RawURLEncoding.EncodeToString(hello[1:17])
	proto := sock.Subprotocol()
	user := principal(p)
	if hello[0] == 2 && len(hello) >= 25 {
		st := s.streams[k]
		if st == nil || st.user != user || (!st.until.IsZero() && time.Now().After(st.until)) {
			return nil, 0, nil, 1
		}
		if proto != termProto {
			return nil, 0, nil, 7
		}
		offset := binary.LittleEndian.Uint64(hello[17:])
		if _, why := st.next(offset); why != 0 {
			st.mu.Lock()
			future := offset > st.end
			st.mu.Unlock()
			s.endStream(st)
			if future {
				return nil, 0, nil, 5
			}
			return nil, 0, nil, 3
		}
		if old := st.active; old != nil {
			go old.CloseNow()
		}
		delete(s.streams, k)
		st.key = token()
		st.active = sock
		st.until = time.Time{}
		s.streams[st.key] = st
		return st, offset, nil, 0
	}
	if hello[0] != 1 {
		return nil, 0, nil, 5
	}
	t, ok := s.tickets[k]
	delete(s.tickets, k)
	if !ok || t.user != user || time.Now().After(t.until) {
		return nil, 0, nil, 1
	}
	if t.proto != "" && t.proto != proto {
		return nil, 0, nil, 7
	}
	b := s.blocks[t.bid]
	if b == nil {
		return nil, 0, nil, 6
	}
	var n [8]byte
	rand.Read(n[:])
	st := &stream{active: sock, user: user, key: token(), bid: t.bid, client: t.client, nonce: max(1, binary.LittleEndian.Uint64(n[:])), wake: make(chan struct{}, 1)}
	if proto == byteProto && t.run != nil {
		return st, 0, t.run, 0
	}
	if proto != termProto || b.term == nil || t.ref != "terminal" {
		return st, 0, nil, 0
	}
	for _, prior := range s.streams {
		if prior.bid == t.bid && prior.client == t.client {
			if prior.active != nil {
				return nil, 0, nil, 2
			}
			s.endStream(prior)
		}
	}
	stop, e := b.term.Subscribe(st.nonce, "", st.push)
	if e != nil {
		return nil, 0, nil, 6
	}
	st.unsubscribe = stop
	s.streams[st.key] = st
	return st, 0, nil, 0
}

func (s *Server) data(w http.ResponseWriter, r *http.Request, p M) {
	sock := s.accept(w, r, termProto, byteProto)
	if sock == nil {
		return
	}
	defer sock.CloseNow()
	sock.SetReadLimit(64)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	typ, hello, e := sock.Read(ctx)
	cancel()
	if e != nil || typ != ws.MessageBinary {
		return
	}
	sock.SetReadLimit(maxMessage)
	st, pos, run, reject := s.openData(sock, p, hello)
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	write := func(data []byte) error {
		deadline, done := context.WithTimeout(ctx, 30*time.Second)
		defer done()
		return sock.Write(deadline, ws.MessageBinary, data)
	}
	if reject != 0 {
		write([]byte{0x82, reject})
		sock.Close(1008, "Unable to open the requested stream")
		return
	}
	welcome := make([]byte, 32)
	welcome[0] = 0x81
	s.mu.Lock()
	raw, _ := base64.RawURLEncoding.DecodeString(st.key)
	s.mu.Unlock()
	copy(welcome[1:], raw)
	binary.LittleEndian.PutUint64(welcome[24:], st.nonce)
	clean := false
	if st.unsubscribe != nil {
		binary.LittleEndian.PutUint32(welcome[20:], 60000)
		defer func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			if st.active == sock {
				st.active = nil
				st.until = time.Now().Add(time.Minute)
				if clean {
					s.endStream(st)
				}
			}
		}()
	}
	if write(welcome) != nil {
		return
	}
	if run == nil && st.unsubscribe == nil {
		sock.Close(1008, "This block does not offer the selected stream")
		return
	}
	go ping(ctx, sock)
	if run != nil {
		e = run(func() ([]byte, error) {
			typ, b, e := sock.Read(ctx)
			if e == nil && typ != ws.MessageBinary {
				return nil, errors.New("expected binary data")
			}
			return b, e
		}, write)
		if e == nil {
			sock.Close(1000, "ok")
		} else {
			msg := e.Error()
			if len(msg) > 120 {
				msg = msg[:120]
				for !utf8.ValidString(msg) && len(msg) > 0 {
					msg = msg[:len(msg)-1]
				}
			}
			sock.Close(4006, msg)
		}
		return
	}
	done := make(chan error, 1)
	go func() { _, _, err := sock.Read(ctx); done <- err }()
	for {
		b, code := st.next(pos)
		if code != 0 {
			clean = true
			sock.Close(code, "stream ended")
			return
		}
		if len(b) > 0 {
			if len(b) > 64<<10 {
				b = b[:64<<10]
			}
			if write(b) != nil {
				return
			}
			pos += uint64(len(b))
			continue
		}
		select {
		case <-st.wake:
			s.mu.Lock()
			replaced := st.active != sock
			s.mu.Unlock()
			if replaced {
				st.mu.Lock()
				if !st.closed {
					select {
					case st.wake <- struct{}{}:
					default:
					}
				}
				st.mu.Unlock()
				return
			}
		case e := <-done:
			clean = ws.CloseStatus(e) == 1000
			return
		}
	}
}
