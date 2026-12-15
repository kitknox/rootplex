package tui

import (
	"bytes"
	"strings"
	"testing"

	"github.com/kitknox/rootplex/internal/wire"
)

func TestChannelMessagesAcrossReads(t *testing.T) {
	// A look-alike with another nonce must reach the terminal unchanged.
	fake := wire.APCPrefix + "51;{}\x1b\\"
	resize := wire.APCPrefix + "52;{\"type\":\"resize\"}\x1b\\"
	input := []byte("héllo" + fake + "界" + resize + resize + "more")
	for split := 0; split <= len(input); split++ {
		parser := newParser(52)
		var output bytes.Buffer
		var order []int
		for _, part := range [][]byte{input[:split], input[split:]} {
			err := parser.feed(part, func(p []byte) error { _, err := output.Write(p); return err }, func(m M) error {
				if m["type"] != "resize" {
					t.Fatal("unexpected message", m)
				}
				order = append(order, output.Len())
				return nil
			})
			if err != nil {
				t.Fatal(split, err)
			}
		}
		prefix := "héllo" + fake + "界"
		if len(order) != 2 || order[0] != len(prefix) || order[1] != len(prefix) || output.String() != prefix+"more" || len(parser.pending) != 0 {
			t.Fatalf("split %d, offsets %v, output %q", split, order, output.String())
		}
	}
}

func TestReadOnlyControls(t *testing.T) {
	u := ui{readOnly: true}
	for _, key := range []string{"%", "x", "c", "&", "1", "o", "\x1b[D", "]"} {
		if err := u.command(key); err == nil || !strings.Contains(err.Error(), "read-only") {
			t.Errorf("command %q was not blocked", key)
		}
	}
	if err := u.command("d"); err != errDetach {
		t.Fatal("detach unavailable")
	}
	if err := u.handle(Input{Data: []byte("ignored")}); err != nil {
		t.Fatal(err)
	}
}

func TestCopyStripsSGR(t *testing.T) {
	if s := plainLine("\x1b[1;38;2;20;10;30mhello 界\x1b[0m   "); s != "hello 界" {
		t.Fatal(s)
	}
}
