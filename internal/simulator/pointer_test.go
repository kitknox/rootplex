package simulator

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestPointerModifiers(t *testing.T) {
	for _, bad := range []string{"", "shift+", "cmd+command", "a", "option+alt"} {
		r := Request{Action: "hover", Flags: map[string]string{"modifiers": bad}}
		if err := r.playPointer(t.Context(), gesture{}, func(string) error { t.Fatal("sent invalid modifiers"); return nil }); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if (Request{Action: "drag"}).pointerInput() {
		t.Fatal("touch drag became pointer input")
	}
	r := Request{Action: "drag", Args: []string{"0", "0", "10", "20"}, Flags: map[string]string{"modifiers": "Shift+cmd"}}
	if !r.pointerInput() {
		t.Fatal("modified drag must use the pointer")
	}
	g, err := r.plan(100, 100)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var events []string
	err = r.playPointer(ctx, g, func(line string) error {
		events = append(events, line)
		if line == "pointer 0.00500000 0.00500000 1" {
			cancel()
		}
		return nil
	})
	start := []string{"pointer-start 2", "key 225 1", "key 227 1"}
	end := []string{"pointer 0.00500000 0.00500000 1", "pointer 0.00500000 0.00500000 0", "key 227 0", "key 225 0"}
	if !errors.Is(err, context.Canceled) || len(events) < 7 ||
		!reflect.DeepEqual(events[:3], start) || !reflect.DeepEqual(events[len(events)-4:], end) {
		t.Fatal(err, events)
	}
}

func TestShiftHover(t *testing.T) {
	r := Request{Action: "hover", Args: []string{"4", "9"}, Flags: map[string]string{"modifiers": "shift", "duration": "1ms"}}
	g, err := r.plan(10, 20)
	if err != nil || g.hold != time.Millisecond || g.travel != 0 {
		t.Fatal(g, err)
	}
	var events []string
	err = r.playPointer(t.Context(), g, func(line string) error { events = append(events, line); return nil })
	if err != nil || len(events) < 4 || events[0] != "pointer-start 1" || events[1] != "key 225 1" || events[len(events)-1] != "key 225 0" {
		t.Fatal(err, events)
	}
	for _, event := range events[2 : len(events)-1] {
		if event != "pointer 0.45000000 0.47500000 0" {
			t.Fatal(event)
		}
	}
}
