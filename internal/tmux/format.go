//go:build tmux

package tmux

import (
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// One budget covers nested substitutions, user-defined options and pane
// loops. Values are text unless the caller explicitly requests expansion.
type formatContext struct {
	s         *Session
	w         *Window
	p         *Pane
	depth     int
	remaining *int
}

func format(template string, s *Session, w *Window, p *Pane) string {
	if w == nil && s != nil {
		w = s.Active
	}
	if p == nil && w != nil {
		p = w.Active
	}
	budget := 4 << 20
	return formatContext{s, w, p, 0, &budget}.expand(template)
}

var formatAliases = map[byte]string{
	'D': "pane_id", 'F': "window_flags", 'H': "host", 'h': "host_short",
	'I': "window_index", 'P': "pane_index", 'S': "session_name", 'T': "pane_title", 'W': "window_name",
}

// Find a separator at the current level, skipping nested formats and escaped
// punctuation. This also handles literal commas and braces inside conditions.
func formatCut(s string, sep byte) (string, string, bool) {
	depth := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '#' && i+1 < len(s) {
			i++
			if s[i] == '{' {
				depth++
			}
			continue
		}
		if depth == 0 && s[i] == sep {
			return s[:i], s[i+1:], true
		}
		if s[i] == '}' && depth > 0 {
			depth--
		}
	}
	return s, "", false
}

func (f formatContext) expand(text string) string {
	if f.depth >= 32 || *f.remaining <= 0 {
		return ""
	}
	f.depth++
	*f.remaining -= 1 + len(text)
	if *f.remaining < 0 {
		return ""
	}
	var out strings.Builder
	for text != "" {
		literal, tail, more := strings.Cut(text, "#")
		out.WriteString(literal)
		if !more {
			break
		}
		if tail == "" {
			out.WriteByte('#')
			break
		}
		text = tail[1:]
		var value string
		switch tail[0] {
		case '{':
			expr, rest, ok := formatCut(text, '}')
			if !ok {
				return out.String()
			}
			text = rest
			value = f.expression(expr)
		case '(':
			// Never start jobs on the host to interpolate a client format.
			depth := 1
			for len(text) > 0 && depth > 0 {
				switch text[0] {
				case '(':
					depth++
				case ')':
					depth--
				}
				text = text[1:]
			}
		case '#', ',', '}', ':':
			value = tail[:1]
		default:
			if key := formatAliases[tail[0]]; key != "" {
				value = f.field(key)
			} else {
				value = tail[:1]
				out.WriteByte('#')
			}
		}
		*f.remaining -= len(value)
		if *f.remaining < 0 {
			break
		}
		out.WriteString(value)
	}
	return out.String()
}

func formatTrue(s string) bool { return s != "" && s != "0" }

