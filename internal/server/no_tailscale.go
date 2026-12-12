//go:build !tailscale

package server

func newTail(*Server) network { return inactive("tailscale") }
