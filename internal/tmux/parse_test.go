//go:build tmux

package tmux

import (
	"reflect"
	"testing"
)

func TestControlCommandGrammar(t *testing.T) {
	tests := []struct {
		line string
		want [][]string
	}{
		{" ; # empty", nil},
		{"#comment; kill-session -a", nil},
		{`send-keys -lt %0 "hello; world" '' \; '#abc' ; display -p "#{pane_id}\t#{version}" # ignored`,
			[][]string{{"send-keys", "-lt", "%0", "hello; world", "", ";", "#abc"}, {"display", "-p", "#{pane_id}\t#{version}"}}},
		{`send -t%3 "A\033\n\t\u2603\U0001F31F" 'B\033' hi\ there`,
			[][]string{{"send", "-t%3", "A\x1b\n\t☃🌟", "B\\033", "hi there"}}},
		{`capturep -peqJ -S- -t %1;refresh-client -C @1:100x37;refresh-client -B 'name:@*:#{window_layout}'`,
			[][]string{{"capturep", "-peqJ", "-S-", "-t", "%1"}, {"refresh-client", "-C", "@1:100x37"}, {"refresh-client", "-B", "name:@*:#{window_layout}"}}},
	}
	for _, tt := range tests {
		got, err := parseCommands(tt.line)
		if err != nil || !reflect.DeepEqual(got, tt.want) {
			t.Errorf("parseCommands(%q) = %#v, %v", tt.line, got, err)
		}
	}
	for _, bad := range []string{"send 'oops", "send \\", "send \\u111", "send \\U00110000", "send \x00"} {
		if _, err := parseCommands(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestCommandFlags(t *testing.T) {
	for _, argv := range [][]string{
		{"capturep", "-peqJ", "-S-", "-t", "%1"},
		{"capture-pane", "-p", "-eq", "-J", "-S", "-", "-t%1"},
	} {
		c, err := parseCommand(argv)
		if err != nil || c.name != "capture-pane" || !c.has('p') || !c.has('e') || !c.has('q') || !c.has('J') || c.get('S') != "-" || c.get('t') != "%1" {
			t.Errorf("parseCommand(%q) = %+v, %v", argv, c, err)
		}
	}
	c, err := parseCommand([]string{"neww", "-dt:0", "-e", "A=x", "-eB=y", "--", "/bin/sh", "-c", "echo hi"})
	if err != nil || c.get('t') != ":0" || len(c.flags['e']) != 2 || c.arg(1) != "-c" {
		t.Errorf("new-window flags = %+v, %v", c, err)
	}
	c, err = parseCommand([]string{"resizep", "-L", "-4", "-U2", "-t", "%0"})
	if err != nil || c.get('L') != "-4" || c.get('U') != "2" || c.get('t') != "%0" {
		t.Errorf("resize flags = %+v, %v", c, err)
	}
	for _, argv := range [][]string{{"does-not-exist"}, {"l"}, {"send", "-t"}, {"attach", "-%"}, {"clear-history", "%0"}, {"break-pane", "%0", "-t", "@2"}, {"move-window", "bogus"}} {
		if _, err := parseCommand(argv); err == nil {
			t.Errorf("accepted %q", argv)
		}
	}
}
