package server

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/fsnotify/fsnotify"
)

// Watches are owned by one control connection. File paths never enter
// the session-wide event stream.
func (s *Server) previewWatch(c *client, sid, id, method string, args M) (M, error) {
	key := str(args, "watch")
	if key == "" || len(key) > 128 || c.conn == nil || c.attached[sid] == "" {
		return nil, bad("attach and supply a watch id")
	}
	l := c.conn
	if l.watches == nil {
		l.watches = make(map[string]*fileWatch)
	}
	if old := l.watches[key]; old != nil {
		if old.block != id || old.session != sid {
			return nil, bad("watch belongs to another block")
		}
		old.stop()
		delete(l.watches, key)
	}
	if method == "unwatch_file" {
		return M{}, nil
	}
	if len(l.watches) >= 64 {
		return nil, bad("too many watches")
	}
	path := str(args, "path")
	if !filepath.IsAbs(path) {
		return nil, bad("watch requires an absolute path")
	}
	path = filepath.Clean(path)
	x := s.blocks[id]
	ctx, stop := context.WithCancel(l.ctx)
	w := &fileWatch{sid, id, stop}
	l.watches[key] = w
	s.mu.Unlock()
	// kqueue opens one descriptor per directory entry. On these hosts sample
	// only this path, including its inode so atomic replacements are visible.
	var watcher *fsnotify.Watcher
	var events <-chan fsnotify.Event
	var failures <-chan error
	var previous os.FileInfo
	var err error
	interval := time.Second
	switch runtime.GOOS {
	case "darwin", "ios", "freebsd", "openbsd", "netbsd", "dragonfly":
		interval = 250 * time.Millisecond
		previous, _ = os.Stat(path)
	default:
		watcher, err = fsnotify.NewWatcher()
		if err == nil {
			err = watcher.Add(filepath.Dir(path))
			events, failures = watcher.Events, watcher.Errors
		}
	}
	s.mu.Lock()
	if err != nil || s.blocks[id] != x || c.conn != l || l.watches[key] != w || c.attached[sid] == "" {
		if watcher != nil {
			watcher.Close()
		}
		stop()
		if l.watches[key] == w {
			delete(l.watches, key)
		}
		if err != nil {
			return nil, err
		}
		return nil, missing("watch")
	}
	go func() {
		if watcher != nil {
			defer watcher.Close()
		}
		defer stop()
		defer func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			if l.watches[key] == w {
				delete(l.watches, key)
			}
		}()
		timer := time.NewTimer(interval)
		defer timer.Stop()
		dirty := false
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-events:
				if !ok {
					return
				}
				if ev.Name == path || ev.Name == filepath.Dir(path) {
					if !dirty {
						timer.Reset(200 * time.Millisecond)
					}
					dirty = true
				}
			case _, ok := <-failures:
				if !ok {
					return
				}
				dirty = true
				timer.Reset(200 * time.Millisecond)
			case <-timer.C:
				if watcher == nil {
					current, _ := os.Stat(path)
					dirty = (previous == nil) != (current == nil) || (previous != nil && current != nil && (!os.SameFile(previous, current) || previous.Size() != current.Size() || !previous.ModTime().Equal(current.ModTime())))
					previous = current
				}
				s.mu.Lock()
				valid := c.conn == l && c.attached[sid] != "" && s.blocks[id] == x && s.model.Block(sid, id) != nil && l.watches[key] == w
				if valid && dirty {
					l.event("session_event", M{"session_id": sid, "event": M{"type": "block_event", "payload": M{"block_id": id, "creator_name": termCreator, "name": "file_changed", "payload": M{"watch": key}}}})
				}
				s.mu.Unlock()
				if !valid {
					return
				}
				dirty = false
				timer.Reset(interval)
			}
		}
	}()
	return M{}, nil
}

type fileWatch struct {
	session, block string
	stop           context.CancelFunc
}
