package simulator

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestGesturePlan(t *testing.T) {
	for _, tc := range []struct {
		action, args string
		fingers      int
		hold, travel time.Duration
	}{
		{"tap", "0 99", 1, 55 * time.Millisecond, 0},
		{"longpress", "15 20", 1, time.Second, 0},
		{"swipe", "0 0 99 99", 1, 0, 156 * time.Millisecond},
		{"drag", "10 20 40 50", 1, 500 * time.Millisecond, 500 * time.Millisecond},
		{"pinch", "50 50 10 30", 2, 0, 500 * time.Millisecond},
		{"twist", "50 50 10 -90", 2, 0, 500 * time.Millisecond},
		{"gesture", "[[[0,0],[4,8]],[[8,8],[0,2]],[[6,6],[2,9]]]", 3, 0, 500 * time.Millisecond},
	} {
		g, err := (Request{Action: tc.action, Args: strings.Fields(tc.args)}).plan(100, 100)
		if err != nil || len(g.frames[0]) != tc.fingers || g.hold != tc.hold || g.travel != tc.travel {
			t.Fatal(tc, err)
		}
		if tc.action == "swipe" && (g.frames[0][0] != (point{.005, .005}) || g.frames[len(g.frames)-1][0] != (point{.995, .995})) {
			t.Fatal(g.frames)
		}
	}
}
func TestGestureValidation(t *testing.T) {
	for _, r := range []Request{
		{Action: "gesture", Args: []string{"[]"}},
		{Action: "gesture", Args: []string{"[[[1,2]],[]]"}},
		{Action: "swipe", Args: []string{"0", "0", "100", "0"}},
		{Action: "pinch", Args: []string{"1", "1", "20", "4"}},
		{Action: "tap", Args: []string{"4", "2"}, Flags: map[string]string{"count": "0"}},
		{Action: "longpress", Args: []string{"4", "2"}, Flags: map[string]string{"duration": "-1s"}},
	} {
		if _, err := r.plan(100, 100); err == nil {
			t.Fatal(r)
		}
	}
}
func TestGestureRelease(t *testing.T) {
	g := gesture{frames: []touchFrame{{{.1, .1}}, {{.2, .2}}}, count: 1}
	var events []bool
	failure := errors.New("failed move")
	err := g.play(t.Context(), func(f touchFrame, up bool) error {
		events = append(events, up)
		if len(events) == 2 {
			return failure
		}
		return nil
	})
	if !errors.Is(err, failure) || !reflect.DeepEqual(events, []bool{false, false, true}) {
		t.Fatal(err, events)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	events = nil
	g.hold = time.Minute
	err = g.play(ctx, func(f touchFrame, up bool) error { events = append(events, up); cancel(); return nil })
	if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(events, []bool{false, true}) {
		t.Fatal(err, events)
	}
}
func TestKeyCleanup(t *testing.T) {
	keys, err := chord("cmd+shift+a")
	if err != nil {
		t.Fatal(err)
	}
	var sent []int
	failure := errors.New("key")
	err = sendChord(keys, func(code, dir int) error {
		if dir == 2 {
			code = -code
		}
		sent = append(sent, code)
		if code == 4 {
			return failure
		}
		return nil
	})
	if !errors.Is(err, failure) || !reflect.DeepEqual(sent, []int{227, 225, 4, -4, -225, -227}) {
		t.Fatal(sent, err)
	}
}
func TestCrashDeviceFilter(t *testing.T) {
	d := Device{UDID: "test"}
	if !d.ownsReport([]byte(`\/CoreSimulator\/Devices\/test\/data`)) || d.ownsReport([]byte("/CoreSimulator/Devices/test2/data")) {
		t.Fatal("wrong report")
	}
}

func TestRuntimeOrder(t *testing.T) {
	if compareRuntime("27.10", "27.9") <= 0 || compareRuntime("27.1.3", "27.1") <= 0 || compareRuntime("18.0", "18") != 0 {
		t.Fatal("runtime order")
	}
}

func TestGestureTiming(t *testing.T) {
	g, err := (Request{Action: "drag", Args: []string{"1", "2", "3", "4"}, Flags: map[string]string{"hold": "20ms", "duration": "25ms"}}).plan(100, 100)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err = g.play(t.Context(), func(f touchFrame, up bool) error {
		if f[0] != g.frames[0][0] && time.Since(start) < 20*time.Millisecond {
			t.Fatal("moved before hold")
		}
		if up && time.Since(start) < 45*time.Millisecond {
			t.Fatal("released early")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
