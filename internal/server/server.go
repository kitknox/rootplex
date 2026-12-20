package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/kitknox/rootplex/internal/layout"
	"github.com/kitknox/rootplex/internal/login"
	"github.com/kitknox/rootplex/internal/terminal"
	"github.com/kitknox/rootplex/internal/transfer"
	"github.com/kitknox/rootplex/internal/unixsocket"
	"github.com/kitknox/rootplex/internal/wire"
)

type Config struct {
	listenTailnetTCP                             func(string, string) (net.Listener, error)
	Ready                                        func() error
	TailnetAllowIdentified                       bool
	TailnetDenySelf                              bool
	TailscaledSocket                             string
	Endpoints, Origins, BlockDirs                []string
	PluginReload                                 bool
	Dir, ConfigFile, RexSocket                   string
	Restore, Anonymous, ExitEmpty, NoFS          bool
	SocketMode                                   os.FileMode
	MaxSessions, MaxBlocks, MaxWindows, MaxPanes int
	Tail                                         M
}
type Server struct {
	mu       sync.Mutex // serializes control calls, events and attachment changes
	cfg      Config
	stateDir *os.File
	catalog
	model                   layout.Model
	started, host, instance string
	listeners               []M
	httpd                   *http.Server
	rexListener             net.Listener
	rexEnabled, rexAuto     bool
	rexTail                 *rexTailnet
	blocks                  map[string]*block
	clients                 map[string]*client
	order                   []string
	tickets                 map[string]ticket
	streams                 map[string]*stream
	stop                    chan struct{}
	stopOnce                sync.Once
	config                  M
	lua                     *script
	networks                map[string]network
	snapshots               map[string][]byte
	resumes                 map[string]M
	closing                 bool
}
type network interface {
	status() M
	call(string, M) (M, error)
	close()
}
type block struct {
	plugin, busy bool
	term         *terminal.Terminal
	files        *transfer.Block
	step         string
	generation   int
}
type identity struct{}

func peer(uid, gid, pid int) M {
	return M{"kind": "peer", "transport": "unix", "display": fmt.Sprintf("uid %d", uid), "uid": uid, "gid": gid, "pid": pid}
}

func principal(p M) string {
	switch str(p, "kind") {
	case "peer":
		if !isLocal(p) {
			return fmt.Sprint("gateway:", p["uid"])
		}
		return fmt.Sprint("unix:", p["uid"])
	case "tailscale", "paired_device":
		return str(p, "kind") + ":" + str(p, "user_id") + ":" + str(p, "node")
	default:
		host, _, _ := net.SplitHostPort(str(p, "remote_addr"))
		return "tcp:" + host
	}
}

func isLocal(p M) bool { return str(p, "kind") == "peer" && p["path"] == nil }
func connection(ctx context.Context, c net.Conn) context.Context {
	if li, ok := c.(interface{ LoginPrincipal() M }); ok {
		return context.WithValue(ctx, identity{}, li.LoginPrincipal())
	}
	if tk, ok := c.(interface{ TailnetPrincipal(*http.Request) M }); ok {
		return context.WithValue(ctx, identity{}, tk)
	}
	p := M{"kind": "anonymous", "transport": "tcp", "display": "anonymous", "remote_addr": c.RemoteAddr().String()}
	if u, ok := c.(*net.UnixConn); ok {
		p = nil
		if raw, e := u.SyscallConn(); e == nil {
			raw.Control(func(fd uintptr) { p = credentials(int(fd)) })
		}
	}
	return context.WithValue(ctx, identity{}, p)
}

func (s *Server) Stop() { s.stopOnce.Do(func() { close(s.stop) }) }

