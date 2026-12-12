//go:build tmux

package tmux

import (
	"context"
	"reflect"
	"testing"
)

func TestClientTargetsAndDetachment(t *testing.T) {
	g := &Gateway{}
	base := commandBridge()
	base.gateway, base.client, base.current = g, &Client{}, nil
	attach := func(session, pid int, tty string) *bridge {
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		b := &bridge{gateway: g, state: &g.state, sessions: base.sessions, current: base.sessions[session],
			client: &Client{PID: pid, TTYName: tty, Control: true}, ctx: ctx, cancel: cancel, control: true}
		b.register()
		return b
	}
	keep := attach(0, 3, "/dev/ttys003")
	extra := attach(0, 4, "")
	other := attach(1, 5, "")
	if got := base.selectedClientSession(""); got != "s2" {
		t.Fatal("missed most recent attachment", got)
	}
	keep.touch()
	if got := base.selectedClientSession(""); got != "s1" {
		t.Fatal("missed recent activity", got)
	}
	base.client.Host = M{"session_id": "s1", "block_id": "third"}
	if got := base.selectedClientSession(""); got != "s2" {
		t.Fatal("current pane should take priority over inherited session", got)
	}
	if _, err := base.execute([]string{"attach", "-d", "-t", "=workshop"}); err == nil {
		t.Fatal("allowed recursive attachment")
	}
	for _, name := range []string{"missing", "", ":"} {
		if _, err := base.execute([]string{"detach-client", "-a", "-t", name}); err == nil {
			t.Errorf("detached with invalid target %q", name)
		}
	}
	other.readOnly = true
	for _, args := range [][]string{{"-s", "=work"}, {"-t", "ttys003"}, {"-a"}} {
		if _, err := other.execute(append([]string{"detach-client"}, args...)); err == nil {
			t.Errorf("allowed read-only detachment of another client %v", args)
		}
	}
	if keep.ctx.Err() != nil || extra.ctx.Err() != nil || other.ctx.Err() != nil || other.detached {
		t.Fatal("failed command disconnected a client")
	}
	other.readOnly = false
	if _, err := other.execute([]string{"detach-client", "-a", "-t", "ttys003:"}); err != nil {
		t.Fatal(err)
	}
	if keep.ctx.Err() != nil || extra.ctx.Err() == nil || !other.detached {
		t.Fatal("detach -a did not preserve exactly the named client")
	}
	other.unregister()
	extra.unregister()
	newPeer := attach(1, 6, "")
	if _, err := base.execute([]string{"detach-client", "-s", "=work"}); err != nil {
		t.Fatal(err)
	}
	if keep.ctx.Err() == nil || newPeer.ctx.Err() != nil {
		t.Fatal("detach -s did not respect session boundaries")
	}
}

func TestNativeCommandBatch(t *testing.T) {
	argv := []string{";", "display", "-p", "one;", "display", "-p", "two\\;", ";", "display", "-p", ""}
	want := [][]string{{"display", "-p", "one"}, {"display", "-p", "two;"}, {"display", "-p", ""}}
	got := splitArgs(argv)
	if !reflect.DeepEqual(got, want) || validateBatch(got) != nil {
		t.Fatalf("split %q into %q", argv, got)
	}
	if validateBatch(append(got, []string{"unknown-command"})) == nil {
		t.Fatal("accepted invalid trailing command")
	}
}
