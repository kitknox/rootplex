package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"time"
)

type rexTailnet struct {
	cancel       context.CancelFunc
	listener     net.Listener
	info         M
	url, problem string
	retry        time.Time
}

// Legacy true means local only. Never expand access on upgrade.
func (s *Server) restoreRex() {
	if s.cfg.RexSocket == "" {
		return
	}
	var saved any
	if err := s.readJSON("rex.json", &saved); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("reading Rex mode: %v", err)
		}
		return
	}
	if saved != true && saved != "auto" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rexEnabled, s.rexAuto = true, saved == "auto"
	if _, err := s.rexMode(M{"enabled": true, "local_only": !s.rexAuto}); err != nil {
		log.Print(err)
	}
}

// Called under s.mu. Closing a listener leaves existing WebSockets intact.
func (s *Server) rexMode(args M) (M, error) {
	path := s.cfg.RexSocket
	if path == "" || s.httpd == nil || s.closing {
		return nil, unsupported("Rex mode is unavailable")
	}
	if _, set := args["local_only"]; set && !flag(args, "enabled") {
		return nil, bad("local_only requires enabled=true")
	}
	if enabled, set := args["enabled"].(bool); set {
		auto := enabled && !flag(args, "local_only")
		start := enabled && s.rexListener == nil
		if start {
			l, err := listenUnix(path, 0600)
			if err != nil {
				return nil, conflict(fmt.Sprintf("cannot listen on Rex socket %s: %v", path, err))
			}
			s.rexListener = l
		}
		if enabled != s.rexEnabled || auto != s.rexAuto {
			var saved any = enabled
			if auto {
				saved = "auto"
			}
			if err := s.write("rex.json", saved); err != nil {
				if start {
					s.closeRex()
				}
				return nil, err
			}
			s.rexEnabled, s.rexAuto = enabled, auto
		}
		if !enabled {
			s.closeRex()
		} else {
			if start {
				go s.serveRex(s.rexListener)
			}
			if !auto {
				s.closeRexTailnet()
			} else if s.rexTail == nil || s.rexTail.problem != "" {
				s.startRexTailnet()
			}
		}
	}
	out := M{"enabled": s.rexEnabled, "active": s.rexListener != nil, "socket": path, "local_only": s.rexEnabled && !s.rexAuto}
	if r := s.rexTail; r != nil {
		switch {
		case r.listener != nil:
			out["url"] = r.url
		case r.problem != "":
			out["tailnet_error"] = r.problem
		default:
			out["connecting"] = true
		}
	}
	return out, nil
}

// Discovery can block on tailscaled. Only publish results for the current
// attempt, even if the user turned Rex off and back on during discovery.
func (s *Server) startRexTailnet() {
	s.closeRexTailnet()
	ctx, cancel := context.WithCancel(context.Background())
	r := &rexTailnet{cancel: cancel}
	s.rexTail = r
	cfg := s.cfg
	go func() {
		defer cancel()
		l, info, url, err := openRexTailnet(ctx, cfg)
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.rexTail != r || s.closing {
			if l != nil {
				l.Close()
			}
			return
		}
		if err != nil {
			r.problem = err.Error()
			if wireError(err)["code"] != "not_supported" {
				r.retry = time.Now().Add(30 * time.Second)
			}
			return
		}
		r.listener, r.info, r.url = l, info, url
		go s.serveRex(l)
	}()
}

func (s *Server) serveRex(l net.Listener) {
	err := s.httpd.Serve(l)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rexListener == l {
		if !errors.Is(err, http.ErrServerClosed) {
			log.Printf("Rex listener stopped: %v", err)
		}
		s.closeRex()
	} else if r := s.rexTail; r != nil && r.listener == l {
		r.listener = nil
		r.problem = err.Error()
		r.retry = time.Now().Add(30 * time.Second)
	}
}

func (s *Server) closeRexTailnet() {
	if r := s.rexTail; r != nil {
		r.cancel()
		if r.listener != nil {
			r.listener.Close()
		}
		s.rexTail = nil
	}
}

func (s *Server) closeRex() {
	s.closeRexTailnet()
	if s.rexListener != nil {
		s.rexListener.Close()
		s.rexListener = nil
	}
}