func newServer(cfg Config) *Server {
	s := &Server{cfg: cfg, started: stamp(), host: uuid(), instance: uuid(), blocks: map[string]*block{}, clients: map[string]*client{}, tickets: map[string]ticket{}, streams: map[string]*stream{}, networks: map[string]network{}, stop: make(chan struct{}), config: M{"generation": 0}}
	s.model = layout.Model{MaxSessions: cfg.MaxSessions, MaxWindows: cfg.MaxWindows, MaxBlocks: cfg.MaxBlocks, MaxPanes: cfg.MaxPanes, Start: s.startBlock, Close: s.closeBlock, Owner: s.owner, Emit: s.emit, Clients: func() map[string]string {
		out := map[string]string{}
		for id, c := range s.clients {
			out[id] = str(c.info, "label")
		}
		return out
	}, Attached: func(id, sid string) bool { c := s.clients[id]; return c != nil && c.attached[sid] != "" }, Principal: func(id string) string {
		if c := s.clients[id]; c != nil {
			return principal(c.peer)
		}
		return id
	}}
	s.model.Invalidate = s.invalidateBlock
	s.model.SessionClosing = s.sessionClosing
	return s
}

func Run(ctx context.Context, cfg Config) error {
	if len(cfg.Endpoints) == 0 || cfg.Dir == "" {
		return errors.New("listen endpoint and state directory required")
	}
	dir, err := OpenStateDir(cfg.Dir, true)
	if err != nil {
		return err
	}
	defer dir.Close()
	cfg.Dir = dir.Name()
	lock, err := OpenStateFile(dir, "lock", os.O_CREATE|os.O_RDWR)
	if err != nil {
		return err
	}
	defer lock.Close()
	if e := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); e != nil {
		return fmt.Errorf("locking state directory: %w", e)
	}
	s := newServer(cfg)
	s.stateDir = dir
	defer transfer.Cleanup()
	var listeners []net.Listener
	for _, address := range cfg.Endpoints {
		l, e := s.listen(address)
		if e != nil {
			return e
		}
		listeners = append(listeners, l)
		defer l.Close()
	}
	s.mu.Lock()
	err = s.load()
	s.mu.Unlock()
	defer s.shutdown()
	if err != nil {
		return err
	}
	if cfg.PluginReload && len(cfg.BlockDirs) > 0 {
		watch, cancel := context.WithCancel(ctx)
		defer cancel()
		go s.watchPlugins(watch)
	}
	if e := s.startNetworks(); e != nil {
		return e
	}
	httpd := &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, ConnContext: connection}
	defer httpd.Close()
	s.httpd = httpd
	s.restoreRex()
	type listenerExit struct {
		index int
		err   error
	}
	simEnabled := simulatorEnabled()
	exits := make(chan listenerExit, len(listeners))
	running := slices.Clone(s.listeners)
	for i, l := range listeners {
		log.Printf("rootplex listening on %s", l.Addr())
		go func() { exits <- listenerExit{i, httpd.Serve(l)} }()
	}
	if cfg.Ready != nil {
		if e := cfg.Ready(); e != nil {
			return e
		}
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
		case <-s.stop:
		case exit := <-exits:
			if exit.index != 0 {
				// An extra listener can disappear independently, for example
				// when a foreground Serve registration expires.
				log.Printf("Listener %s stopped: %v", listeners[exit.index].Addr(), exit.err)
				running[exit.index] = nil
				s.mu.Lock()
				s.listeners = slices.DeleteFunc(slices.Clone(running), func(v M) bool { return v == nil })
				s.mu.Unlock()
				continue
			}
			// Preserve sessions before reporting failure of the main listener.
			err = exit.err
		case now := <-tick.C:
			enabled := simulatorEnabled()
			s.mu.Lock()
			// Clients cache configured actions until the keymap changes.
			if enabled != simEnabled {
				simEnabled = enabled
				s.emit("", "keymap_changed", s.config)
			}
			s.model.Expire()
			if r := s.rexTail; r != nil && !r.retry.IsZero() && now.After(r.retry) {
				s.startRexTailnet()
			}
			for _, c := range s.clients {
				if c.conn == nil && now.Sub(c.lost) >= time.Minute {
					s.evict(c)
				}
			}
			for k, t := range s.tickets {
				if t.expired(now) {
					if t.cancel != nil {
						t.cancel()
					}
					delete(s.tickets, k)
				}
			}
			for _, st := range s.streams {
				if !st.until.IsZero() && now.After(st.until) {
					s.endStream(st)
				}
			}
			idle := cfg.ExitEmpty && len(s.model.Sessions) == 0 && len(s.clients) == 0
			s.mu.Unlock()
			if !idle {
				continue
			}
		}
		s.mu.Lock()
		s.closing = true
		err = errors.Join(err, s.save())
		s.mu.Unlock()
		return err
	}
}

