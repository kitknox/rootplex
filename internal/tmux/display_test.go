//go:build tmux

package tmux

import (
	"strings"
	"testing"
)

func TestListingText(t *testing.T) {
	for _, name := range []string{"café 文", "work\x1b[2K\r\u009b\u009d\x07\x7f"} {
		b := commandBridge()
		b.gateway = &Gateway{}
		b.current.Name = name
		b.current.Active.Name = name
		b.current.Active.Active.Fields["pane_title"] = name
		if got := format("#T\t#{q:pane_title}", b.current, nil, nil); strings.ContainsAny(got, "\x1b\r\u009b\u009d\x07\x7f") {
			t.Errorf("unsafe formatted title %q", got)
		}
		for _, cmd := range [][]string{{"list-sessions"}, {"list-windows"}, {"list-panes", "-F", "#{window_name}\t#{q:window_name}"}} {
			out, err := b.execute(cmd)
			if err != nil || strings.ContainsAny(out, "\x1b\r\u009b\u009d\x07\x7f") || !strings.HasSuffix(out, "\n") {
				t.Errorf("%v: %q (%v)", cmd, out, err)
			}
			if name == "café 文" && !strings.Contains(out, name) || cmd[0] == "list-panes" && !strings.Contains(out, "\t") {
				t.Errorf("changed ordinary formatting %v: %q", cmd, out)
			}
		}
		if got := controlText(name); strings.ContainsAny(got, "\x1b\r\u009b\u009d\x07\x7f") {
			t.Errorf("unsafe control notification %q", got)
		}
	}
}
