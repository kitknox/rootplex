package server

import (
	"fmt"
	"maps"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/kitknox/rootplex/internal/terminal"
)

// Each call returns fresh tables so configuration edits apply to just
// this generation. Reported commands are matched before carrying over
// any switches from the actual process.
func defaultPrograms() map[string]M {
	type options struct {
		switches, single, optional, many         string
		skip, skipSingle, skipOptional, skipMany string
	}
	programs := map[string]M{}
	add := func(name, selector, setting, except string, o options) {
		match := "uuid"
		if name == "opencode" {
			match = "id"
		}
		decl := M{"command": []any{name, selector, M{"match": match}}}
		if setting != "" {
			decl["env"] = M{setting: "keep"}
		}
		if except != "" {
			decl["except"] = strings.Fields(except)
		}
		flags := M{}
		for _, group := range []struct {
			keys, action string
			count        any
		}{
			{o.switches, "keep", nil}, {o.single, "keep", 1}, {o.optional, "keep", "optional"}, {o.many, "keep", "many"},
			{o.skip, "drop", nil}, {o.skipSingle, "drop", 1}, {o.skipOptional, "drop", "optional"}, {o.skipMany, "drop", "many"},
		} {
			for _, k := range strings.Fields(group.keys) {
				if group.count == nil {
					flags[k] = group.action
				} else {
					flags[k] = M{"1": group.action, "values": group.count}
				}
			}
		}
		if len(flags) > 0 {
			decl["flags"] = flags
		}
		programs[name] = decl
	}
	add("agy", "--conversation", "", "acp agent agents changelog conversations help install login logout mcp mic-serve models plugin plugins remote-control update usage", options{
		switches:   "--sandbox",
		single:     "--model --effort --agent --project --mode --add-dir",
		skip:       "-c --continue --new-project",
		skipSingle: "-r --resume --conversation -i --prompt-interactive --log-file",
	})
	add("codex", "resume", "CODEX_HOME", "", options{})
	add("pi", "--session", "PI_CODING_AGENT_DIR", "", options{})
	add("opencode", "--session", "OPENCODE_DB", "", options{})
	add("crush", "--session", "CRUSH_DATA_DIR", "run server", options{
		switches: "-d --debug -y -yy --yolo", single: "-D --data-dir --prompt",
		skip: "-C --continue", skipSingle: "-c --cwd -s --session",
	})
	add("vibe", "--resume", "", "", options{
		switches: "--trust --auto-approve --smart-approve --yolo",
		single:   "--agent --add-dir --approval-policy --enabled-tools --disabled-tools",
		skip:     "-c --continue", skipSingle: "--model --workdir --thinking", skipOptional: "--worktree --resume",
	})
	add("gemini", "--resume", "GEMINI_CLI_HOME", "", options{
		switches:   "-d --debug -s --sandbox -y --yolo --raw-output --accept-raw-output-risk --screen-reader --skip-trust",
		single:     "-e --extensions -m --model --include-directories --admin-policy --policy --approval-mode --allowed-tools --allowed-mcp-server-names",
		skipSingle: "-i --prompt-interactive --session-id --session-file", skipOptional: "-r --resume -w --worktree",
	})
	add("claude", "--resume", "CLAUDE_CONFIG_DIR", "mcp ultrareview attach agents", options{
		switches: "--ide --bare --brief --verbose --chrome --no-chrome --safe-mode --restricted --ax-screen-reader --strict-mcp-config --disable-slash-commands --exclude-dynamic-system-prompt-sections --allow-dangerously-skip-permissions --dangerously-skip-permissions",
		single:   "-n --name --model --fallback-model --effort --agent --agents --autocompact --debug-file --permission-mode --remote-control-session-name-prefix --settings --setting-sources --plugin-dir --plugin-url --system-prompt --append-system-prompt --system-prompt-snapshot",
		optional: "-d --debug --prompt-suggestions --remote-control",
		many:     "--tools --allowedTools --allowed-tools --disallowedTools --disallowed-tools --mcp-config --betas --add-dir",
		skip:     "-c --continue --fork-session --tmux", skipSingle: "--session-id", skipOptional: "-r --resume -w --worktree --from-pr --teleport", skipMany: "--file",
	})
	add("copilot", "--resume", "", "init workflow", options{
		switches: "--banner --autopilot --assisted-approval --plan --experimental --no-experimental --no-auto-update --no-custom-instructions --no-bash-env --no-color --no-mouse --screen-reader --sandbox --no-ask-user --no-eager-powershell-resolution --allow-all --allow-all-paths --allow-all-tools --allow-all-urls --allow-all-mcp-server-instructions --disable-builtin-mcps --disable-client-telemetry --disallow-temp-dir --enable-all-github-mcp-tools --yolo",
		single:   "--agent --auto-tier --context --mode --model --reasoning-effort --add-dir --plugin-dir --stream --max-ai-credits --max-autopilot-continues --log-level --log-dir --usage-output-file --dynamic-retrieval --extension-sdk-path --additional-mcp-config --add-github-mcp-tool --add-github-mcp-toolset --enable-mcp-server --disable-mcp-server --mcp-github-auth",
		many:     "--available-tools --excluded-tools --allow-tool --deny-tool --allow-url --deny-url --secret-env-vars",
		optional: "--bash-env --sync-session --mouse",
		skip:     "--continue --fleet", skipSingle: "-i --interactive -n --name -C --session-id", skipOptional: "-r --resume",
	})
	return programs
}

type programConfig struct {
	declarations                      map[string]M
	changes                           map[string][]M
	rules, omitted, settings, removed []M
}

func (p *programConfig) init() {
	p.declarations = defaultPrograms()
	p.changes = map[string][]M{}
	p.rules = []M{}
	p.omitted = []M{}
	p.settings = []M{}
	p.removed = []M{}
}

