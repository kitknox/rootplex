package cli

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/kitknox/rootplex/internal/setup"
)

// Complete the final (possibly empty) word. Keep this path entirely local:
// pressing Tab must never start a server or connect to a saved host.
func candidates(words []string) []string {
	localServers := strings.Join(setup.LocalServers(), " ")
	topic, pending, cur := "", "", ""
	if n := len(words); n > 0 {
		cur = words[n-1]
		words = words[:n-1]
	}
	operands := 0
	for _, w := range words {
		switch {
		case pending != "":
			pending = ""
		case w == "--":
			return nil
		case strings.HasPrefix(w, "-"):
			if !strings.Contains(w, "=") && takesValue(w) {
				pending = w
			}
		case topic == "" && w == "help":
			continue
		case topic == "":
			topic = canonical(w)
		case len(children(topic)) > 0 && operands == 0:
			topic = canonical(topic + " " + w)
		default:
			operands++
		}
	}
	prefix := ""
	if name, _, eq := strings.Cut(cur, "="); eq && strings.HasPrefix(name, "--") {
		pending = name
		prefix = name + "="
	}
	var items []string
	switch {
	case pending != "":
		values := map[string]string{
			"--server":    localServers,
			"-S":          localServers,
			"--format":    "text html vt",
			"--shell":     "none",
			"--split":     "right left above below",
			"--direction": "horizontal vertical",
			"--origin":    "cli api key palette",
			"--color":     "auto always never",
		}
		if topic == "send-key" {
			values["--action"] = "press release repeat"
			values["-a"] = values["--action"]
		}
		if strings.HasPrefix(topic, "skill ") {
			values["--agent"] = strings.Join(skillAgents, " ")
		}
		if prefix != "" && !takesValue(pending) {
			values[pending] = "true false"
		}
		items = strings.Fields(values[pending])
	case strings.HasPrefix(cur, "-"):
		for _, flag := range strings.Fields(globalFlags + " " + commands[topic].flags) {
			items = append(items, "--"+flag)
			if short := shortFlags[flag]; short != "" {
				items = append(items, "-"+short)
			}
		}
	case topic == "completion":
		items = strings.Fields("bash zsh fish powershell nu")
	case topic == "use" && operands == 0:
		items = strings.Fields("default " + localServers)
	case topic == "focus" || topic == "block focus":
		items = strings.Fields("left right up down next prev previous")
	case topic == "window focus":
		items = strings.Fields("next prev previous")
	case topic == "move" && operands <= 1:
		items = strings.Fields("right left above below")
	case topic == "server rex" && operands == 0:
		items = strings.Fields("on off status")
	case topic == "server tailscale":
		items = strings.Fields("status on off pair enable disable login logout rename")
	case topic == "server pairing":
		items = strings.Fields("status open close confirm reject remove")
	case topic == "send-key":
		items = strings.Fields("enter escape backspace delete left right up down tab home end ctrl+c ctrl+d ctrl+z")
	default:
		items = children(topic)
	}
	var result []string
	for _, entry := range items {
		if strings.HasPrefix(prefix+entry, cur) {
			result = append(result, prefix+entry)
		}
	}
	slices.Sort(result)
	return slices.Compact(result)
}

func completion(shell string) error {
	switch shell {
	case "bash":
		fmt.Print(`_rootplex() {
    local item
    COMPREPLY=()
    while IFS= read -r item; do
        COMPREPLY+=("$item")
    done < <(rootplex completion candidates -- "${COMP_WORDS[@]:1:COMP_CWORD}")
}
complete -o default -F _rootplex rootplex
`)
	case "zsh":
		fmt.Print(`#compdef rootplex
_rootplex() {
    local -a suggestions
    suggestions=("${(@f)$(rootplex completion candidates -- "${words[@]:1:$((CURRENT-1))}")}")
    if [[ -n $suggestions[1] ]]; then
        compadd -- "${suggestions[@]}"
    else
        _files
    fi
}
if [[ $funcstack[1] == _rootplex ]]; then
    _rootplex "$@"
else
    compdef _rootplex rootplex
fi
`)
	case "fish":
		fmt.Print(`function __rootplex_candidates
    set -l argv_words (commandline -opc)
    command rootplex completion candidates -- $argv_words[2..-1] (commandline -ct | string collect --allow-empty)
end
complete -c rootplex -a '(__rootplex_candidates)'
`)
	case "powershell":
		fmt.Print(`Register-ArgumentCompleter -Native -CommandName rootplex -ScriptBlock {
    param($wordToComplete, $commandAst, $cursorPosition)
    $parts = @($commandAst.CommandElements | Select-Object -Skip 1 | ForEach-Object { $_.Extent.Text })
    if ($wordToComplete.Length -eq 0) { $parts += '' }
    rootplex completion candidates -- @parts
}
`)
	case "nu":
		fmt.Printf("def 'nu-complete rootplex' [] { [%s] }\nexport extern rootplex [command?: string@'nu-complete rootplex', ...args: string]\n", strings.Join(children(""), " "))
	default:
		return errors.New("choose bash, zsh, fish, powershell or nu")
	}
	return nil
}
