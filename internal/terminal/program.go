package terminal

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// ProgramPolicy describes a report-based launch. The session identifier
// comes from the authenticated report. Only the live process can supply
// additional options. Never interpret the report's suffix as options.
type ProgramPolicy struct {
	Name    string
	Flags   map[string]ProgramFlag
	Setting string
}

type ProgramFlag struct {
	Keep   bool
	Values string
}

// ParseProgramFlags validates the entire option table before use.
func ParseProgramFlags(raw object) (map[string]ProgramFlag, error) {
	flags := make(map[string]ProgramFlag, len(raw))
	for key, value := range raw {
		if !safeText(key) || !strings.HasPrefix(key, "-") || strings.TrimLeft(key, "-") == "" || strings.ContainsAny(key, " =") {
			return nil, fmt.Errorf("invalid option name %q", key)
		}
		mode, _ := value.(string)
		arity := ""
		if spec, ok := value.(object); ok {
			if len(spec) != 2 {
				return nil, fmt.Errorf("invalid option declaration for %s", key)
			}
			mode, _ = spec["1"].(string)
			switch spec["values"] {
			case 1, float64(1):
				arity = "one"
			case "many":
				arity = "many"
			case "optional":
				arity = "optional"
			default:
				return nil, fmt.Errorf("invalid value count for %s", key)
			}
		}
		if mode != "keep" && mode != "drop" {
			return nil, fmt.Errorf("expected keep or drop for %s", key)
		}
		flags[key] = ProgramFlag{mode == "keep", arity}
	}
	return flags, nil
}

func (p *ProgramPolicy) validate() error {
	if p == nil || p.Name == "" || strings.ContainsAny(p.Name, "/\\") || !safeText(p.Name) {
		return errors.New("invalid program identity")
	}
	if p.Setting != "" && p.Setting != map[string]string{
		"claude": "CLAUDE_CONFIG_DIR", "codex": "CODEX_HOME", "crush": "CRUSH_DATA_DIR",
		"gemini": "GEMINI_CLI_HOME", "opencode": "OPENCODE_DB", "pi": "PI_CODING_AGENT_DIR",
	}[p.Name] {
		return errors.New("unknown program environment setting")
	}
	return nil
}

// inherited returns just the approved option groups. Positional prompts,
// old session selectors and words after -- never become a new invocation.
func (p *ProgramPolicy) inherited(words []string) ([]string, string) {
	if len(p.Flags) == 0 {
		return nil, ""
	}
	var kept []string
	for i := 0; i < len(words); {
		start := i
		word := words[i]
		i++
		if word == "--" {
			break
		}
		if !strings.HasPrefix(word, "-") || word == "-" {
			continue
		}
		key, _, inline := strings.Cut(word, "=")
		flag, ok := p.Flags[key]
		if !ok {
			return nil, "flag_not_listed"
		}
		switch flag.Values {
		case "":
			if inline {
				return nil, "flag_value"
			}
		case "one":
			if !inline {
				if i == len(words) || strings.HasPrefix(words[i], "-") {
					return nil, "flag_value"
				}
				i++
			}
		case "optional", "many":
			if !inline {
				for i < len(words) && !strings.HasPrefix(words[i], "-") {
					i++
					if flag.Values == "optional" {
						break
					}
				}
				if flag.Values == "many" && i == start+1 {
					return nil, "flag_value"
				}
			}
		default:
			return nil, "flag_value"
		}
		if flag.Keep {
			kept = append(kept, words[start:i]...)
		}
	}
	return kept, ""
}

func (r trustRule) validRestart(reported, command []string) bool {
	if r.program == nil || len(r.program.Flags) == 0 {
		return slices.Equal(command, r.command(reported))
	}
	n := len(r.args) + 1
	if len(command) < n || !slices.Equal(command[:n], reported[:n]) || r.excluded(command[n:]) {
		return false
	}
	for _, word := range command[n:] {
		if !safeText(word) {
			return false
		}
	}
	suffix, reason := r.program.inherited(command[n:])
	return reason == "" && slices.Equal(suffix, command[n:])
}
