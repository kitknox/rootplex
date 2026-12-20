// Package terminal owns the PTY, child process and Ghostty state for a shell
// block. The VT, subscriber list, and all stream writes share a single lock,
// so snapshots and live output always meet at an exact byte boundary.
package terminal

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/kitknox/rootplex/internal/wire"
)

type object = map[string]any

type Options struct {
	Trust                              []map[string]any
	Resume                             bool
	DisableResume                      bool
	Restore                            bool // A new process is replacing the snapshot's original writer.
	Flavor, SessionID, BlockID, Server string
	Args                               object
	PaneOptions                        object // Presentation and forwarding settings when resuming a program.
	Snapshot                           []byte
	Emit                               func(string, object)
}

type subscriber struct {
	nonce uint64
	send  func([]byte)
}

type event struct {
	name    string
	payload object
}

type Terminal struct {
	mu sync.Mutex
	vt
	cmd          *exec.Cmd
	master       *os.File
	fd           ptyFD
	done         chan struct{}
	events       chan event
	input        chan []byte
	queued       atomic.Int64
	subscribers  map[*subscriber]bool
	owner        string
	size         geometry
	theme        theme
	sizes        map[string]request
	themes       map[string]theme
	blobs, clips blobStore
	status       map[string]object
	resume       []object
	trust        []trustRule
	secret       string
	expired      map[int]time.Time
	resumeSeen   map[int]resumeIdentity
	tty          uint32
	metaOwner    map[string]object
	home         string
	lastExit     object
	generation   int
	foreground   object
	listeners    map[string]time.Time
	active       bool
}

func Start(opts Options) (*Terminal, error) {
	if opts.Resume {
		if err := ValidateResume(opts.Args, opts.Trust); err != nil {
			return nil, err
		}
	}
	cmd, home, err := command(opts)
	if err != nil {
		return nil, err
	}
	t := &Terminal{
		cmd: cmd, home: home, done: make(chan struct{}), events: make(chan event, 256),
		input: make(chan []byte, 4096), subscribers: map[*subscriber]bool{},
		size: geometry{80, 24, 8, 16}, sizes: map[string]request{}, themes: map[string]theme{},
		status: map[string]object{}, metaOwner: map[string]object{}, resume: []object{}, active: true,
	}
	if !opts.DisableResume && resumeUser() {
		t.SetTrust(opts.Trust)
		t.secret = hex.EncodeToString(randBytes())
		t.cmd.Env = append(t.cmd.Env, "OSC7577_TOKEN="+t.secret)
	}
	t.resumeSeen = map[int]resumeIdentity{}
	t.expired = map[int]time.Time{}
	pane := opts.Args
	if opts.Resume && opts.PaneOptions != nil {
		pane = opts.PaneOptions
	}
	if s, ok := pane["size"].(object); ok {
		if t.size, err = t.size.parse(s); err != nil {
			return nil, err
		}
	}
	if err = t.initVT(opts.Snapshot); err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			t.freeVT()
		}
	}()
	if (opts.Restore || opts.Resume) && len(opts.Snapshot) > 0 {
		t.resetForResume()
	}
	if m, ok := pane["theme"].(object); ok {
		var th theme
		if th, err = parseTheme(m); err != nil {
			return nil, err
		}
		t.applyTheme(th)
	}
	master, slave, err := openPTY(t.size)
	if err != nil {
		return nil, fmt.Errorf("open pty: %w", err)
	}
	defer slave.Close()
	if info, statErr := slave.Stat(); statErr == nil {
		t.tty = uint32(info.Sys().(*syscall.Stat_t).Rdev)
	}
	if t.secret != "" {
		cmd.Env = append(cmd.Env, "ROOTPLEX_TTY="+ttyPath(slave))
	}
	t.master = master
	t.fd = ptyFD(master.Fd())
	cmd.Stdin = slave
	cmd.Stdout = slave
	cmd.Stderr = slave
	if opts.Resume {
		checkLaunch := maps.Clone(opts.Args)
		checkLaunch["command"], checkLaunch["cwd"] = cmd.Args, cmd.Dir
		err = ValidateResume(checkLaunch, opts.Trust)
		if err != nil {
			master.Close()
			return nil, err
		}
	}
	started := time.Now()
	if err = cmd.Start(); err != nil {
		master.Close()
		return nil, err
	}
	if input, _ := opts.Args["initial_input"].(string); input != "" {
		_ = t.queue([]byte(input))
	}
	policy, _ := pane["exit"].(object)
	threshold := 250
	if policy["quick_exit_threshold_ms"] != nil {
		threshold = num(policy["quick_exit_threshold_ms"])
	}
	drained := make(chan struct{})
	go t.dispatch(opts.Emit)
	go t.read(drained)
	go t.write()
	go t.monitor()
	go t.wait(drained, started, policy["on_completion"] != false, time.Duration(threshold)*time.Millisecond)
	return t, nil
}