func (s *Server) shutdown() {
	s.mu.Lock()
	s.closing = true
	s.closeRex()
	for _, c := range s.clients {
		if c.conn != nil {
			c.conn.cancel()
		}
		if c.script != nil {
			c.script.close()
		}
	}
	for _, st := range s.streams {
		s.endStream(st)
	}
	for _, b := range s.blocks {
		b.close()
	}
	if s.lua != nil {
		s.lua.close()
	}
	s.mu.Unlock()
	for _, n := range s.networks {
		n.close()
	}
}

func listenUnix(path string, mode os.FileMode) (net.Listener, error) {
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return nil, e
	}
	if fi, e := os.Lstat(path); e == nil && fi.Mode()&os.ModeSocket != 0 {
		if conn, err := net.DialTimeout("unix", path, time.Second); err == nil {
			conn.Close()
			return nil, errors.New("socket already in use")
		} else if errors.Is(err, unix.ECONNREFUSED) && fi.Sys().(*syscall.Stat_t).Uid == uint32(os.Getuid()) {
			if e := unixsocket.Remove(path, fi); e != nil {
				return nil, e
			}
		}
	}
	return unixsocket.Listen(path, mode)
}

func (s *Server) listen(raw string) (net.Listener, error) {
	if filepath.IsAbs(raw) {
		raw = (&url.URL{Scheme: "unix", Path: raw}).String()
	}
	u, e := url.Parse(raw)
	if e != nil {
		return nil, e
	}
	var l net.Listener
	mode, admission := "unix", "peer_credentials"
	switch u.Scheme {
	case "login-server":
		l, e = login.Inherited(u)
		admission = "login_server"
	case "tailnet", "tailnet-serve":
		return s.listenTailnet(raw, u)
	case "unix":
		if !filepath.IsAbs(u.Path) || u.Host != "" {
			return nil, errors.New("expected unix:///absolute/path")
		}
		l, e = listenUnix(u.Path, s.cfg.SocketMode)
	case "http", "tcp":
		if !s.cfg.Anonymous {
			return nil, errors.New("TCP grants full shell access and requires --allow-anonymous")
		}
		mode, admission = "tcp", "anonymous"
		l, e = net.Listen("tcp", u.Host)
	default:
		return nil, fmt.Errorf("unknown endpoint %q", raw)
	}
	if e != nil {
		return nil, e
	}
	s.listeners = append(s.listeners, M{"endpoint": raw, "transport": mode, "admission": admission, "addresses": []string{l.Addr().String()}, "primary": len(s.listeners) == 0})
	return l, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := obj(r.Context().Value(identity{}))
	if tk, ok := r.Context().Value(identity{}).(interface{ TailnetPrincipal(*http.Request) M }); ok {
		p = tk.TailnetPrincipal(r)
	}
	if p == nil || str(p, "kind") == "peer" && p["uid"] != os.Getuid() && s.cfg.SocketMode&0070 == 0 {
		http.Error(w, "unauthorized", 403)
		return
	}
	switch r.URL.Path {
	case "/api/control":
		s.control(w, r, p)
	case "/api/data":
		s.data(w, r, p)
	case "/api/help", "/llms.txt", "/llms.html":
		// Catalog updates replace the whole immutable value.
		s.mu.Lock()
		current := &Server{catalog: s.catalog}
		s.mu.Unlock()
		if r.URL.Path != "/api/help" {
			current.guide(w, isLocal(p), strings.HasSuffix(r.URL.Path, "html"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(current.discovery(isLocal(p), false))
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) startBlock(b *layout.Block) error {
	var flavorSpec M
	for _, v := range arr(s.byCreator[b.Creator]["flavors"]) {
		if str(obj(v), "flavor") == b.Flavor {
			flavorSpec = obj(v)
			break
		}
	}
	if flavorSpec == nil {
		return missing("block flavor")
	}
	if s.plugins[b.Creator] != "" {
		if err := validate(obj(flavorSpec["options_schema"]), b.Options, "options"); err != nil {
			return err
		}
		s.blocks[b.ID] = &block{plugin: true}
		return nil
	}
	opts := maps.Clone(b.Options)
	if opts == nil {
		opts = M{}
	}
	opts["session_id"] = b.SessionID
	x := &block{step: str(opts, "step"), generation: 1}
	emit := func(name string, p M) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.closing || s.blocks[b.ID] != x || s.model.Block(b.SessionID, b.ID) == nil {
			return
		}
		if name == "simulator_display" {
			aspect, _ := p["aspect"].(float64)
			s.model.SetSimulatorAspect(b.SessionID, b.ID, aspect)
			return
		}
		if name == "exit" {
			s.model.Call("", "block.close", M{"session_id": b.SessionID, "block_id": b.ID, "process_exit": true})
			return
		}
		s.emit(b.SessionID, "block_event", M{"block_id": b.ID, "creator_name": b.Creator, "name": name, "payload": p})
	}
	if b.Creator != wire.Onboarding {
		flavor := strings.TrimPrefix(b.Flavor, b.Creator+".")
		if b.Creator == termCreator {
			flavor = "terminal"
		}
		files, e := transfer.New(flavor, opts, emit)
		if e != nil {
			return e
		}
		x.files = files
	}
	if b.Creator == termCreator {
		env := maps.Clone(obj(opts["env"]))
		if env == nil {
			env = M{}
		}
		if _, set := env["SSH_AUTH_SOCK"]; !set {
			env["SSH_AUTH_SOCK"] = transfer.TerminalAgentPath(b.SessionID, b.ID)
		}
		opts["env"] = env
		options := terminal.Options{Trust: s.lua.trust, SessionID: b.SessionID, BlockID: b.ID, Flavor: b.Flavor, Server: str(s.listeners[0], "endpoint"), Args: opts, Emit: emit, Snapshot: s.snapshots[b.ID], Restore: len(s.snapshots[b.ID]) > 0}
		options.DisableResume = !s.cfg.Restore
		if resume := s.resumes[b.ID]; s.cfg.Restore && resume != nil && terminal.ValidateResume(resume, s.lua.trust) == nil {
			options.Resume = true
			options.PaneOptions = opts
			options.Args = resume
		}
		t, e := terminal.Start(options)
		if e != nil && options.Resume {
			log.Printf("Unable to relaunch the saved program in %s, opening a shell", b.ID)
			options.Resume = false
			options.Args = opts
			t, e = terminal.Start(options)
		}
		if e != nil && options.Restore && str(opts, "shell") != "" {
			// A saved custom shell may have been removed since shutdown.
			log.Printf("Saved shell unavailable for %s, trying the account shell", b.ID)
			delete(opts, "shell")
			t, e = terminal.Start(options)
		}
		if e != nil {
			x.close()
			return e
		}
		x.term = t
		x.files.Cwd = t.Cwd
		x.files.Paste = t.Paste
	}
	s.blocks[b.ID] = x
	return nil
}

func (x *block) close() {
	if x.files != nil {
		x.files.Close()
	}
	if x.term != nil {
		x.term.Close()
	}
}

func (s *Server) closeBlock(b *layout.Block) {
	if x := s.blocks[b.ID]; x != nil {
		s.invalidateBlock(b)
		delete(s.blocks, b.ID)
		x.close()
	}
}

func (s *Server) owner(b *layout.Block) {
	if x := s.blocks[b.ID]; x != nil {
		if x.files != nil {
			x.files.SetOwner(b.Owner)
		}
		if x.term != nil {
			x.term.SetOwner(b.Owner)
		}
	}
}

type state struct {
	UID      int
	Sessions []*layout.Session
	Screens  map[string][]byte
	Resumes  map[string]M
}

func (s *Server) read(name string, v any) error {
	err := s.readJSON(name, v)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (s *Server) readJSON(name string, v any) error {
	f, e := s.openState(name)
	if e != nil {
		return e
	}
	defer f.Close()
	data, e := io.ReadAll(f)
	if e != nil {
		return e
	}
	return json.Unmarshal(data, v)
}

func (s *Server) load() error {
	var host string
	if err := s.readJSON("host.json", &host); errors.Is(err, os.ErrNotExist) {
		if err := s.write("host.json", s.host); err != nil {
			return err
		}
	} else if err != nil {
		return err
	} else if host == "" {
		return errors.New("empty host identity in host.json")
	} else {
		s.host = host
	}
	s.model.HostID = s.host
	s.initCatalog()
	if len(s.cfg.BlockDirs) > 0 {
		files, stamp, err := pluginFiles(s.cfg.BlockDirs)
		if err != nil {
			return err
		}
		if err = s.addPlugins(context.Background(), files, stamp); err != nil {
			return err
		}
	}
	if e := s.reload(); e != nil {
		return e
	}
	if !s.cfg.Restore {
		return nil
	}
	var st state
	saved, err := s.openState("sessions.json")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer saved.Close()
	uid := os.Geteuid()
	if err = json.NewDecoder(saved).Decode(&st); err != nil {
		return err
	}
	if st.UID != uid {
		return errors.New("session state belongs to a different account")
	}
	s.model.Sessions = st.Sessions
	s.snapshots = st.Screens
	if len(st.Resumes) > 0 {
		if uid != 0 && uid == os.Getuid() {
			s.resumes = st.Resumes
		}
		// Consume pending launches before any process can start. A failed
		// launch or crash must not repeat the same report on the next boot.
		st.Resumes = nil
		if err = s.write("sessions.json", st); err != nil {
			return err
		}
	}
	// Repair the saved layout before publishing it. A stale socket, missing
	// plugin or unavailable working directory affects only its own block.
	// Use normal pane removal without firing client events or user hooks.
	recovered := layout.Model{Sessions: st.Sessions}
	for _, sess := range st.Sessions {
		sess.Revision++
		for _, b := range sess.Blocks {
			if e := s.startBlock(b); e != nil {
				log.Printf("Skipping unavailable block %s during restore: %v", b.ID, e)
				if _, err := recovered.Call("", "block.close", M{"session_id": sess.ID, "block_id": b.ID}); err != nil {
					return fmt.Errorf("repair saved layout for %s: %w", b.ID, err)
				}
			}
		}
	}
	s.snapshots = nil
	s.resumes = nil
	return nil
}

func (s *Server) save() error {
	if !s.cfg.Restore {
		return nil
	}
	st := state{UID: os.Geteuid(), Sessions: s.model.Sessions, Resumes: map[string]M{}, Screens: map[string][]byte{}}
	for _, sess := range st.Sessions {
		for _, b := range sess.Blocks {
			if t := s.blocks[b.ID].term; t != nil {
				snap, e := t.Snapshot()
				if e != nil {
					return e
				}
				st.Screens[b.ID] = snap
				if next := t.ResumeOptions(); next != nil && st.UID != 0 && st.UID == os.Getuid() {
					st.Resumes[b.ID] = next
				}
				if b.Options == nil {
					b.Options = M{}
				}
				// A saved terminal must never silently re-execute an old command.
				delete(b.Options, "command")
				delete(b.Options, "initial_input")
				delete(b.Options, "args")
				if str(b.Options, "shell") == "none" {
					delete(b.Options, "shell")
				}
				if d := t.Cwd(); d != "" {
					b.Options["cwd"] = d
				}
			}
		}
	}
	return s.write("sessions.json", st)
}
