package server

type inactive string

func (n inactive) status() M {
	if n == "pairing" {
		return M{"state": "off"}
	}
	return M{"state": "disabled", "allow_tailnet_members": false}
}
func (n inactive) call(method string, args M) (M, error) {
	if method == "server.tailscale.disable" || method == "server.pairing.close" {
		return M{string(n): n.status()}, nil
	}
	return nil, unsupported(string(n) + " was not enabled at build time")
}
func (n inactive) close() {}
func (s *Server) startNetworks() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.networks["tailscale"] = newTail(s)
	s.networks["pairing"] = newPairing(s)
	if s.cfg.Tail != nil {
		defer delete(s.cfg.Tail, "auth_key")
		_, e := s.networks["tailscale"].call("server.tailscale.enable", s.cfg.Tail)
		return e
	}
	return nil
}
