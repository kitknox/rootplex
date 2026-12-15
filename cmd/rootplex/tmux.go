//go:build tmux

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/kitknox/rootplex/internal/cli"
	"github.com/kitknox/rootplex/internal/tmux"
)

func isFrontend(arg string) bool { return arg == "tmux" }
func startFrontend(args []string) bool {
	return len(args) == 0 || args[0] != "serve" && args[0] != "--help" && args[0] != "-h"
}

func frontendFlags(flags *flag.FlagSet) func(context.Context, string) (func(), error) {
	path := flags.String("tmux-socket", "", "also accept tmux clients at this private Unix socket")
	return func(ctx context.Context, endpoint string) (func(), error) {
		if *path == "" {
			return nil, nil
		}
		gateway := &tmux.Gateway{Endpoint: endpoint, Timeout: 10 * time.Second}
		return gateway.Listen(ctx, *path)
	}
}

func frontend(endpoint, label, account, base string, timeout time.Duration, args []string) error {
	gateway := &tmux.Gateway{Endpoint: endpoint, Label: label, Account: account, Timeout: timeout}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	defer cancel()
	if len(args) > 0 {
		switch args[0] {
		case "--help", "-h":
			return cli.Help([]string{"tmux"})
		case "serve":
			fs := flag.NewFlagSet("rootplex tmux serve", flag.ContinueOnError)
			path := fs.String("socket", filepath.Join(base, "tmux.sock"), "private Unix socket path")
			if err := fs.Parse(args[1:]); err != nil {
				return err
			}
			if fs.NArg() != 0 {
				return errors.New("expected tmux serve [--socket PATH]")
			}
			closeListener, err := gateway.Listen(ctx, *path)
			if err != nil {
				return err
			}
			defer closeListener()
			fmt.Fprintln(os.Stderr, "Listening for tmux clients on", *path)
			<-ctx.Done()
			return nil
		}
	}
	return gateway.Run(ctx, args)
}
