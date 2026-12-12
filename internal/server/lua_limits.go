package server

import (
	"fmt"
	"math"
	"regexp"
	"strings"

	lua "github.com/yuin/gopher-lua"
	"github.com/yuin/gopher-lua/pm"
)

// Native string functions run between VM deadline checks. Limit both an
// individual expansion and the sum produced in one script invocation.
const luaStringBudget = 16 * maxMessage

func (x *script) chargeString(l *lua.LState, size int) {
	if size < 0 || size > maxMessage || size > x.stringBudget {
		l.RaiseError("client script string budget exceeded")
	}
	x.stringBudget -= size
}

func (x *script) appendString(l *lua.LState, out *strings.Builder, s string) {
	if len(s) > maxMessage-out.Len() {
		l.RaiseError("client script result exceeds the string budget")
	}
	x.chargeString(l, len(s))
	out.WriteString(s)
}

// Bound work in the backtracking pattern matcher before entering it.
// Each optional atom can double the search and each repeated atom may
// try every length. Escaped literals and character classes are single
// atoms. A plain find uses a byte search and needs no pattern checks.
func checkLuaPattern(l *lua.LState, text, pattern string) {
	if len(pattern) > 1024 || len(text) > 64<<10 {
		l.RaiseError("client script pattern or subject is too long")
	}
	n := len(text) + 1
	work := (16 << 20) / max(1, len(pattern))
	unanchored := !strings.HasPrefix(pattern, "^")
	if unanchored {
		work /= n
	}
	spaceQuantifier, spaceRun := -1, 0
	for i := 0; i < len(pattern); i++ {
		switch pattern[i] {
		case '%':
			i++
			if i < len(pattern) && pattern[i] == 'b' {
				work /= n
				i += 2
			} else if i < len(pattern) && pattern[i] == 's' {
				spaceQuantifier = i + 1
			} else if i < len(pattern) && pattern[i] >= '1' && pattern[i] <= '9' {
				work /= n
			}
		case '[':
			i++
			if i < len(pattern) && pattern[i] == '^' {
				i++
			}
			if i < len(pattern) && pattern[i] == ']' {
				i++
			}
			for ; i < len(pattern) && pattern[i] != ']'; i++ {
				if pattern[i] == '%' {
					i++
				}
			}
		case '?':
			work /= 2
		case '*', '+', '-':
			// Closing captures cannot fail after a final repetition.
			if strings.TrimRight(pattern[i+1:], ")") == "" {
				break
			}
			if i == spaceQuantifier {
				// A %s repetition can only backtrack within one run of
				// ASCII whitespace. Do not charge the whole line for
				// each separator in a trim or assignment pattern.
				if spaceRun == 0 {
					spaceRun = 2
					run := 0
					for j := 0; j < len(text); j++ {
						if text[j] == ' ' || text[j] >= '\t' && text[j] <= '\r' {
							run++
							spaceRun = max(spaceRun, run+1)
						} else {
							run = 0
						}
					}
				}
				work /= spaceRun
			} else if unanchored {
				// Across all starting positions, the first unrestricted
				// repetition can try at most n + (n-1) + ... + 1 lengths.
				work /= (n + 2) / 2
				unanchored = false
			} else {
				work /= n
			}
		}
		if work == 0 {
			l.RaiseError("client script pattern exceeds the search budget")
		}
	}
}

// Apply each substitution directly to the result. The replacement may be
// a capture, a table lookup or the return value of an arbitrary callback.
func (x *script) substitute(l *lua.LState) int {
	text, pattern := l.CheckString(1), l.CheckString(2)
	checkLuaPattern(l, text, pattern)
	l.CheckTypes(3, lua.LTString, lua.LTTable, lua.LTFunction)
	repl := l.Get(3)
	matches, err := pm.Find(pattern, []byte(text), 0, l.OptInt(4, -1))
	if err != nil {
		l.RaiseError("%s", err)
	}
	// Even an empty capture may require scanning the replacement once
	// per match. Bound that work independently of the output length.
	if r, ok := repl.(lua.LString); ok && len(matches) > 0 && len(r) > luaStringBudget/len(matches) {
		l.RaiseError("client script replacement is too large")
	}
	var out strings.Builder
	add := func(s string) { x.appendString(l, &out, s) }
	last := 0
	for _, m := range matches {
		first, end := m.Capture(0), m.Capture(1)
		add(text[last:first])
		last = end
		capture := func(i int) lua.LValue {
			if i == 1 && m.CaptureLength() == 2 {
				i = 0
			}
			if 2*i >= m.CaptureLength() {
				l.RaiseError("missing pattern capture")
			}
			if m.IsPosCapture(2 * i) {
				return lua.LNumber(m.Capture(2 * i))
			}
			return lua.LString(text[m.Capture(2*i):m.Capture(2*i+1)])
		}
		var value lua.LValue
		switch r := repl.(type) {
		case lua.LString:
			expandLuaReplacement(string(r), capture, add)
			continue
		case *lua.LTable:
			value = l.GetTable(r, capture(1))
		case *lua.LFunction:
			n := max(1, m.CaptureLength()/2-1)
			l.Push(r)
			for i := 1; i <= n; i++ {
				l.Push(capture(i))
			}
			l.Call(n, 1)
			value = l.Get(-1)
			l.Pop(1)
		}
		if lua.LVIsFalse(value) {
			add(text[first:end])
		} else {
			add(lua.LVAsString(value))
		}
	}
	add(text[last:])
	l.Push(lua.LString(out.String()))
	l.Push(lua.LNumber(len(matches)))
	return 2
}

