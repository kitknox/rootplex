package simulator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

type point struct{ x, y float64 }
type touchFrame []point
type gesture struct {
	frames       []touchFrame
	hold, travel time.Duration
	count        int
}

func (r Request) plan(w, h int) (gesture, error) {
	g := gesture{}
	var err error
	g.count, err = r.count()
	if err != nil {
		return g, err
	}
	var paths [][][]float64
	var v [4]float64
	if r.Action == "gesture" {
		if len(r.Args) != 1 || len(r.Args[0]) > 1<<20 || strings.Contains(r.Args[0], "null") || json.Unmarshal([]byte(r.Args[0]), &paths) != nil || len(paths) < 1 || len(paths) > 5 {
			return g, errors.New("expected JSON with 1–5 touch paths")
		}
	} else {
		expected := 4
		switch r.Action {
		case "pointer", "hover", "click", "tap", "longpress":
			expected = 2
		}
		if len(r.Args) != expected {
			return g, fmt.Errorf("expected %d gesture arguments", expected)
		}
		for i, s := range r.Args {
			n, e := strconv.Atoi(s)
			if e != nil {
				return g, errors.New("expected integer gesture coordinates")
			}
			v[i] = float64(n)
		}
		paths = [][][]float64{{{v[0], v[1]}}}
	}
	duration := 500 * time.Millisecond
	var hold time.Duration
	switch r.Action {
	case "pointer":
		duration = 0
	case "tap", "longpress", "click", "hover":
		duration = 0
		hold = 55 * time.Millisecond
		if r.Action == "longpress" || r.Action == "hover" {
			hold, err = r.duration("duration", time.Second, time.Minute)
		}
	case "drag", "swipe":
		paths[0] = append(paths[0], []float64{v[2], v[3]})
		if r.Action == "drag" {
			hold = 500 * time.Millisecond
		} else {
			duration = 156 * time.Millisecond
		}
	case "pinch", "twist":
		if v[2] <= 0 || r.Action == "pinch" && v[3] <= 0 || r.Action == "twist" && math.Abs(v[3]) > 1080 {
			return g, errors.New("use positive radii and at most three turns")
		}
		paths = make([][][]float64, 2)
		steps := 1
		if r.Action == "twist" {
			steps = max(2, int(math.Ceil(math.Abs(v[3])/4)))
		}
		for i := 0; i <= steps; i++ {
			t := float64(i) / float64(steps)
			radius, angle := v[2], 0.0
			if r.Action == "pinch" {
				radius += (v[3] - radius) * t
			} else {
				angle = t * v[3] * math.Pi / 180
			}
			for j, sign := range []float64{-1, 1} {
				paths[j] = append(paths[j], []float64{v[0] + sign*radius*math.Cos(angle), v[1] + sign*radius*math.Sin(angle)})
			}
		}
	}
	if err != nil {
		return g, err
	}
	if duration != 0 {
		duration, err = r.duration("duration", duration, time.Minute)
		if err != nil {
			return g, err
		}
	}
	hold, err = r.duration("hold", hold, time.Minute)
	if err != nil {
		return g, err
	}
	g.hold, g.travel = hold, duration
	return g.interpolate(w, h, paths)
}

func (g gesture) interpolate(w, h int, paths [][][]float64) (gesture, error) {
	n := len(paths[0])
	if n == 0 || n > 4096 {
		return g, errors.New("expected 1–4096 points per path")
	}
	for _, path := range paths {
		if len(path) != n {
			return g, errors.New("paths must have the same number of points")
		}
		for _, p := range path {
			if len(p) != 2 || !(p[0] >= 0 && p[0] <= float64(w-1) && p[1] >= 0 && p[1] <= float64(h-1)) {
				return g, fmt.Errorf("expected pixel coordinates inside %dx%d", w, h)
			}
		}
	}
	// Subdivide each segment, preserving every waypoint and finger identity.
	steps := max(1, int(g.travel/(12*time.Millisecond))/max(1, n-1))
	for i := 0; i <= steps*(n-1); i++ {
		f := make(touchFrame, len(paths))
		for j, path := range paths {
			k := i / steps
			t := float64(i%steps) / float64(steps)
			a, b := path[k], path[min(k+1, n-1)]
			f[j] = point{(a[0] + (b[0]-a[0])*t + .5) / float64(w), (a[1] + (b[1]-a[1])*t + .5) / float64(h)}
		}
		g.frames = append(g.frames, f)
	}
	return g, nil
}

// Keep the first down outside the clock so helper startup cannot consume a hold.
// Every attempted down has a matching release, even on interruption.
func (g gesture) play(ctx context.Context, send func(touchFrame, bool) error) error {
	wait := func(delay time.Duration) error {
		if delay <= 0 {
			return ctx.Err()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
			return nil
		}
	}
	once := func() (err error) {
		last := g.frames[0]
		defer func() { err = errors.Join(err, send(last, true)) }()
		if err = send(last, false); err != nil {
			return err
		}
		start := time.Now().Add(g.hold)
		for i, f := range g.frames[1:] {
			if err = wait(time.Until(start.Add(g.travel * time.Duration(i+1) / time.Duration(len(g.frames)-1)))); err != nil {
				return err
			}
			last = f
			if err = send(f, false); err != nil {
				return err
			}
		}
		return wait(time.Until(start.Add(g.travel)))
	}
	for i := 0; i < g.count; i++ {
		if i > 0 {
			if err := wait(75 * time.Millisecond); err != nil {
				return err
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := once(); err != nil {
			return err
		}
	}
	return nil
}