func num(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case float64:
		if float64(int(n)) == n {
			return int(n)
		}
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	}
	return 0
}

func (t *Terminal) emit(name string, payload object) {
	// Never call application code under mu or let a stalled control channel
	// prevent the PTY from draining.
	select {
	case t.events <- event{name, payload}:
	default:
	}
}

func (t *Terminal) dispatch(emit func(string, object)) {
	for {
		select {
		case e := <-t.events:
			if emit != nil {
				emit(e.name, e.payload)
			}
		case <-t.done:
			return
		}
	}
}

func (t *Terminal) read(drained chan struct{}) {
	defer close(drained)
	buf := make([]byte, 32768)
	for {
		n, err := t.master.Read(buf)
		if n > 0 {
			t.mu.Lock()
			if t.term == nil || t.lastExit != nil {
				t.mu.Unlock()
				return
			}
			t.active = true
			t.feed(slices.Clone(buf[:n]))
			t.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

func (t *Terminal) queue(p []byte) error {
	if t.lastExit != nil {
		return errors.New("terminal process exited")
	}
	if len(p) == 0 {
		return nil
	}
	n := int64(len(p))
	if t.queued.Add(n) <= 4<<20 {
		select {
		case t.input <- p:
			t.active = true
			return nil
		default:
		}
	}
	t.queued.Add(-n)
	return errors.New("terminal input queue full")
}

func (t *Terminal) write() {
	for {
		select {
		case p := <-t.input:
			_, err := t.master.Write(p)
			t.queued.Add(-int64(len(p)))
			if err != nil {
				return
			}
		case <-t.done:
			return
		}
	}
}

func (t *Terminal) wait(drained chan struct{}, started time.Time, auto bool, quick time.Duration) {
	err := t.cmd.Wait()
	elapsed := time.Since(started)
	// Drain the slave's last write before reporting exit. A background
	// process may still hold the tty after its parent exits.
	select {
	case <-drained:
	case <-time.After(time.Second):
		t.master.SetReadDeadline(time.Now())
	case <-t.done:
		return
	}
	t.mu.Lock()
	if t.term == nil {
		t.mu.Unlock()
		return
	}
	result := object{"exit_code": t.cmd.ProcessState.ExitCode()}
	if err != nil {
		result["error"] = err.Error()
	}
	t.lastExit = result
	t.clearStatus("", "child_exited")
	t.processChanged(nil, nil)
	t.broadcast("child_exited", result)
	t.mu.Unlock()
	// These two lifecycle events are never dropped. Preserve FIFO order
	// with the VT effects produced by the final read.
	select {
	case t.events <- event{"child_exited", result}:
	case <-t.done:
		return
	}
	if auto && (err == nil || elapsed > quick) {
		select {
		case t.events <- event{"exit", result}:
		case <-t.done:
		}
	}
}

// Close stops accepting input, hangs up the PTY, and releases the VT.
func (t *Terminal) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.term == nil {
		return
	}
	close(t.done)
	t.master.Close()
	if t.lastExit == nil {
		_ = t.cmd.Process.Signal(syscall.SIGHUP)
		time.AfterFunc(time.Second, func() { _ = t.cmd.Process.Kill() })
	}
	t.freeVT()
	clear(t.subscribers)
}

func (t *Terminal) Snapshot() ([]byte, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.term == nil {
		return nil, os.ErrClosed
	}
	return t.snapshot()
}

func (t *Terminal) Restore(data []byte) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.term == nil {
		return os.ErrClosed
	}
	if len(t.subscribers) > 0 {
		return errors.New("cannot replace a live stream")
	}
	if len(data) == 0 {
		return errors.New("empty snapshot")
	}
	if err := t.initVT(data); err != nil {
		return err
	}
	return t.setWinsize(t.size)
}

// Subscribe calls send with one complete Ghostty snapshot followed by
// ordered VT output and APC messages. send must enqueue without blocking.
func (t *Terminal) Subscribe(nonce uint64, owner string, send func([]byte)) (func(), error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.term == nil {
		return nil, os.ErrClosed
	}
	p, err := t.snapshot()
	if err != nil {
		return nil, err
	}
	sub := &subscriber{nonce, send}
	t.subscribers[sub] = true
	send(p)
	if owner == "" {
		owner = t.owner
	}
	sub.message("resize", t.size.message(owner))
	if t.theme.values != nil {
		sub.message("theme", t.theme.values)
	}
	if t.lastExit != nil {
		sub.message("child_exited", t.lastExit)
	}
	return func() { t.mu.Lock(); delete(t.subscribers, sub); t.mu.Unlock() }, nil
}

func (s *subscriber) message(kind string, payload object) {
	m := maps.Clone(payload)
	m["type"] = kind
	b, _ := json.Marshal(m)
	s.send(fmt.Appendf(nil, wire.APCPrefix+"%d;%s\x1b\\", s.nonce, b))
}

func (t *Terminal) broadcast(kind string, m object) {
	for s := range t.subscribers {
		s.message(kind, m)
	}
}

func (t *Terminal) Paste(text string) error {
	_, err := t.Call("event", object{"type": "paste", "payload": object{"text": text}})
	return err
}

func (t *Terminal) Call(method string, args object) (object, error) {
	return t.CallFor("", method, args)
}

// CallFor applies a terminal method for a particular control client.
func (t *Terminal) CallFor(client, method string, args object) (object, error) {
	return t.CallFrom(client, nil, method, args)
}

// CallFrom captures the peer at request time, before asynchronous delivery.
func (t *Terminal) CallFrom(client string, peer object, method string, args object) (object, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.term == nil {
		return nil, os.ErrClosed
	}
	switch method {
	case "key":
		return object{"handled": false}, t.key(args)
	case "event":
		return object{}, t.event(args)
	case "input":
		return t.inputParts(args)
	case "write":
		data, ok := args["data"].(string)
		if !ok {
			return nil, errors.New("data must be a string")
		}
		// A held pane can outlive its child. Acknowledge late writes
		// without retaining input for another process.
		if t.lastExit != nil {
			return object{"bytes_written": len(data)}, nil
		}
		return object{"bytes_written": len(data)}, t.queue([]byte(data))
	case "format":
		text, err := t.format(args)
		if err != nil {
			return nil, err
		}
		return t.blobs.formatted(text, num(args["max_bytes"]))
	case "blob_read":
		return t.blobs.read(args)
	case "clipboard_read":
		return t.clips.read(args)
	case "clear":
		t.clear()
	case "reset":
		t.feed([]byte("\x18\x1bc"))
	case "resize":
		return object{}, t.resize(client, args, peer)
	case "set_theme":
		return object{}, t.setTheme(client, args)
	case "size":
		return t.sizeInfo(), nil
	case "title", "pwd":
		info := t.metadata(method)
		if method == "pwd" && info["pwd"] == "" {
			delete(info, "pwd")
		}
		return info, nil
	case "modes":
		return t.modes(), nil
	case "input_mode":
		return t.inputMode()
	case "process":
		return t.process(), nil
	case "ports":
		return t.ports(), nil
	case "program_status":
		return object{"records": t.records()}, nil
	case "program_resume_records":
		t.refreshDetection()
		return object{"records": slices.Clone(t.resume)}, nil
	default:
		return nil, fmt.Errorf("unknown terminal method %q", method)
	}
	return object{}, nil
}

func randBytes() []byte { b := make([]byte, 32); rand.Read(b); return b }
