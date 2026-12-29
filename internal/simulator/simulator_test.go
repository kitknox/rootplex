package simulator

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
)

func TestSelect(t *testing.T) {
	d := []Device{{Name: "iPhone Duo", UDID: "A", Runtime: "27.3", State: "Booted", Type: "com.apple.CoreSimulator.SimDeviceType.iPhone-Duo"}, {Name: "iPhone Duo", UDID: "B", Runtime: "27.1", State: "Shutdown"}}
	for _, q := range []string{"", "iphone duo", "a"} {
		if got, err := Select(d, q, true); err != nil || got.UDID != "A" {
			t.Fatal(got, err)
		}
	}
	if _, err := Select(d, "B", false); err == nil {
		t.Fatal("input targeted a shutdown simulator")
	}
	d[1].State = "Booted"
	if _, err := Select(d, "", false); err == nil {
		t.Fatal("ambiguous device accepted")
	}
	if d[0].CheckDisplay("inner") != nil || d[1].CheckDisplay("inner") == nil {
		t.Fatal("display selection")
	}
}

func TestRunning(t *testing.T) {
	d := []Device{{Name: "iPhone", UDID: "A", State: "Booted"}, {Name: "iPhone", UDID: "B", State: "Shutdown"}, {Name: "iPad", UDID: "C", State: "Booting"}}
	for _, c := range []struct {
		query string
		all   bool
		want  string
		fails bool
	}{{"iphone", false, "A", false}, {"c", false, "C", false}, {"B", false, "", false}, {"", true, "AC", false}, {"", false, "", true}, {"missing", false, "", true}} {
		running, err := Running(d, c.query, c.all)
		var got string
		for _, r := range running {
			got += r.UDID
		}
		if got != c.want || (err != nil) != c.fails {
			t.Fatal(c, got, err)
		}
	}
	if got, err := Running(d[1:2], "", false); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
}

func TestFoldRange(t *testing.T) {
	for s, want := range map[string]string{"closed": "0", "partial": "90", "open": "180", "120.5": "120.5", "get": "get"} {
		if got, e := angle(s); e != nil || got != want {
			t.Fatal(s, got, e)
		}
	}
	for _, s := range []string{"-1", "181", "NaN", "Inf", ""} {
		if _, e := angle(s); e == nil {
			t.Fatal(s)
		}
	}
}

func TestFrameAndCoordinates(t *testing.T) {
	r := fit(80, 31, 10, 20, 100, 200)
	if r != (rectangle{25, 0, 30, 30}) {
		t.Fatal(r)
	}
	src := bytes.Repeat([]byte{123}, 6145)
	b := frame(r, src)
	if bytes.Count(b, []byte("m=1;")) != 2 || bytes.Count(b, []byte("m=0;")) != 1 {
		t.Fatal("kitty chunk boundaries")
	}
	var enc string
	for _, piece := range strings.Split(string(b), "\033_G")[1:] {
		_, data, _ := strings.Cut(piece, ";")
		data = strings.TrimSuffix(data, "\033\\")
		if len(data) > 4096 {
			t.Fatal("oversized chunk")
		}
		enc += data
	}
	decoded, err := base64.StdEncoding.DecodeString(enc)
	if err != nil || !bytes.Equal(decoded, src) {
		t.Fatal("frame payload")
	}
	for o, p := range map[int][2]float64{1: {.25, .5}, 2: {.75, .5}, 3: {.5, .75}, 4: {.5, .25}} {
		if x, y := nativePoint(o, .25, .5); x != p[0] || y != p[1] {
			t.Fatal(o, x, y)
		}
	}
}

func TestInput(t *testing.T) {
	ch := make(chan event, 5)
	events(strings.NewReader("\033[<0;123;45M\033[<32;135;46M\033[<0;135;46m\033[Ax"), ch)
	for _, want := range []event{{x: 123, y: 45}, {button: 32, x: 135, y: 46}, {x: 135, y: 46, up: true}, {key: "arrowA"}, {key: "x"}} {
		if got := <-ch; got != want {
			t.Fatal(got, want)
		}
	}
	for _, cols := range []int{40, 80} {
		bar := toolbar(true, cols)
		if toolbarKey(true, cols, strings.Index(bar, "Fold")) != "\x06" || toolbarKey(true, cols, strings.Index(bar, "Quit")) != "\x11" {
			t.Fatal(bar)
		}
	}
}

func TestSlider(t *testing.T) {
	for x, want := range map[int]int{-1: 0, 1: 0, 51: 90, 101: 180, 201: 180} {
		if got := sliderAngle(x, 101); got != want {
			t.Fatal(x, got)
		}
	}
}
