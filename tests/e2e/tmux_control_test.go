//go:build integration && tmux

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Exercise actual stream framing. A command's lines must be contiguous,
// regardless of concurrent output or downstream view changes.
type controlStream struct {
	*testing.T
	cmd     *exec.Cmd
	in      io.WriteCloser
	out     *bufio.Reader
	err     bytes.Buffer
	pending []string
	seq     int
}

func openControl(t *testing.T, cmd *exec.Cmd, dcs bool) *controlStream {
	t.Helper()
	in, err := cmd.StdinPipe()
	check(t, err)
	out, err := cmd.StdoutPipe()
	check(t, err)
	c := &controlStream{T: t, cmd: cmd, in: in, out: bufio.NewReader(out)}
	cmd.Stderr = &c.err
	check(t, cmd.Start())
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			in.Close()
			cmd.Process.Kill()
			cmd.Wait()
		}
		if t.Failed() {
			t.Logf("control stderr: %s, pending: %q", c.err.String(), c.pending)
		}
	})
	if dcs {
		prefix := make([]byte, len("\x1bP1000p"))
		_, err = io.ReadFull(c.out, prefix)
		check(t, err)
		if string(prefix) != "\x1bP1000p" {
			t.Fatalf("DCS start %q", prefix)
		}
	}
	c.reply(false)
	c.event("%session-changed $0 work")
	return c
}

func (c *controlStream) line() string {
	c.Helper()
	s, err := c.out.ReadString('\n')
	check(c.T, err)
	return strings.TrimSuffix(strings.TrimSuffix(s, "\n"), "\r")
}
func (c *controlStream) event(prefix string) string {
	c.Helper()
	for i, line := range c.pending {
		if strings.HasPrefix(line, prefix) {
			c.pending = append(c.pending[:i], c.pending[i+1:]...)
			return line
		}
	}
	for {
		line := c.line()
		if strings.HasPrefix(line, prefix) {
			return line
		}
		if strings.HasPrefix(line, "%begin ") {
			c.Fatalf("unexpected response %q before event %q", line, prefix)
		}
		c.pending = append(c.pending, line)
	}
}

func (c *controlStream) send(line string) {
	c.Helper()
	_, err := io.WriteString(c.in, line+"\n")
	check(c.T, err)
}
func (c *controlStream) reply(fail bool) []string {
	c.Helper()
	begin := c.event("%begin ")
	var stamp int64
	var flags, seq int
	if _, err := fmt.Sscanf(begin, "%%begin %d %d %d", &stamp, &seq, &flags); err != nil || stamp == 0 || seq != c.seq+1 || flags != min(c.seq, 1) {
		c.Fatalf("bad guard %q after %d", begin, c.seq)
	}
	c.seq = seq
	tag := strings.TrimPrefix(begin, "%begin ")
	var result []string
	for {
		line := c.line()
		if line == "%end "+tag || line == "%error "+tag {
			if strings.HasPrefix(line, "%error") != fail {
				c.Fatalf("unexpected %s: %q", line, result)
			}
			return result
		}
		if strings.HasPrefix(line, "%output ") || strings.HasPrefix(line, "%extended-output ") || strings.HasPrefix(line, "%begin ") {
			c.Fatalf("interleaved command data %q", line)
		}
		result = append(result, line)
	}
}
func (c *controlStream) query(cmd string) string {
	c.Helper()
	c.send(cmd)
	return strings.Join(c.reply(false), "\n")
}
func (c *controlStream) close(dcs, wait bool) {
	c.Helper()
	c.query("detach-client")
	c.event("%exit")
	if wait {
		c.send("")
	}
	c.in.Close()
	tail, err := io.ReadAll(c.out)
	check(c.T, err)
	want := ""
	if dcs {
		want = "\x1b\\"
	}
	if string(tail) != want {
		c.Fatalf("unexpected control terminator %q", tail)
	}
	check(c.T, c.cmd.Wait())
}

