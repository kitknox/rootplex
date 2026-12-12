//go:build !tailcat

package server

func newPairing(*Server) network { return inactive("pairing") }
