package server

import (
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
)

// A saved opt-in must never keep the main server from starting if Rex
// has since claimed its socket. A subsequent "on" retries the bind.
func (s *Server) restoreRex() {
	if s.cfg.RexSocket == "" {
		return
	}
	var enabled bool
	if err := s.readJSON("rex.json", &enabled); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("reading Rex mode: %v", err)
		}
		return
	}
	if enabled {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.rexEnabled = true
		if _, err := s.rexMode(M{"enabled": true}); err != nil {
			log.Print(err)
		}
	}
}

// Called under s.mu. Closing a listener leaves existing WebSockets intact.
func (s *Server) rexMode(args M) (M, error) {
	path := s.cfg.RexSocket
	if path == "" || s.httpd == nil || s.closing {
		return nil, unsupported("Rex mode is unavailable")
	}
	if enabled, set := args["enabled"].(bool); set {
		start := enabled && s.rexListener == nil
		if start {
			l, err := listenUnix(path, 0600)
			if err != nil {
				return nil, conflict(fmt.Sprintf("cannot listen on Rex socket %s: %v", path, err))
			}
			s.rexListener = l
		}
		if enabled != s.rexEnabled {
			if err := s.write("rex.json", enabled); err != nil {
				if enabled {
					s.closeRex()
				}
				return nil, err
			}
			s.rexEnabled = enabled
		}
		if !enabled {
			s.closeRex()
		} else if start {
			go s.serveRex(s.rexListener)
		}
	}
	return M{"enabled": s.rexEnabled, "active": s.rexListener != nil, "socket": path}, nil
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
	}
}

func (s *Server) closeRex() {
	if s.rexListener != nil {
		s.rexListener.Close()
		s.rexListener = nil
	}
}