func TestTmuxViewer(t *testing.T) {
	f := setup(t)
	sid, wid, bid, _ := f.makeSession("work")
	pane := func(method string, args obj) obj {
		return f.call(term+"."+method, obj{"session_id": sid, "block_id": bid, "args": args})
	}
	pane("resize", obj{"columns": 117, "rows": 39})
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	c := openControl(t, f.cmd(ctx, "-S", f.socket, "tmux", "-CC", "attach", "-t", "work"), true)
	if v := c.query("display-message -p '#{version}'"); v != "3.4" {
		t.Fatal(v)
	}
	if v := c.query("list-windows -F '#{window_layout}'"); len(v) < 6 || v[4] != ',' || !strings.Contains(v, "{") {
		t.Fatal(v)
	}
	c.query("refresh-client -f pause-after=200,new-layouts")
	if size := pane("size", obj{}); size["columns"] != float64(117) || size["rows"] != float64(39) {
		t.Fatalf("attach reflowed pane: %v", size)
	}
	c.query("refresh-client -C 101x32")
	line := c.query("list-windows -F '#{session_id} #{window_id} #{window_active} #{window_index} #{window_zoomed_flag} #{pane_id} #{window_width} #{window_height} #{window_layout} #{window_visible_layout} #{window_name}'")
	fields := strings.Fields(line)
	if len(fields) < 10 || strings.Join(fields[:5], " ") != "$0 @0 1 0 0" || fields[6] != "101" || fields[7] != "32" || fields[8] != fields[9] {
		t.Fatal(line)
	}
	var layout struct {
		V int
		L struct {
			W, H int
			C    []struct {
				Index int    `json:"i"`
				I     string `json:"I"`
			}
		}
	}
	check(t, json.Unmarshal([]byte(fields[8]), &layout))
	if layout.V != 2 || layout.L.W != 101 || layout.L.H != 32 || len(layout.L.C) != 2 || layout.L.C[0].I != "%0" || layout.L.C[1].I != "%1" {
		t.Fatal(line)
	}
	c.query("refresh-client -B 'layout:@*:#{window_layout} #{window_visible_layout} #{window_raw_flags} #{P:#{?@rootshell-minimized,#{pane_id} ,}}'")
	c.event("%subscription-changed layout $0 @0 0 - : " + fields[8])
	c.query("refresh-client -B 'title:@*:#{?automatic-rename,#{pane_title},#{window_name}}'")
	c.event("%subscription-changed title $0 @0 0 - : ")
	f.call("session.set_window_label", obj{"session_id": sid, "window_id": wid, "label": "new title"})
	c.event("%window-renamed @0 new title")
	c.event("%subscription-changed title $0 @0 0 - : new title")
	c.query("refresh-client -C @0:121x35")
	c.event("%layout-change @0 {\"V\":2,\"L\":{\"t\":\"h\",\"w\":121,")
	c.send("send-keys -t %0 -l 'marker' ; send-keys -t %0 Enter")
	c.reply(false)
	c.reply(false)
	var data string
	for !strings.Contains(data, "marker\\015\\012") {
		output := c.event("%extended-output %0 ")
		_, payload, ok := strings.Cut(output, " : ")
		if !ok {
			t.Fatal(output)
		}
		data += payload
	}
	state := []string{"pane_id", "cursor_x", "cursor_y", "cursor_flag", "cursor_shape", "cursor_blinking", "alternate_on", "alternate_saved_x", "alternate_saved_y", "insert_flag", "wrap_flag", "keypad_flag", "keypad_cursor_flag", "origin_flag", "mouse_all_flag", "mouse_any_flag", "mouse_button_flag", "mouse_standard_flag", "mouse_utf8_flag", "mouse_sgr_flag", "pane_private_modes", "bracketed_paste", "scroll_region_upper", "scroll_region_lower", "pane_tabs"}
	template := "#{" + strings.Join(state, "};#{") + "}"
	c.send("capture-pane -p -e -J -q -S -10000 -E -1 -t %0 ; capture-pane -p -e -J -q -t %0 ; capture-pane -p -e -J -a -q -S -10000 -E -1 -t %0 ; capture-pane -p -e -J -a -q -t %0 ; display-message -p -t %0 '#{pane_width} #{pane_height} " + template + "'")
	if history := c.reply(false); len(history) != 0 {
		t.Fatal(history)
	}
	if screen := c.reply(false); !strings.Contains(strings.Join(screen, "\n"), "marker") {
		t.Fatal(screen)
	}
	for range 2 {
		if saved := c.reply(false); len(saved) != 0 {
			t.Fatal(saved)
		}
	}
	if info := c.reply(false); len(info) != 1 || !strings.HasPrefix(info[0], "60 35 %0;") || len(strings.Split(info[0], ";")) != len(state) {
		t.Fatal(info)
	}
	if panes := c.query("list-panes -s -t $0 -F '" + template + "'"); !strings.Contains(panes, "\n%1;") {
		t.Fatal(panes)
	}
	c.query("refresh-client -A '%0:pause'")
	c.event("%pause %0")
	c.query("refresh-client -A '%0:continue'")
	c.event("%continue %0")
	c.send("phony-command")
	c.reply(true)
	if v := c.query("show-window-options -g aggressive-resize"); v != "aggressive-resize off" {
		t.Fatal(v)
	}
	if v := c.query("show-options -v -s default-terminal"); v != "tmux-256color" {
		t.Fatal(v)
	}
	c.query("refresh-client -f wait-exit")
	c.close(true, true)
}

