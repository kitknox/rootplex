// Package transfer implements the bytes subprotocol for file and tunnel
// blocks. The server authenticates control calls and issues single-use tickets.
package transfer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
)

// Stream runs after a data welcome. One call to read or write transfers one
// binary WebSocket message. Empty messages half-close the corresponding side.
// On return, the caller closes the socket, unblocking any pending read.
type Stream func(read func() ([]byte, error), write func([]byte) error) error

const chunkSize = 64 << 10

type object = map[string]any

type Block struct {
	// Set both callbacks before the first call on a terminal.
	Cwd   func() string
	Paste func(string) error

	ctx              context.Context
	cancel           context.CancelFunc
	flavor, home, wd string
	tunnel           *tunnel
	mu               sync.Mutex
	batches          map[batchKey]*batch
}

func New(flavor string, opts object, emit func(string, object)) (*Block, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	b := &Block{home: home, wd: home, batches: make(map[batchKey]*batch)}
	b.ctx, b.cancel = context.WithCancel(context.Background())
	switch flavor {
	case "fs":
		b.flavor = "fs"
		dir := str(opts, "working_dir")
		if dir != "" && dir != "~" && !strings.HasPrefix(dir, "~/") && !filepath.IsAbs(dir) {
			return nil, errors.New("working_dir must be absolute or start with ~")
		}
		b.wd = b.resolve(dir)
		if fi, err := os.Stat(b.wd); err != nil {
			return nil, err
		} else if !fi.IsDir() {
			return nil, fmt.Errorf("%s is not a directory", b.wd)
		}
	case "terminal":
		b.flavor = "terminal"
		if env, ok := opts["env"].(object); ok && filepath.IsAbs(str(env, "HOME")) {
			b.home = str(env, "HOME")
		}
		b.wd = b.resolve(str(opts, "cwd"))
	case "dial", "listen":
		b.flavor = flavor
		b.tunnel, err = newTunnel(b, opts, emit)
		if err != nil {
			b.cancel()
			return nil, err
		}
	default:
		return nil, fmt.Errorf("unsupported transfer flavor %q", flavor)
	}
	return b, nil
}

func (b *Block) SetOwner(id string) {
	if b.tunnel != nil {
		b.tunnel.setOwner(id)
	}
}

func (b *Block) Close() {
	b.cancel()
	if b.tunnel != nil {
		b.tunnel.close()
	}
}

// Call returns additional result fields plus an optional stream for a ticket.
// A nil stream is a complete reply, including the cache-hit case.
func (b *Block) Call(client, method string, args object) (object, Stream, error) {
	return b.CallContext(b.ctx, client, method, args)
}

// CallContext ties file streams and pending terminal pastes to both the
// requester's lifetime and the lifetime of the block.
func (b *Block) CallContext(ctx context.Context, client, method string, args object) (object, Stream, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if err := b.ctx.Err(); err != nil {
		return nil, nil, err
	}
	if b.tunnel != nil {
		switch method {
		case "info":
			return b.tunnel.info(), nil, nil
		case "connect":
			return object{}, b.tunnel.connect(client, str(args, "data_ref_id")), nil
		}
	}
	if method == "list_dir" && b.flavor == "terminal" {
		return b.list(args), nil, nil
	}
	if method == "upload_begin" || method == "download_begin" {
		ref := str(args, "ref")
		if !validRef.MatchString(ref) || !strings.HasPrefix(ref, strings.TrimSuffix(method, "_begin")+":") {
			return nil, nil, errors.New("ref must include the transfer direction and a canonical UUID")
		}
		if b.flavor == "terminal" {
			if method == "upload_begin" {
				return b.upload(ctx, client, args)
			}
			return b.download(ctx, args)
		}
		if b.flavor == "fs" {
			if method == "upload_begin" {
				return b.unpack(ctx, str(args, "path"), args, nil)
			}
			return b.pack(ctx, args, false)
		}
	}
	return nil, nil, fmt.Errorf("unknown %s block method %q", b.flavor, method)
}

// Don't allocate cancellation hooks for tickets that are never redeemed.
func (b *Block) fileStream(ctx context.Context, run func(context.Context, func() ([]byte, error), func([]byte) error) error) Stream {
	return func(read func() ([]byte, error), write func([]byte) error) error {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		stop := context.AfterFunc(b.ctx, cancel)
		defer stop()
		if err := b.ctx.Err(); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return run(ctx, read, write)
	}
}

var validRef = regexp.MustCompile("^(upload|download):[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$")

func str(o object, k string) string { s, _ := o[k].(string); return s }
func number(o object, k string) int64 {
	switch v := o[k].(type) {
	case float64:
		if v >= math.MinInt64 && v < math.MaxInt64 && math.Trunc(v) == v {
			return int64(v)
		}
	case int64:
		return v
	case int:
		return int64(v)
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return n
		}
	}
	return -1
}

func (b *Block) resolve(name string) string {
	if name == "~" || strings.HasPrefix(name, "~/") {
		return filepath.Join(b.home, strings.TrimPrefix(name, "~"))
	}
	if filepath.IsAbs(name) {
		return filepath.Clean(name)
	}
	base := b.wd
	if b.Cwd != nil {
		if cwd := b.Cwd(); filepath.IsAbs(cwd) {
			base = cwd
		}
	}
	return filepath.Join(base, name)
}

func checkSpace(dir string, size int64) error {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(dir, &stat); err != nil {
		return err
	}
	if stat.Bsize > 0 && (uint64(size)+uint64(stat.Bsize)-1)/uint64(stat.Bsize) > uint64(stat.Bavail) {
		return fmt.Errorf("%s: insufficient disk space", dir)
	}
	return nil
}

// frameReader presents a sequence of binary messages as a continuous file.
// A socket closed without an explicit empty message is a failed transfer.
type frameReader struct {
	ctx     context.Context
	read    func() ([]byte, error)
	pending []byte
	eof     bool
	count   int64
}

func (r *frameReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	if r.eof {
		return 0, io.EOF
	}
	if len(r.pending) == 0 {
		data, err := r.read()
		if errors.Is(err, io.EOF) {
			return 0, io.ErrUnexpectedEOF
		}
		if err != nil {
			return 0, err
		}
		if len(data) == 0 {
			r.eof = true
			return 0, io.EOF
		}
		if len(data) > chunkSize {
			return 0, errors.New("oversized data message")
		}
		r.pending = data
	}
	n := copy(p, r.pending)
	r.count += int64(n)
	r.pending = r.pending[n:]
	return n, nil
}

type frameWriter struct {
	ctx   context.Context
	write func([]byte) error
}

func (w frameWriter) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		if err := w.ctx.Err(); err != nil {
			return written, err
		}
		n := min(len(p), chunkSize)
		if err := w.write(p[:n]); err != nil {
			return written, err
		}
		written += n
		p = p[n:]
	}
	return written, nil
}
