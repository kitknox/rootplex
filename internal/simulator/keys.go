package simulator

import (
	"errors"
	"fmt"
	"strings"
)

func modifier(s string) int {
	return map[string]int{"cmd": 227, "command": 227, "shift": 225, "ctrl": 224, "control": 224, "alt": 226, "option": 226}[s]
}

func chord(name string) ([]int, error) {
	parts := strings.Split(strings.ToLower(name), "+")
	var keys []int
	seen := map[int]bool{}
	for i, s := range parts {
		code := modifier(s)
		if i == len(parts)-1 {
			code = map[string]int{"enter": 40, "return": 40, "esc": 41, "escape": 41, "delete": 42, "backspace": 42, "tab": 43, "space": 44, "home": 74, "end": 77, "pageup": 75, "pagedown": 78, "forward-delete": 76, "right": 79, "left": 80, "down": 81, "up": 82}[s]
			if code == 0 {
				var shift bool
				code, shift = usage(s)
				if shift && !seen[225] {
					keys = append(keys, 225)
				}
			}
		}
		if code == 0 || seen[code] {
			return nil, fmt.Errorf("invalid key chord %q", name)
		}
		seen[code] = true
		keys = append(keys, code)
	}
	return keys, nil
}
func sendChord(keys []int, send func(int, int) error) error {
	return withKeys(keys, send, func() error { return nil })
}
func withKeys(keys []int, send func(int, int) error, action func() error) (err error) {
	for _, code := range keys {
		defer func() { err = errors.Join(err, send(code, 2)) }()
		if err = send(code, 1); err != nil {
			return err
		}
	}
	return action()
}