// The listener and backend run in separate processes. Every mutation must
// be visible through the backend API, including after detaching a client.
func TestTmuxProxy(t *testing.T) {
	exe := os.Getenv("ROOTPLEX_TEST_TMUX")
	if exe == "" {
		var err error
		exe, err = exec.LookPath("tmux")
		if err != nil {
			t.Skip("install tmux or set ROOTPLEX_TEST_TMUX")
		}
	}
	exe, err := filepath.Abs(exe)
	check(t, err)
	f := setup(t)
	sid, wid, _, _ := f.makeSession("work")
	front := filepath.Join(f.dir, "front")
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	listener := f.cmd(ctx, "-S", f.socket, "tmux", "serve", "--socket", front)
	listener.Stderr = os.Stderr
	check(t, listener.Start())
	defer func() { listener.Process.Signal(os.Interrupt); check(t, listener.Wait()) }()
	for deadline := time.Now().Add(5 * time.Second); ; {
		if conn, err := net.DialTimeout("unix", front, 100*time.Millisecond); err == nil {
			conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("proxy did not listen")
		}
		time.Sleep(20 * time.Millisecond)
	}
	stat, err := os.Stat(front)
	check(t, err)
	if stat.Mode().Perm() != 0600 {
		t.Fatal(stat.Mode())
	}
	native := func(args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, exe, append([]string{"-N", "-S", front}, args...)...)
		cmd.Dir, cmd.Env = f.dir, listener.Env
		return cmd
	}
	first := openControl(t, native("-C", "attach", "-t", "work"), false)
	second := openControl(t, native("-C", "attach", "-r", "-t", "work"), false)
	first.event("%client-session-changed ")
	if n := first.query("display-message -p '#{session_attached}'"); n != "2" {
		t.Fatal(n)
	}
	second.send("kill-session -t work")
	second.reply(true)
	second.close(false, false)
	first.event("%client-detached ")
	if b, err := native("rename-window", "-t", "@0", "renamed").CombinedOutput(); err != nil {
		t.Fatalf("rename: %v: %s", err, b)
	}
	first.event("%window-renamed @0 renamed")
	view := f.call("session.view", obj{"session_id": sid})
	window := view["windows"].([]any)[0].(obj)
	if window["window_id"] != wid || window["label"] != "renamed" {
		t.Fatal(window)
	}
	first.query("set-buffer -b example hello")
	first.event("%paste-buffer-changed example")
	if b, err := native("show-buffer", "-b", "example").CombinedOutput(); err != nil || string(b) != "hello" {
		t.Fatalf("show-buffer: %v: %q", err, b)
	}
	first.query("delete-buffer -b example")
	first.event("%paste-buffer-deleted example")
	first.query("send-keys -t %0 -l 'abc'")
	first.event("%output %0 abc")
	first.query("send-keys -t %0 -H e7 95")
	first.query("send-keys -t %0 -H 8c")
	first.event("%output %0 界")
	name := first.query("display-message -p '#{client_name}'")
	if name == "" {
		t.Fatal("missing control client identity")
	}
	f.makeSession("other")
	first.event("%sessions-changed")
	if b, err := native("switch-client", "-c", name, "-t", "other").CombinedOutput(); err != nil {
		t.Fatalf("switch-client: %v: %s", err, b)
	}
	first.event("%session-changed $1 other")
	first.query("switch-client -t =work")
	first.event("%session-changed $0 work")
	f.call("session.set_label", obj{"session_id": sid, "label": "changed"})
	first.event("%session-renamed $0 changed")
	first.close(false, false)
	if b, err := native("capture-pane", "-p", "-t", "%0").CombinedOutput(); err != nil || !bytes.Contains(b, []byte("abc")) {
		t.Fatalf("capture: %v: %q", err, b)
	}
}
