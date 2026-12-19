package simulator

import (
	"context"
	"fmt"
	"strings"
	"time"
)

func (r Request) pointerInput() bool {
	_, modified := r.Flags["modifiers"]
	return r.Action == "pointer" || r.Action == "hover" || r.Action == "click" || r.Action == "drag" && (modified || r.Flags["pointer"] == "true")
}

func (r Request) playPointer(ctx context.Context, g gesture, send func(string) error) error {
	var keys []int
	if names, ok := r.Flags["modifiers"]; ok {
		seen := map[int]bool{}
		for _, name := range strings.Split(strings.ToLower(names), "+") {
			code := modifier(name)
			if code == 0 || seen[code] {
				return fmt.Errorf("invalid pointer modifiers %q", names)
			}
			seen[code] = true
			keys = append(keys, code)
		}
	}
	if err := send(fmt.Sprintf("pointer-start %d", len(keys))); err != nil {
		return err
	}
	key := func(code, dir int) error { return send(fmt.Sprintf("key %d %d", code, 2-dir)) }
	return withKeys(keys, key, func() error {
		move := func(p point, buttons int) error { return send(fmt.Sprintf("pointer %.8f %.8f %d", p.x, p.y, buttons)) }
		// Prime the newly connected pointer before timing the hover or pressing a button.
		for i := 0; i < 6; i++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := move(g.frames[0][0], 0); err != nil {
				return err
			}
			time.Sleep(20 * time.Millisecond)
		}
		if r.Action == "pointer" {
			return send("park")
		}
		if r.Action == "hover" {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(g.hold):
				return nil
			}
		}
		return g.play(ctx, func(f touchFrame, up bool) error {
			if up {
				return move(f[0], 0)
			}
			return move(f[0], 1)
		})
	})
}