func (f formatContext) expression(expr string) string {
	if strings.HasPrefix(expr, "?") {
		args := expr[1:]
		for args != "" {
			cond, tail, ok := formatCut(args, ',')
			if !ok {
				return f.expand(cond)
			}
			yes, rest, _ := formatCut(tail, ',')
			value := f.field(cond)
			if strings.Contains(cond, "#") {
				value = f.expand(cond)
			}
			if formatTrue(value) {
				return f.expand(yes)
			}
			args = rest
		}
		return ""
	}
	mod, key, hasModifier := formatCut(expr, ':')
	if !hasModifier {
		return f.field(expr)
	}
	switch mod {
	case "l":
		return key
	case "q":
		// Quoted metadata may contain embedded tabs and newlines. Their
		// backslashes distinguish them from field and record separators.
		if !strings.Contains(key, "#") {
			return quoteFormat(f.lookup(key))
		}
	case "!", "!!":
		return formatBool(formatTrue(f.expand(key)) == (mod == "!!"))
	case "||", "&&":
		for {
			head, tail, ok := formatCut(key, ',')
			b := formatTrue(f.expand(head))
			if !ok || b == (mod == "||") {
				return formatBool(b)
			}
			key = tail
		}
	case "==", "!=", "<", "<=", ">", ">=", "m", "m/i", "m/r", "m/ri", "m/ir":
		a, b, _ := formatCut(key, ',')
		return formatBool(compareFormat(mod, f.expand(a), f.expand(b)))
	case "P", "W":
		normal, active, hasActive := formatCut(key, ',')
		var out strings.Builder
		appendItem := func(w *Window, p *Pane, selected bool) {
			item := f
			item.w, item.p = w, p
			if selected && hasActive {
				out.WriteString(item.expand(active))
			} else {
				out.WriteString(item.expand(normal))
			}
		}
		if mod == "P" && f.w != nil {
			for _, p := range f.w.Panes {
				if *f.remaining <= 0 {
					break
				}
				appendItem(f.w, p, p == f.w.Active)
			}
		} else if mod == "W" && f.s != nil {
			for _, w := range f.s.Windows {
				if *f.remaining <= 0 {
					break
				}
				appendItem(w, w.Active, w == f.s.Active)
			}
		}
		return out.String()
	}
	value := f.field(key)
	if strings.Contains(key, "#") {
		value = f.expand(key)
	}
	for m := range strings.SplitSeq(mod, ";") {
		switch m {
		case "q":
			value = quoteFormat(value)
		case "q/s":
			value = "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
		case "q/h", "q/e":
			value = strings.ReplaceAll(value, "#", "##")
		case "b":
			value = path.Base(value)
		case "d":
			value = path.Dir(value)
		case "n":
			value = strconv.Itoa(utf8.RuneCountInString(value))
		case "E":
			value = f.expand(value)
		case "T":
			value = f.expand(formatTime(time.Now(), value))
		case "t":
			if sec, err := strconv.ParseInt(value, 10, 64); err == nil && sec > 0 {
				value = time.Unix(sec, 0).Format(time.ANSIC)
			} else {
				value = ""
			}
		default:
			switch {
			case strings.HasPrefix(m, "t/f/"):
				if sec, err := strconv.ParseInt(value, 10, 64); err == nil && sec > 0 {
					value = formatTime(time.Unix(sec, 0), strings.TrimSuffix(m[4:], "/"))
				}
			case strings.HasPrefix(m, "="):
				n, err := strconv.ParseInt(m[1:], 10, 32)
				if err != nil {
					return ""
				}
				runes := []rune(value)
				if n >= 0 && int(n) < len(runes) {
					value = string(runes[:n])
				}
				if n < 0 && -int(n) < len(runes) {
					value = string(runes[len(runes)+int(n):])
				}
			default:
				return ""
			}
		}
		if len(value) > *f.remaining {
			return ""
		}
	}
	return value
}

func quoteFormat(s string) string {
	var out strings.Builder
	for _, r := range s {
		if strings.ContainsRune(" \t\n#%&()<>;=|$*?[{}\\\"'\x60", r) {
			out.WriteByte('\\')
		}
		out.WriteRune(r)
	}
	return out.String()
}

func compareFormat(op, a, b string) bool {
	switch op {
	case "==":
		return a == b
	case "!=":
		return a != b
	case ">":
		return a > b
	case ">=":
		return a >= b
	case "<":
		return a < b
	case "<=":
		return a <= b
	}
	if strings.Contains(op, "r") {
		if strings.Contains(op, "i") {
			a = "(?i)" + a
		}
		ok, _ := regexp.MatchString(a, b)
		return ok
	}
	if strings.Contains(op, "i") {
		a, b = strings.ToLower(a), strings.ToLower(b)
	}
	// tmux patterns match across path separators, unlike path.Match.
	ok, _ := path.Match(strings.ReplaceAll(a, "/", "\x00"), strings.ReplaceAll(b, "/", "\x00"))
	return ok
}

func formatTime(t time.Time, template string) string {
	parts := map[byte]string{'Y': "2006", 'y': "06", 'm': "01", 'd': "02", 'e': "_2", 'a': "Mon", 'A': "Monday", 'b': "Jan", 'B': "January", 'H': "15", 'I': "03", 'M': "04", 'S': "05", 'p': "PM", 'Z': "MST", 'z': "-0700", 'F': "2006-01-02", 'R': "15:04", 'T': "15:04:05"}
	var out strings.Builder
	for i := 0; i < len(template); i++ {
		if template[i] != '%' || i+1 == len(template) {
			out.WriteByte(template[i])
			continue
		}
		i++
		if token := parts[template[i]]; token != "" {
			out.WriteString(t.Format(token))
		} else if template[i] == '%' {
			out.WriteByte('%')
		} else {
			out.WriteString(template[i-1 : i+1])
		}
	}
	return out.String()
}
