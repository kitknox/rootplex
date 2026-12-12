//go:build tmux

package tmux

import (
	"strings"
	"testing"
	"time"
)

func testController(out *strings.Builder) *controller {
	b := commandBridge()
	b.client = &Client{}
	b.gateway = &Gateway{}
	b.options = map[string]string{}
	return &controller{bridge: b, out: out, last: b.current}
}

func TestControlFlowEvents(t *testing.T) {
	var out strings.Builder
	c := testController(&out)
	if err := c.batch([][]string{{"refresh-client", "-A", "%1:continue %0:pause %0:pause %1:pause",
		"-A", "%0:off %0:continue %1:on %99:pause"}}, 1); err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitN(out.String(), "\n", 3)
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "%begin ") ||
		lines[1] != "%end "+strings.TrimPrefix(lines[0], "%begin ") ||
		lines[2] != "%pause %0\n%pause %1\n%continue %0\n" {
		t.Fatalf("unexpected guards or flow events in %q", out.String())
	}
	out.Reset()
	for id := range 2 {
		if err := c.writePaneOutput(id, []byte("hidden"), 0); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.execute([]string{"refresh", "-A", "%0:on", "-A", "%1:continue"}); err != nil {
		t.Fatal(err)
	}
	if err := c.flushFlowEvents(); err != nil {
		t.Fatal(err)
	}
	if err := c.writePaneOutput(0, []byte("x\\\r\n\x00\x1bπ"), 7*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if err := c.writePaneOutput(1, []byte("ok"), 0); err != nil {
		t.Fatal(err)
	}
	if got, want := out.String(), "%continue %1\n%output %0 x\\134\\015\\012\\000\\033π\n%output %1 ok\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestControlPauseAfter(t *testing.T) {
	var out strings.Builder
	c := testController(&out)
	set := func(flags string) {
		t.Helper()
		if err := c.setClientFlags([]string{flags}); err != nil {
			t.Fatal(err)
		}
	}
	write := func(age time.Duration, want string) {
		t.Helper()
		out.Reset()
		if err := c.writePaneOutput(0, []byte("x"), age); err != nil {
			t.Fatal(err)
		}
		if got := out.String(); got != want {
			t.Fatalf("age %s produced %q, want %q", age, got, want)
		}
	}
	set("pause-after=2")
	write(1999*time.Millisecond, "%extended-output %0 1999 : x\n")
	write(2*time.Second, "%pause %0\n")
	write(3*time.Second, "")
	set("no-output")
	write(0, "")
	set("!no-output,pause-after=0")
	write(999*time.Microsecond, "%extended-output %0 0 : x\n")
	write(time.Millisecond, "%pause %0\n")
	set("no-output,!no-output,!pause-after")
	write(0, "%output %0 x\n")
	if err := c.writePaneOutput(0, []byte("x"), 5*time.Minute); err == nil {
		t.Fatal("accepted excessively old output")
	}
}

func TestControlPendingOutputEscaping(t *testing.T) {
	data := []byte("\x1b]2;π\\\x7f\xcf")
	if got, want := escapeOutput(data, true), "\\033]2;\\317\\200\\134\\177\\317"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestControlSubscriptionReplacement(t *testing.T) {
	var out strings.Builder
	c := testController(&out)
	for range 2 {
		out.Reset()
		if err := c.batch([][]string{{"ref", "-B", "label:@*:#{window_name}"}}, 1); err != nil {
			t.Fatal(err)
		}
		if err := c.checkSubscriptions(); err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(out.String(), "%subscription-changed label $0 @0 0 - : one\n%subscription-changed label $0 @1 1 - : two\n") ||
			strings.Count(out.String(), "%subscription-changed") != 2 {
			t.Fatalf("expected one initial value per window, got %q", out.String())
		}
	}
	out.Reset()
	if err := c.batch([][]string{{"refresh", "-B", "label"}}, 1); err != nil {
		t.Fatal(err)
	}
	c.current.Active.Name = "renamed"
	if err := c.checkSubscriptions(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "%subscription-changed") {
		t.Fatalf("subscription remained after removal: %q", out.String())
	}
}

func TestControlInvalidBatchGuard(t *testing.T) {
	for _, flags := range []int{0, 1} {
		var out strings.Builder
		c := testController(&out)
		err := c.batch([][]string{{"refresh", "-A", "%0:pause"}, {"missing-command"}}, flags)
		if (err != nil) != (flags == 0) || len(c.outputFlags) != 0 ||
			strings.Count(out.String(), "%begin ") != 1 || !strings.Contains(out.String(), "%error ") {
			t.Fatalf("flags=%d, error=%v, pane flags=%v, reply=%q", flags, err, c.outputFlags, out.String())
		}
	}
}
