package server

import (
	"errors"
	"fmt"
	"log"
	"maps"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	lua "github.com/yuin/gopher-lua"
	"github.com/kitknox/rootplex/internal/terminal"
)

func (x *script) warning(l *lua.LState, msg string) {
	x.diagnostics = append(x.diagnostics, M{"severity": "warning", "source": strings.TrimRight(l.Where(1), ": "), "message": msg})
}

func (x *script) addTrust(l *lua.LState, rule M) {
	if err := terminal.TrustAvailability(rule); err != nil {
		x.warning(l, fmt.Sprintf("Resume rule %q is inactive (%v)", str(rule, "name"), err))
	}
	x.trust = append(x.trust, rule)
}

// Convert a command declaration only when every constraint can be checked.
// In particular an unsupported member must never make the launch less restrictive.
func commandRules(name string, decl M) ([]M, error) {
	for k := range decl {
		switch k {
		case "command", "dir", "detect", "except", "env", "flags":
		default:
			return nil, fmt.Errorf("unsupported command constraint %q", k)
		}
	}
	args := arr(decl["command"])
	if len(args) == 0 {
		return nil, errors.New("a command array is required")
	}
	bin, _ := args[0].(string)
	bare := bin != "" && !strings.Contains(bin, "/")
	if bare {
		path, err := exec.LookPath(bin)
		if err != nil || !filepath.IsAbs(path) {
			return nil, fmt.Errorf("cannot locate %q on the server path", bin)
		}
		bin = path
	}
	dirs := arr(decl["dir"])
	if dir, ok := decl["dir"].(string); ok {
		dirs = []any{dir}
	}
	if len(dirs) == 0 {
		return nil, errors.New("specify an absolute dir to enable relaunch")
	}
	rules := make([]M, 0, len(dirs))
	for _, raw := range dirs {
		dir, _ := raw.(string)
		root, tree := strings.CutSuffix(dir, "/**")
		if tree && root == "" {
			root = "/"
		}
		if strings.ContainsAny(root, "*?[]") {
			return nil, errors.New("only a trailing /** directory pattern is supported")
		}
		rule := M{"name": name, "path": bin, "args": args[1:], "bare": bare, "cwd": root, "exact_dir": !tree}
		for _, k := range []string{"detect", "except", "env", "flags"} {
			if v, ok := decl[k]; ok {
				rule[k] = v
			}
		}
		if err := terminal.ValidateTrust(rule); err != nil {
			return nil, err
		}
		rules = append(rules, rule)
	}
	return rules, nil
}

func (x *script) set(l *lua.LState) int {
	if str(x.layer, "name") != "init.lua" || x.active != nil {
		l.RaiseError("Only local configuration can change server settings")
	}
	key := l.CheckString(1)
	value, err := decodeLua(l.Get(2), true)
	if err != nil {
		l.ArgError(2, err.Error())
	}
	if key == "resume.trust" && obj(value) != nil {
		for _, name := range slices.Sorted(maps.Keys(obj(value))) {
			x.setRule(l, key+"."+name, obj(value)[name])
		}
	} else {
		x.setRule(l, key, value)
	}
	return 0
}

