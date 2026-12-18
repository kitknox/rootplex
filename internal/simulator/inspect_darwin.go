package simulator

/*
#include "native_darwin.h"
*/
import "C"
import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
	"unsafe"
)

type element struct {
	Focused  bool      `json:"focused,omitempty"`
	ID       string    `json:"id"`
	Role     string    `json:"role"`
	Label    string    `json:"label"`
	X        int       `json:"x"`
	Y        int       `json:"y"`
	Width    int       `json:"width"`
	Height   int       `json:"height"`
	Children []element `json:"children,omitempty"`
}

func (r Request) selector() bool { return r.Flags["id"] != "" || r.Flags["label"] != "" }
func (b *bridge) matches(s screen, r Request) ([]element, error) {
	if b.duo() && (s.idNumber == 3) != b.inner.Load() {
		return nil, errors.New("accessibility requires the active display")
	}
	w, h := size(s)
	p := C.accessibilityTree(0, C.double(w), C.double(h))
	if p == nil {
		return nil, errors.New("frontmost accessibility tree unavailable or too large")
	}
	defer C.free(unsafe.Pointer(p))
	var root element
	if err := json.Unmarshal([]byte(C.GoString(p)), &root); err != nil {
		return nil, err
	}
	if !r.selector() {
		return []element{root}, nil
	}
	matches := []element{}
	var walk func(element)
	walk = func(e element) {
		if e.ID != "" && e.ID == r.Flags["id"] || e.Label != "" && e.Label == r.Flags["label"] {
			m := e
			m.Children = nil
			matches = append(matches, m)
		}
		for _, c := range e.Children {
			walk(c)
		}
	}
	walk(root)
	return matches, nil
}
func (b *bridge) inspect(s screen, r Request) error {
	list, err := b.matches(s, r)
	if err != nil {
		return err
	}
	if r.Action == "inspect" {
		return json.NewEncoder(os.Stdout).Encode(list[0])
	}
	return json.NewEncoder(os.Stdout).Encode(list)
}

func (b *bridge) wait(r Request) error {
	timeout, err := r.duration("for", 10*time.Second, 10*time.Minute)
	if err != nil {
		return err
	}
	deadline := time.Now().Add(timeout)
	var last screen
	var since time.Time
	for {
		err = nil
		if b.duo() {
			err = b.refresh()
		}
		s := b.screen()
		if err == nil && s.idNumber != 0 {
			if r.selector() {
				list, e := b.matches(s, r)
				err = e
				if err == nil && (len(list) == 0) == (r.Flags["gone"] == "true") {
					return nil
				}
			} else if s != last {
				last = s
				since = time.Now()
			} else if time.Since(since) >= 350*time.Millisecond {
				return nil
			}
		} else {
			last = screen{}
		}
		if time.Now().After(deadline) {
			return errors.Join(errors.New("simulator wait timed out"), err)
		}
		time.Sleep(min(time.Until(deadline), 120*time.Millisecond))
	}
}

func (b *bridge) displays(s screen, r Request) error {
	var panels []map[string]any
	for _, id := range []int{1, 3} {
		panel := C.inspectScreen(C.uint(id))
		if panel.idNumber == 0 {
			continue
		}
		w, h := size(panel)
		name := map[int]string{1: "outer", 3: "inner"}[id]
		selected := s.idNumber == panel.idNumber
		active := (id == 3) == b.inner.Load()
		if r.Flags["json"] == "true" {
			panels = append(panels, map[string]any{"id": id, "name": name, "width": w, "height": h, "selected": selected, "active": active, "orientation": panel.orientation})
		} else {
			fmt.Printf("%d %s %dx%d selected=%t active=%t\n", id, name, w, h, selected, active)
		}
	}
	if r.Flags["json"] == "true" {
		return json.NewEncoder(os.Stdout).Encode(panels)
	}
	return nil
}

func (b *bridge) screenshot(s screen, r Request) ([]byte, error) {
	w, h := size(s)
	x, y := 0, 0
	if crop, ok := r.Flags["crop"]; ok {
		var cw, ch int
		parts := strings.Split(crop, ",")
		if len(parts) != 4 {
			return nil, errors.New("expected --crop X,Y,W,H")
		}
		for i, v := range []*int{&x, &y, &cw, &ch} {
			n, err := strconv.Atoi(parts[i])
			if err != nil {
				return nil, err
			}
			*v = n
		}
		if x < 0 || y < 0 || cw <= 0 || ch <= 0 || x > w-cw || y > h-ch {
			return nil, errors.New("crop outside screenshot")
		}
		w, h = cw, ch
	}
	scale := 1.
	if r.Flags["points"] == "true" {
		panels, e := b.displayInfo()
		if e != nil {
			return nil, e
		}
		scale = 0
		for _, d := range panels {
			if d.DisplayID == int(s.idNumber) && d.PointScale > 0 {
				scale = 1 / d.PointScale
			}
		}
		if scale == 0 {
			return nil, errors.New("display point scale unavailable")
		}
	}
	if str, ok := r.Flags["scale"]; ok {
		factor, e := strconv.ParseFloat(str, 64)
		if e != nil || !(factor > 0 && factor <= 4) {
			return nil, errors.New("expected 0 < scale <= 4")
		}
		scale *= factor
	}
	ow, oh := max(1, int(math.Round(float64(w)*scale))), max(1, int(math.Round(float64(h)*scale)))
	if ow*oh > 64000000 {
		return nil, errors.New("output exceeds 64 megapixels")
	}
	var n C.size_t
	p := C.captureScreen(s, C.int(ow), C.int(oh), &n, C.int(x), C.int(y), C.int(w), C.int(h))
	if p == nil {
		return nil, errors.New("simulator framebuffer unavailable")
	}
	defer C.free(p)
	return C.GoBytes(p, C.int(n)), nil
}
