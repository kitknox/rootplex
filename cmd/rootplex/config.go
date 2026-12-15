package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/kitknox/rootplex/internal/cli"
	"github.com/kitknox/rootplex/internal/server"
	"github.com/kitknox/rootplex/internal/wire"
)

func checkConfig(out io.Writer, path string, args []string) error {
	asJSON, explicit, literal := false, false, false
	for _, arg := range args {
		switch {
		case !literal && arg == "--":
			literal = true
		case !literal && arg == "--json":
			asJSON = true
		case !literal && strings.HasPrefix(arg, "-") || explicit:
			return fmt.Errorf("usage: rootplex config check [FILE] [--json]")
		default:
			path, explicit = arg, true
		}
	}
	report, err := server.CheckConfig(path)
	if err != nil {
		_, statErr := os.Stat(path)
		report = server.M{"config": server.M{"exists": statErr == nil}, "diagnostics": []server.M{{"severity": "error", "source": path, "message": err.Error()}}}
	}
	config := report["config"].(server.M)
	r := server.M{"path": path, "exists": config["exists"], "settings_incomplete": err != nil}
	for _, k := range []string{"bindings", "removals", "modes"} {
		rows, _ := report[k].([]any)
		r[k] = len(rows)
	}
	actions, _ := report["actions"].([]any)
	if actions == nil {
		actions = []any{}
	}
	r["actions"] = actions
	for _, key := range []string{"diagnostics", "settings", "removed_settings", "resume_rules", "resume_rules_omitted"} {
		rows, _ := report[key].([]server.M)
		if rows == nil {
			rows = []server.M{}
		}
		r[key] = rows
	}
	if asJSON {
		if err := json.NewEncoder(out).Encode(r); err != nil {
			return err
		}
	} else {
		fmt.Fprintf(out, "Configuration  %s\n", wire.DisplayLine(path))
		if config["exists"] != true {
			fmt.Fprintln(out, "No configuration file found. Using defaults.")
		}
		fmt.Fprintf(out, "%d bindings, %d removals, %d modes, %d actions, %d settings\n", r["bindings"], r["removals"], r["modes"], len(actions), len(r["settings"].([]server.M)))
		rules := r["resume_rules"].([]server.M)
		fmt.Fprintf(out, "%d program resume rules\n", len(rules))
		for _, row := range rules {
			rule, _ := row["rule"].(server.M)
			source := fmt.Sprint(row["source"])
			if row["built_in"] == true {
				source = "built in"
			}
			var command []string
			words, _ := rule["command"].([]any)
			for _, word := range words {
				if match, ok := word.(server.M); ok {
					command = append(command, fmt.Sprintf("<%v>", match["match"]))
				} else {
					command = append(command, fmt.Sprint(word))
				}
			}
			if dir, ok := rule["dir"]; ok {
				command = append(command, fmt.Sprintf(" in %v", dir))
			}
			fmt.Fprintf(out, "  %s (%s)  %s\n", wire.DisplayLine(fmt.Sprint(row["name"])), wire.DisplayLine(source), wire.DisplayLine(strings.Join(command, " ")))
		}
		for _, row := range r["resume_rules_omitted"].([]server.M) {
			fmt.Fprintln(out, wire.DisplayLine(fmt.Sprintf("  %v omitted (%v)", row["name"], row["reason"])))
		}
		for _, d := range r["diagnostics"].([]server.M) {
			fmt.Fprintln(out, wire.DisplayLine(fmt.Sprintf("%v  %v  %v", d["severity"], d["source"], d["message"])))
		}
	}
	for _, d := range r["diagnostics"].([]server.M) {
		if d["severity"] == "error" {
			return cli.ExitError(1)
		}
	}
	return nil
}