func (x *script) setRule(l *lua.LState, key string, value any) {
	part, ok := strings.CutPrefix(key, "resume.trust.")
	name, field, nested := strings.Cut(part, ".")
	source := strings.TrimRight(l.Where(1), ": ")
	if !ok || name == "" {
		x.warning(l, "Unrecognized setting "+key)
		return
	}
	p := &x.programs
	if nested {
		if p.declarations[name] == nil {
			x.warning(l, "No active built-in rule for "+key)
		} else if !p.change(name, field, source, value) {
			p.clear(name)
			p.omitted = append(p.omitted, M{"name": name, "reason": "mistake", "source": source})
			x.warning(l, "Invalid resume rule field "+key)
		}
		return
	}
	p.clear(name)
	// A replacement that cannot be honored disables the previous rule.
	x.trust = slices.DeleteFunc(x.trust, func(v M) bool { return str(v, "name") == name })
	if value == nil || value == false {
		p.removed = append(p.removed, M{"key": key, "source": source})
		p.omitted = append(p.omitted, M{"name": name, "reason": "removed", "source": source})
		return
	}
	p.settings = append(p.settings, M{"key": key, "value": value, "source": source})
	rules, err := commandRules(name, obj(value))
	if err != nil {
		x.warning(l, fmt.Sprintf("Ignoring %s (%v)", key, err))
		p.omitted = append(p.omitted, M{"name": name, "reason": "mistake", "source": source})
		return
	}
	p.rules = append(p.rules, M{"name": name, "rule": value, "source": source})
	for _, rule := range rules {
		x.addTrust(l, rule)
	}
}

func (x *script) localExec(l *lua.LState) int {
	if str(x.layer, "name") != "init.lua" {
		l.RaiseError("Program execution is limited to local configuration")
	}
	argv, err := luaJSON(l.CheckTable(1))
	if err != nil || len(arr(argv)) == 0 {
		l.ArgError(1, "provide a list containing a program and its arguments")
	}
	var args []string
	for _, v := range arr(argv) {
		s, ok := v.(string)
		if !ok {
			l.ArgError(1, "program arguments must be strings")
		}
		args = append(args, s)
	}
	opts := luaObject(l, 2)
	for k, v := range opts {
		if k != "cwd" && k != "stdin" {
			return luaResult(l, nil, fmt.Errorf("unsupported program option %q", k))
		}
		if _, ok := v.(string); !ok {
			l.ArgError(2, k+" must be a string")
		}
	}
	ctx := l.Context()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.WaitDelay = 500 * time.Millisecond
	cmd.Dir = str(opts, "cwd")
	cmd.Stdin = strings.NewReader(str(opts, "stdin"))
	var stdout, stderr commandOutput
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if x.active != nil {
		x.s.mu.Unlock()
		defer x.s.mu.Lock()
	}
	err = cmd.Run()
	if ctx.Err() != nil {
		return luaResult(l, nil, ctx.Err())
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return luaResult(l, nil, err)
	}
	return luaResult(l, M{"code": cmd.ProcessState.ExitCode(), "ok": cmd.ProcessState.Success(), "stdout": stdout.data.String(), "stderr": stderr.data.String()}, nil)
}

func (x *script) settings(api *lua.LTable) {
	l := x.l
	api.RawSetString("set", l.NewFunction(x.set))
	if str(x.layer, "name") == "init.lua" {
		api.RawSetString("exec", l.NewFunction(x.localExec))
	}
	api.RawSetString("log", l.NewFunction(func(l *lua.LState) int {
		if str(x.layer, "name") != "init.lua" {
			return 0
		}
		parts := make([]string, l.GetTop())
		for i := range parts {
			parts[i] = l.Get(i + 1).String()
		}
		log.Printf("Lua %q", strings.Join(parts, " "))
		return 0
	}))
	match := l.NewTable()
	meta := l.NewTable()
	meta.RawSetString("__index", l.NewFunction(func(l *lua.LState) int {
		l.Push(toLua(l, M{"match": l.CheckString(2)}))
		return 1
	}))
	l.SetMetatable(match, meta)
	api.RawSetString("match", match)
	for _, name := range []string{"bindings", "modes"} {
		api.RawSetString(name, l.NewFunction(func(l *lua.LState) int {
			out := l.NewTable()
			for _, item := range arr(x.layer[name]) {
				row := maps.Clone(obj(item))
				if name == "bindings" {
					var keys []string
					for _, k := range arr(row["keys"]) {
						keys = append(keys, fmt.Sprint(k))
					}
					row["key"] = strings.Join(keys, ">")
					delete(row, "keys")
				}
				out.Append(toLua(l, row))
			}
			l.Push(out)
			return 1
		}))
	}
}
