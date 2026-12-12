//go:build !tmux

package main

import (
	"context"
	"flag"
	"time"
)

func isFrontend(string) bool                                                    { return false }
func startFrontend([]string) bool                                               { return false }
func frontend(string, string, string, string, time.Duration, []string) error    { return nil }
func frontendFlags(*flag.FlagSet) func(context.Context, string) (func(), error) { return nil }
