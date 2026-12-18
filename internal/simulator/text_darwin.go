//go:build cgo

package simulator

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"time"
)

func (b *bridge) textInput(r Request) error {
	key := func(name string) error {
		keys, err := chord(name)
		if err != nil {
			return err
		}
		return sendChord(keys, b.keyEvent)
	}
	switch r.Action {
	case "key":
		if b.guestInput() && (strings.EqualFold(r.Args[0], "cmd+v") || strings.EqualFold(r.Args[0], "command+v")) {
			return b.pasteGesture()
		}
		return key(r.Args[0])
	case "clear":
		if err := key("cmd+a"); err != nil {
			return err
		}
		return key("delete")
	case "type":
		if !strings.ContainsFunc(r.Args[0], func(c rune) bool { code, _ := usage(string(c)); return code == 0 }) {
			return b.typeText(r.Args[0])
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	args := []string{"simctl", "pbcopy", b.UDID}
	if b.guestInput() {
		args = []string{"devicectl", "device", "pasteboard", "copy", "-d", b.UDID, "-q"}
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/xcrun", args...)
	cmd.Stdin = strings.NewReader(r.Args[0])
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return err
	}
	if b.guestInput() {
		return b.pasteGesture()
	}
	return key("cmd+v")
}

// iOS 27 can ignore synthetic Cmd+V. Use the system three-finger spread,
// leaving the selection and insertion point under UIKit's control.
func (b *bridge) pasteGesture() error {
	if b.duo() {
		if err := b.refresh(); err != nil {
			return err
		}
	}
	s := b.screen()
	if s.idNumber == 0 {
		return errors.New("no active display")
	}
	roots, err := b.matches(s, Request{})
	if err != nil {
		return err
	}
	field, ok := roots[0].focusedInput()
	if !ok {
		return errors.New("paste requires a focused accessible text field")
	}
	w, h := size(s)
	radius := float64(min(w, h)) * .32
	// Start near the field and keep the triangle within the screen edges.
	center := point{float64(field.X + field.Width/2), float64(field.Y + field.Height/2)}
	center.x = max(radius+1, min(float64(w)-radius-1, center.x))
	center.y = max(radius*1.22+1, min(float64(h)-radius-1, center.y))
	paths := make([][][]float64, 3)
	for i, offset := range []point{{-1, .78}, {1, .78}, {0, -1.22}} {
		for _, scale := range []float64{.115, 1} {
			paths[i] = append(paths[i], []float64{center.x + offset.x*radius*scale, center.y + offset.y*radius*scale})
		}
	}
	g, err := (gesture{travel: 300 * time.Millisecond, count: 1}).interpolate(w, h, paths)
	if err != nil {
		return err
	}
	return b.play(s, g)
}
func (e element) focusedInput() (element, bool) {
	if e.Focused && (e.Role == "AXTextField" || e.Role == "AXTextArea" || e.Role == "AXComboBox" || e.Role == "AXSearchField") {
		return e, true
	}
	for _, c := range e.Children {
		if field, ok := c.focusedInput(); ok {
			return field, true
		}
	}
	return element{}, false
}