func (p *programConfig) change(name, key, source string, value any) bool {
	path := strings.Split(key, ".")
	if len(path) > 2 || len(path) == 2 && path[0] != "flags" && path[0] != "env" || slices.Contains(path, "") {
		return false
	}
	m := p.declarations[name]
	for _, part := range path[:len(path)-1] {
		if m[part] != nil && obj(m[part]) == nil {
			return false
		}
		if obj(m[part]) == nil {
			m[part] = M{}
		}
		m = obj(m[part])
	}
	field := path[len(path)-1]
	if value == false && field != "detect" {
		delete(m, field)
	} else {
		m[field] = value
	}
	full := "resume.trust." + name + "." + key
	p.changes[name] = append(p.changes[name], M{"key": full, "source": source})
	return true
}

func (p *programConfig) clear(name string) {
	key := "resume.trust." + name
	delete(p.declarations, name)
	delete(p.changes, name)
	p.removed = slices.DeleteFunc(p.removed, func(v M) bool { return v["key"] == key })
	p.omitted = slices.DeleteFunc(p.omitted, func(v M) bool { return v["name"] == name })
	p.settings = slices.DeleteFunc(p.settings, func(v M) bool { return v["key"] == key })
	p.rules = slices.DeleteFunc(p.rules, func(v M) bool { return v["name"] == name })
}

// The npm launcher execs a native binary. Resolve it from the trusted
// launcher installation, never from a path supplied by the pane.
func codexExecutable(path string) string {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return path
	}
	if filepath.Base(real) == "codex" {
		return real
	}
	if !strings.HasSuffix(real, "/@openai/codex/bin/codex.js") {
		return path
	}
	arch := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[runtime.GOARCH]
	system := map[string]string{"darwin": "apple-darwin", "linux": "unknown-linux-musl"}[runtime.GOOS]
	if arch == "" || system == "" {
		return path
	}
	root := filepath.Dir(filepath.Dir(real))
	pkg := "codex-" + runtime.GOOS + "-" + map[string]string{"amd64": "x64", "arm64": "arm64"}[runtime.GOARCH]
	for _, base := range []string{filepath.Join(root, "node_modules", "@openai", pkg), filepath.Join(filepath.Dir(root), pkg), root} {
		candidate := filepath.Join(base, "vendor", arch+"-"+system, "bin", "codex")
		if native, err := filepath.EvalSymlinks(candidate); err == nil && filepath.Base(native) == "codex" {
			return native
		}
	}
	return path
}

func programRules(name string, decl M) ([]M, error) {
	for k := range decl {
		switch k {
		case "command", "env", "dir", "except", "flags", "detect":
		default:
			return nil, fmt.Errorf("unrecognized rule member %q", k)
		}
	}
	cmd := arr(decl["command"])
	if len(cmd) < 2 || cmd[0] != name {
		return nil, fmt.Errorf("expected a %s command with a session selector", name)
	}
	program := &terminal.ProgramPolicy{Name: name}
	if env, ok := decl["env"]; ok {
		if obj(env) == nil || len(obj(env)) > 1 {
			return nil, fmt.Errorf("invalid program environment declaration")
		}
		for k, v := range obj(env) {
			if k == "" || v != "keep" {
				return nil, fmt.Errorf("invalid environment option %q", k)
			}
			program.Setting = k
		}
	}
	if raw, ok := decl["flags"]; ok {
		if obj(raw) == nil {
			return nil, fmt.Errorf("expected an option table")
		}
		var err error
		program.Flags, err = terminal.ParseProgramFlags(obj(raw))
		if err != nil {
			return nil, err
		}
	}
	// Validate settings even on machines where a program is not installed.
	path, err := exec.LookPath(name)
	installed := err == nil && filepath.IsAbs(path)
	if installed && name == "codex" {
		path = codexExecutable(path)
	}
	if !installed {
		path = filepath.Join("/", name)
	}
	base := maps.Clone(decl)
	delete(base, "flags")
	delete(base, "env")
	base["command"] = append([]any{path}, cmd[1:]...)
	if _, ok := base["dir"]; !ok {
		base["dir"] = "/**"
	}
	rules, err := commandRules(name, base)
	if err != nil {
		return nil, err
	}
	for _, r := range rules {
		r["bare"] = true
		r["program"] = program
		if err := terminal.ValidateTrust(r); err != nil {
			return nil, err
		}
	}
	if !installed {
		return nil, nil
	}
	return rules, nil
}

func (x *script) finishPrograms() {
	p := &x.programs
	for _, name := range slices.Sorted(maps.Keys(p.declarations)) {
		decl := p.declarations[name]
		// Antigravity relies on foreground detection. Keep the entire
		// integration inactive until the user explicitly enables it.
		if name == "agy" && (decl["detect"] == nil || decl["detect"] == false) {
			continue
		}
		row := M{"name": name, "source": "default", "built_in": true, "rule": decl}
		if changes := p.changes[name]; len(changes) > 0 {
			row["changes"] = changes
			p.settings = append(p.settings, M{"key": "resume.trust." + name, "source": "default", "members": changes, "value": decl})
		}
		rules, err := programRules(name, decl)
		if err != nil {
			p.omitted = append(p.omitted, M{"name": name, "reason": "mistake"})
			x.diagnostics = append(x.diagnostics, M{"severity": "warning", "message": fmt.Sprintf("Resume rule %s is inactive (%v)", name, err)})
			continue
		}
		if env := obj(decl["env"]); len(env) > 0 {
			row["kept_env"] = slices.Sorted(maps.Keys(env))
		}
		p.rules = append(p.rules, row)
		x.trust = append(x.trust, rules...)
	}
}