func expandLuaReplacement(s string, capture func(int) lua.LValue, add func(string)) {
	for {
		i := strings.IndexByte(s, '%')
		if i < 0 || i+1 == len(s) {
			add(s)
			return
		}
		add(s[:i])
		switch ch := s[i+1]; {
		case ch >= '0' && ch <= '9':
			add(capture(int(ch - '0')).String())
		case ch == '%':
			add("%")
		default:
			add(s[i : i+2])
		}
		s = s[i+2:]
	}
}

// Render one directive at a time so repeated widths and references to
// large string arguments cannot grow an unbounded temporary buffer.
var luaFormatVerb = regexp.MustCompile("^%(%|[-+ #0]*[0-9]{0,5}(\\.[0-9]{0,5})?[bcdiouxXeEfFgGqstTUv])")

func (x *script) formatString(l *lua.LState) int {
	template := l.CheckString(1)
	if len(template) > maxMessage {
		l.RaiseError("client script format is too long")
	}
	var out strings.Builder
	arg := 2
	for {
		i := strings.IndexByte(template, '%')
		if i == -1 {
			x.appendString(l, &out, template)
			break
		}
		x.appendString(l, &out, template[:i])
		verb := luaFormatVerb.FindString(template[i:])
		if verb == "" || strings.HasSuffix(verb, "v") && strings.Contains(verb, "#") {
			l.RaiseError("unsupported client script format")
		}
		template = template[i+len(verb):]
		if verb == "%%" {
			x.appendString(l, &out, "%")
			continue
		}
		value := l.CheckAny(arg)
		arg++
		// Never let the formatter walk a table, closure or VM object.
		switch value.Type() {
		case lua.LTString, lua.LTNumber, lua.LTBool:
		default:
			value = lua.LString(value.String())
		}
		if len(lua.LVAsString(value)) > maxMessage {
			l.RaiseError("client script format argument is too large")
		}
		x.appendString(l, &out, fmt.Sprintf(verb, value))
	}
	l.Push(lua.LString(out.String()))
	return 1
}

func (x *script) limitClientLibraries() {
	l := x.l
	l.SetGlobal("_printregs", lua.LNil)
	x.stringBudget = luaStringBudget
	strlib := l.GetGlobal("string").(*lua.LTable)
	// Update the functions themselves so the string metatable and gfind
	// alias use the same checks and the iterator keeps its upvalue.
	for _, name := range []string{"match", "gmatch", "find"} {
		fn := strlib.RawGetString(name).(*lua.LFunction)
		search := fn.GFunction
		fn.GFunction = func(l *lua.LState) int {
			if name != "find" || l.GetTop() != 4 || !l.ToBool(4) {
				checkLuaPattern(l, l.CheckString(1), l.CheckString(2))
			}
			return search(l)
		}
	}
	strlib.RawSetString("gsub", l.NewFunction(x.substitute))
	strlib.RawSetString("format", l.NewFunction(x.formatString))
	strlib.RawSetString("rep", l.NewFunction(func(l *lua.LState) int {
		s, count := l.CheckString(1), math.Trunc(float64(l.CheckNumber(2)))
		if math.IsNaN(count) || math.IsInf(count, 0) || len(s) > 0 && count > float64(maxMessage/len(s)) {
			l.RaiseError("client script repetition exceeds the string budget")
		}
		n := max(0, int(count))
		x.chargeString(l, len(s)*n)
		l.Push(lua.LString(strings.Repeat(s, n)))
		return 1
	}))
	concat := l.GetGlobal("table").(*lua.LTable).RawGetString("concat").(*lua.LFunction)
	join := concat.GFunction
	concat.GFunction = func(l *lua.LState) int {
		table, sep := l.CheckTable(1), l.OptString(2, "")
		n := table.Len()
		first, last := l.OptInt(3, 1), min(n, l.OptInt(4, n))
		if l.GetTop() == 3 && (first < 1 || first > n) {
			return join(l)
		}
		first = max(1, min(n, first))
		size := 0
		for i := first; i <= last; i++ {
			if i > first {
				size += len(sep)
			}
			size += len(lua.LVAsString(table.RawGetInt(i)))
			if size > maxMessage {
				l.RaiseError("client script concatenation exceeds the string budget")
			}
		}
		x.chargeString(l, size)
		return join(l)
	}
}
