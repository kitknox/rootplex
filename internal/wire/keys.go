package wire

import (
	"slices"
	"strings"
	"unicode"
)

var punctuation = map[byte]string{
	96: "backquote", '-': "minus", '=': "equal", '[': "bracket_left", ']': "bracket_right", '\\': "backslash",
	';': "semicolon", '\'': "quote", ',': "comma", '.': "period", '/': "slash", ' ': "space",
}

// KeyEvent normalizes US keyboard notation. A bracketed name refers to the physical
// key, independent of whether Shift is held.
func KeyEvent(input, action string) map[string]any {
	if input == "+" {
		input = "shift+="
	}
	if strings.HasSuffix(input, "++") {
		input = strings.TrimSuffix(input, "+") + "shift+="
	}
	parts := strings.Split(input, "+")
	raw := parts[len(parts)-1]
	mods := parts[:len(parts)-1]
	for i, v := range mods {
		mods[i] = strings.ToLower(v)
		switch mods[i] {
		case "control":
			mods[i] = "ctrl"
		case "cmd", "command":
			mods[i] = "super"
		case "option":
			mods[i] = "alt"
		}
	}
	k := strings.ToLower(raw)
	if len(raw) > 2 && raw[0] == '[' && raw[len(raw)-1] == ']' {
		var name strings.Builder
		for i, r := range raw[1 : len(raw)-1] {
			if i > 0 && (unicode.IsUpper(r) || i == 5 && strings.HasPrefix(k, "[digit")) {
				name.WriteByte('_')
			}
			name.WriteRune(unicode.ToLower(r))
		}
		k = name.String()
		if strings.HasPrefix(k, "key_") || strings.HasPrefix(k, "digit_") {
			k = k[len(k)-1:]
		}
		for b, n := range punctuation {
			if k == n {
				k = string(b)
				break
			}
		}
	}
	key := map[string]any{"consumed_mods": "", "text": "", "action": action, "unshifted_codepoint": 0, "composing": false}
	switch k {
	case "up", "down", "left", "right":
		k = "arrow_" + k
	case "return":
		k = "enter"
	case "esc":
		k = "escape"
	case "space":
		key["text"] = " "
	default:
		if len(k) == 1 {
			const plain = "\x601234567890-=[]\\;',./"
			const shifted = "~!@#$%^&*()_+{}|:\"<>?"
			shift := slices.Contains(mods, "shift")
			j := strings.Index(shifted, k)
			if j >= 0 {
				k = plain[j : j+1]
			}
			if !shift && (j >= 0 || len(raw) == 1 && raw != k) {
				mods = append(mods, "shift")
				shift = true
			}
			key["unshifted_codepoint"] = int(k[0])
			if !slices.Contains(mods, "ctrl") && !slices.Contains(mods, "super") {
				text := k
				if shift {
					text = strings.ToUpper(k)
					if i := strings.Index(plain, k); i >= 0 {
						text = shifted[i : i+1]
					}
					if text != k {
						key["consumed_mods"] = "shift"
					}
				}
				key["text"] = text
			}
			switch {
			case k >= "a" && k <= "z":
				k = "key_" + k
			case k >= "0" && k <= "9":
				k = "digit_" + k
			default:
				k = punctuation[k[0]]
			}
		} else if len([]rune(k)) == 1 {
			key["text"] = raw
			k = "unidentified"
		}
	}
	key["mods"] = strings.Join(mods, "+")
	key["key"] = k
	return key
}
