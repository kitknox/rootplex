package cli

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/kitknox/rootplex/internal/setup"
)

// The help and completion paths share the same command names and flag sets.
// They must also run before the first server connection.
type commandInfo struct {
	operands, summary, flags string
}

const (
	paneFlags   = "session window block "
	listFlags   = "json quiet short"
	launchFlags = "cwd shell interactive keep-open env json"
	runFlags    = paneFlags + "split ratio label focus wait " + launchFlags
	globalFlags = "help server client account timeout autostart verbose color"
)

const useHelp = `Run rootplex use to show the active server, its address and the source of the
selection. Choose a local server by name to save it across terminals. Run
rootplex use default to clear the preference. All three operations work offline.

Pass -S NAME to select a local socket for one command. The -S flag takes priority
over ROOTPLEX_SERVER, which overrides the saved preference.`

var commands = map[string]commandInfo{
	"sim pointer":           {"move X Y | hide", "Position or disconnect the iPad pointer (auto-hide after 1m).", "device"},
	"sim hover":             {"[X Y]", "Hover on iPad for a duration (default 1s).", "device duration id label modifiers"},
	"sim click":             {"[X Y]", "Click with the iPad pointer.", "device id label modifiers count"},
	"sim longpress":         {"[X Y]", "Hold a point (default 1s).", "device display duration id label"},
	"sim drag":              {"X Y END_X END_Y", "Hold then drag (defaults 500ms each).", "device display hold duration modifiers pointer"},
	"sim pinch":             {"X Y START_RADIUS END_RADIUS", "Pinch or spread two fingers around a center.", "device display duration"},
	"sim twist":             {"X Y RADIUS DEGREES", "Rotate two fingers clockwise around a center.", "device display duration"},
	"sim gesture":           {"JSON", "Play synchronized paths as [[[x,y],...],...] in pixels.", "device display duration hold"},
	"sim key":               {"CHORD", "Send a key or shortcut such as cmd+a or return.", "device"},
	"sim paste":             {"TEXT", "Paste text via the simulator clipboard.", "device"},
	"sim clear":             {"", "Select all and delete in the focused field.", "device"},
	"sim hardware-keyboard": {"on|off", "Connect or disconnect the hardware keyboard (on/off).", "device"},
	"sim inspect":           {"", "Print the frontmost accessibility tree as JSON.", "device display"},
	"sim find":              {"", "Find exact matches in the accessibility tree as JSON.", "device display id label"},
	"sim wait":              {"", "Wait for an element or a stable display (default 10s).", "device display id label gone for"},
	"sim record":            {"PATH", "Record video until Ctrl+C or a duration elapses.", "device duration"},
	"sim terminate":         {"BUNDLE_ID", "Stop an app.", "device"},
	"sim relaunch":          {"BUNDLE_ID [-- ARG...]", "Restart an app with optional arguments.", "device env"},
	"sim uninstall":         {"BUNDLE_ID", "Remove an app and its data.", "device"},
	"sim appearance":        {"[light/dark]", "Read or change appearance.", "device"},
	"sim content-size":      {"[SIZE]", "Read or change Dynamic Type size.", "device"},
	"sim location":          {"clear/set LAT,LON", "Set or clear simulated location.", "device"},
	"sim privacy":           {"grant/revoke/reset SERVICE BUNDLE_ID", "Manage an app permission.", "device"},
	"sim push":              {"BUNDLE_ID PATH", "Deliver an APNs JSON payload.", "device"},
	"sim biometrics":        {"status/enable/disable/success/failure", "Control biometric enrollment or authentication.", "device"},
	"sim shake":             {"", "Simulate shaking the device.", "device"},
	"sim orientation":       {"[get/portrait/portraitUpsideDown/landscapeLeft/landscapeRight]", "Inspect or set device orientation.", "device"},
	"sim logs":              {"[PREDICATE]", "Stream simulator unified logs with an optional predicate.", "device"},
	"sim crashes":           {"[REPORT]", "List simulator crash reports or print one by filename.", "device"},
	"sim contrast":          {"[enabled/disabled]", "Read or change increased contrast.", "device"},
	"sim apps":              {"", "List installed applications.", "device"},
	"sim memory-warning":    {"", "Simulate a memory warning.", "device"},
	"sim on":                {"", "Enable Xcode simulator support for this user on this Mac.", "json"},
	"sim off":               {"", "Disable Xcode simulator support for this user.", "json"},
	"sim status":            {"", "Show whether local simulator support is enabled.", "json"},
	"sim standby":           {"show|hide|status|SECONDS", "Control StandBy when supported by the current pose.", "device"},
	"sim openurl":           {"URL", "Open a URL on the device.", "device"},
	"sim launch":            {"BUNDLE_ID [-- ARG...]", "Launch an installed app.", "device env"},
	"sim install":           {"APP", "Install a simulator .app bundle.", "device"},
	"sim type":              {"TEXT", "Send text (Unicode uses clipboard paste) to the device.", "device"},
	"sim keyboard":          {"", "Toggle the on-screen keyboard.", "device"},
	"sim lock":              {"", "Press the lock button.", "device"},
	"sim home":              {"", "Show the Home Screen.", "device"},
	"sim swipe":             {"X Y END_X END_Y", "Swipe between pixel coordinates.", "device display duration"},
	"sim tap":               {"[X Y]", "Tap a pixel or one element selected by --id or --label.", "device display count id label"},
	"sim screenshot":        {"[PATH]", "Write a PNG to PATH or standard output.", "device display crop scale points"},
	"sim displays":          {"", "Show simulator screens and their pixel dimensions.", "device display json"},
	"sim rotate":            {"left|right", "Rotate the simulated device one quarter turn.", "device"},
	"sim fold":              {"closed|partial|open|get|DEGREES", "Read or set the Duo hinge between 0 and 180 degrees.", "device"},
	"sim boot":              {"[DEVICE]", "Boot a device without opening a pane and wait until it is ready.", "device"},
	"sim shutdown":          {"[DEVICE]", "Shut down a running device, or every one with --all.", "device all"},
	"sim restart":           {"[DEVICE]", "Shut down and boot a running device, then wait until it is ready.", "device"},
	"sim view":              {"[DEVICE]", "Run the interactive simulator in this terminal. Ctrl-Q exits.", "device display"},
	"sim open":              {"[DEVICE]", "Open an unfocused float in the calling pane's window. Use --split right or --window for a different placement.", "device display session block float new-window split ratio focus json"},
	"sim ls":                {"", "List available iOS devices.", "json"},
	"sim":                   {"COMMAND", "Control iOS simulators on this Mac without activating Device Hub.", ""},
	"attach":                {"[SESSION]", "Use an interactive terminal session. The default prefix is Ctrl+B.", "session target read-only"},
	"new":                   {"[LABEL] [-- COMMAND...]", "Start a session with one terminal. Omit LABEL for a random name.", "window " + launchFlags},
	"ls":                    {"", "List sessions in display order.", listFlags},
	"run":                   {"-- COMMAND...", "Run a command in a new window, or beside a pane with --split.", runFlags},
	"split":                 {"[-- COMMAND...]", "Split the active pane. The new terminal appears on the right by default.", runFlags},
	"send":                  {"[TEXT]", "Type text literally. With no argument, read standard input.", paneFlags + "submit"},
	"send-key":              {"KEY...", "Send keystrokes such as enter, ctrl+c or shift+left.", paneFlags + "action"},
	"capture":               {"", "Print the terminal screen and its scrollback, ending with a newline.", paneFlags + "format trim unwrap"},
	"focus":                 {"TARGET|DIRECTION", "Select a block, window or adjacent pane.", "session window wrap"},
	"zoom":                  {"[BLOCK]", "Toggle a pane between its usual size and the whole window.", paneFlags + "on off"},
	"move":                  {"[BLOCK] DIRECTION ANCHOR", "Place a pane beside the anchor. Use left, right, above or below.", "session window ratio"},
	"swap":                  {"BLOCK OTHER", "Exchange two panes in the same session.", "session window"},
	"resize":                {"[BLOCK]", "Set the pane percentage with --ratio, or specify both terminal grid dimensions.", paneFlags + "ratio direction columns rows"},
	"kill":                  {"SESSION...", "Close sessions and their terminals.", ""},
	"session":               {"COMMAND", "Create, inspect and arrange sessions.", ""},
	"session inspect":       {"[SESSION]", "Show the windows and layout of a session.", "json"},
	"session rename":        {"[SESSION] LABEL", "Change the session label.", ""},
	"session move":          {"[SESSION]", "Reorder a session. Choose one of --index, --before or --after.", "index before after"},
	"window":                {"COMMAND", "Manage windows in a session.", ""},
	"window new":            {"[LABEL] [-- COMMAND...]", "Create a window containing a terminal.", "session focus " + launchFlags},
	"window ls":             {"", "List windows in display order. For JSON, select a single session.", "session all " + listFlags},
	"window inspect":        {"[WINDOW]", "Show the window's layers and layout.", "session json"},
	"window focus":          {"WINDOW|next|previous", "Select a window by name, ID or order.", "session wrap"},
	"window rename":         {"[WINDOW] LABEL", "Change the window label.", "session"},
	"window move":           {"[WINDOW]", "Change the window order or send it to another session.", "session index before after to focus"},
	"window close":          {"WINDOW...", "Close windows and the blocks they contain.", "session"},
	"block":                 {"COMMAND", "Manage terminals and other blocks.", ""},
	"block new":             {"FLAVOR", "Create a detached block. See rootplex block types for available flavors.", "session label options json"},
	"block ls":              {"", "List blocks by session and window number. For JSON, select a single session.", "session window all " + listFlags},
	"block types":           {"", "Show the block creators available on the server.", "json"},
	"block inspect":         {"[BLOCK]", "Describe the block and its creator.", "session window json"},
	"block focus":           {"BLOCK|DIRECTION", "Select a block by name, ID or direction.", "session window wrap"},
	"block rename":          {"[BLOCK] LABEL", "Change the block label.", "session window"},
	"block call":            {"METHOD [JSON|@FILE|-]", "Invoke a block method with a JSON object.", paneFlags},
	"block stream":          {"BLOCK [DATA_REF]", "Write data frames to stdout. The default stream is the terminal.", "session window subprotocol"},
	"block close":           {"BLOCK...", "Close one or more blocks.", "session window"},
	"client":                {"COMMAND", "Inspect connections and client actions.", ""},
	"client ls":             {"", "List connected clients. Use --all to include command-line tools.", "session all " + listFlags},
	"client inspect":        {"[CLIENT]", "Show a client's details and actions. With no selector, use the sole connected app.", "json"},
	"actions":               {"", "List actions available to the server or selected client.", "json"},
	"do":                    {"(ACTION|FILE.lua|-|-e CODE) [KEY=VALUE...]", "Invoke an action or run Lua. Use - to read Lua from stdin.", "session block eval action args origin all for fail-fast json"},
	"open":                  {"URL|PATH...", "Open links or files using a connected app.", "session block"},
	"cp":                    {"SOURCE... DEST", "Copy between this machine and the server. Use :path or host:path on the remote side.", "session recursive progress"},
	"forward":               {"COMMAND", "Forward a TCP port, Unix socket or SSH agent.", ""},
	"forward ls":            {"", "Show live forwards.", "session all " + listFlags},
	"forward new":           {"(-L SPEC|-R SPEC)...", "Forward [bind:]port:host:port. Unix socket paths can replace either endpoint.", "session local remote"},
	"forward open":          {"URL|[HOST:]PORT|BLOCK", "Expose a server service locally and open its address.", "session bind port url-only"},
	"forward share":         {"URL|[HOST:]PORT", "Make a local service available on the server.", "session bind port"},
	"forward ssh-agent":     {"", "Expose the local SSH agent in a session.", "session agent"},
	"forward close":         {"[FORWARD...]", "Close selected forwards.", "session all orphaned"},
	"events":                {"", "Follow server activity. Use --json for one JSON object per line.", "session all json for"},
	"wait":                  {"TARGET", "Wait for a session, window or block to close. A terminal returns its child status.", "session window for json"},
	"api":                   {"COMMAND", "Explore and call the control API.", ""},
	"api ls":                {"", "List methods and their purposes.", "quiet json"},
	"api describe":          {"METHOD", "Show the method's request and response details.", "json"},
	"api call":              {"METHOD [JSON|@FILE|-]", "Send a JSON object inline, from a file or from stdin.", "session"},
	"use":                   {"[default|rootplex|rex]", useHelp, ""},
	"hosts":                 {"[COMMAND]", "Manage named endpoints. With no arguments, list hosts.", "json"},
	"hosts ls":              {"", "List saved servers.", listFlags},
	"hosts add":             {"LABEL ENDPOINT...", "Save one or more addresses under a name.", "icon json"},
	"hosts edit":            {"LABEL", "Change a host's name, endpoints or icon.", "label endpoint icon json"},
	"hosts remove":          {"LABEL", "Forget a host.", "json"},
	"hosts check":           {"[LABEL...]", "Check whether saved endpoints accept a connection.", "json"},
	"whoami":                {"", "Show the current identity, server and terminal context.", "json"},
	"keymap":                {"", "Show key sequences, modes and diagnostics. Errors return status 1.", "request json"},
	"skill":                 {"COMMAND", "Manage the local rootplex guide for coding agents.", ""},
	"skill status":          {"", "Check guide and hook installation.", "project agent json"},
	"skill setup":           {"", "Install the guide for selected agents.", "project agent dry-run force session-naming hooks json"},
	"skill remove":          {"", "Remove managed guides and hooks.", "project agent dry-run json"},
	"skill show":            {"", "Print the guide. Use --agent agy for Antigravity hook JSON or --agent claude to read a SessionStart hook from stdin.", "agent"},
	"login-server":          {"", "Run the multi-account gateway.", "listen accounts runtime-root"},
	"config":                {"COMMAND", "Check or reload Lua configuration.", ""},
	"config check":          {"[FILE]", "Validate a configuration without loading it into the server.", "json"},
	"config reload":         {"", "Reload the running server's configuration.", "json"},
	"server":                {"COMMAND", "Start, inspect or stop the server.", ""},
	"server run":            {"", "Run the server in the foreground.", "listen extra-listen socket-mode state-dir config restore exit-empty allow-anonymous websocket-origin-pattern tailnet-allow-identified tailnet-deny-self"},
	"server start":          {"", "Start the server in the background.", "listen extra-listen socket-mode state-dir config restore exit-empty allow-anonymous websocket-origin-pattern tailnet-allow-identified tailnet-deny-self"},
	"server rex":            {"[on [--local-only]|off|status]", "Share sessions on the Rex socket and with your Tailscale devices on port 7297. Changes persist across starts.", "json local-only"},
	"server status":         {"", "Report server status.", "json"},
	"server stop":           {"", "Ask the server to shut down.", "if-idle"},
	"server logs":           {"", "Print the server log.", "lines all follow state-dir"},
	"server install":        {"", "Register the per-user service.", "user dry-run json"},
	"server uninstall":      {"", "Remove the per-user service.", "user dry-run json"},
	"server tailscale":      {"[status|on|off|pair|enable|disable|login|logout|rename]", "Control the optional embedded tailnet service.", ""},
	"server pairing":        {"[status|open|close|confirm|reject|remove]", "Manage device pairing.", ""},
	"terminfo":              {"COMMAND", "Manage the terminal capability entry.", ""},
	"terminfo program":      {"[rex|rootplex|default]", "Show or save TERM_PROGRAM for new panes.", ""},
	"terminfo status":       {"", "Check terminal capabilities.", "json"},
	"terminfo show":         {"", "Print the terminal capability entry.", ""},
	"terminfo setup":        {"", "Set up terminal capabilities and SSH integration.", "entry-only dry-run json"},
	"terminfo remove":       {"", "Remove managed terminal capabilities.", "dry-run json"},
	"completion":            {"SHELL", "Generate a script for bash, zsh, fish, powershell or nu.", ""},
	"upgrade":               {"", "Show how to upgrade this executable and compare the default local server. No downloads or changes by default.", "restart-idle"},
	"version":               {"", "Print the CLI version and API revision.", "json"},
	"help":                  {"[COMMAND [SUBCOMMAND]]", "Show help without contacting the server.", ""},
}

var aliases = map[string]string{
	"a": "attach", "attach-session": "attach",
	"list": "ls", "session ls": "ls", "session new": "new", "session kill": "kill",
	"fwd": "forward", "block send": "send", "block send-key": "send-key", "block capture": "capture",
	"block zoom": "zoom", "block move": "move", "block swap": "swap",
}

func canonical(topic string) string {
	if topic == "fwd" || strings.HasPrefix(topic, "fwd ") {
		topic = "forward" + topic[3:]
	}
	if strings.HasSuffix(topic, " list") {
		topic = strings.TrimSuffix(topic, " list") + " ls"
	}
	if to, ok := aliases[topic]; ok {
		return to
	}
	return topic
}

func children(topic string) []string {
	var entries []string
	prefix := ""
	if topic != "" {
		prefix = topic + " "
	}
	add := func(name string) {
		if sub, ok := strings.CutPrefix(name, prefix); ok && !strings.Contains(sub, " ") {
			entries = append(entries, sub)
		}
	}
	if topic == "sim" && !setup.SimulatorEnabled() {
		return []string{"off", "on", "status"}
	}
	for k := range commands {
		add(k)
	}
	for k := range aliases {
		add(k)
	}
	if topic != "" && slices.Contains(entries, "ls") {
		entries = append(entries, "list")
	}
	slices.Sort(entries)
	return entries
}

func (o options) topic() string {
	if o.command == "forward" || o.command == "fwd" {
		return canonical(strings.TrimSpace(o.command + " " + o.arg(0)))
	}
	return canonical(o.command)
}

func (o options) offline() bool {
	if o.command == "sim" || strings.HasPrefix(o.command, "sim ") && o.command != "sim open" {
		return true
	}
	switch o.command {
	case "", "completion", "version", "upgrade", "help", "use", "skill", "session", "window", "block", "client", "api":
		return true
	}
	if o.on("help") || strings.HasPrefix(o.command, "skill ") || o.topic() == "forward" {
		return true
	}
	_, known := commands[o.topic()]
	return !known
}

func NeedsServer(args []string) bool {
	o, err := parse(args)
	return err == nil && !o.offline() && (o.command != "sim open" || setup.SimulatorEnabled())
}

const helpWidth = 80

// printEntry prints a name and its description in two columns. A name wider
// than its column moves the description to the next line.
func printEntry(width int, name, help string) {
	indent := strings.Repeat(" ", width+4)
	line := fmt.Sprintf("  %-*s  ", width, name)
	if utf8.RuneCountInString(name) > width {
		fmt.Println("  " + name)
		line = indent
	}
	empty := true
	for _, word := range strings.Fields(help) {
		if !empty && utf8.RuneCountInString(line)+1+utf8.RuneCountInString(word) > helpWidth {
			fmt.Println(line)
			line, empty = indent, true
		}
		if !empty {
			line += " "
		}
		line += word
		empty = false
	}
	fmt.Println(strings.TrimRight(line, " "))
}

func printUsage() {
	for line := range strings.Lines(usage) {
		if name, help, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "\t"); ok {
			printEntry(33, name, help)
		} else {
			fmt.Print(line)
		}
	}
}

func Help(args []string) error {
	var path []string
	skip := false
	for _, raw := range args {
		if skip {
			skip = false
			continue
		}
		if raw == "--" {
			break
		}
		if strings.HasPrefix(raw, "-") {
			if !strings.Contains(raw, "=") {
				skip = takesValue(raw)
			}
			continue
		}
		if len(path) == 0 && raw == "help" {
			continue
		}
		if len(path) > 0 && len(children(canonical(strings.Join(path, " ")))) == 0 {
			break
		}
		path = append(path, raw)
	}
	title := strings.Join(path, " ")
	if title == "" {
		printUsage()
		fmt.Println("\nConnection and general options")
		printFlags("", globalFlags)
		fmt.Println("\nRun rootplex help COMMAND for syntax and options.")
		return nil
	}
	topic := canonical(title)
	spec, ok := commands[topic]
	if !ok {
		return usageError{fmt.Errorf("unknown command %q, see rootplex help", title)}
	}
	fmt.Printf("rootplex %s [options]\n\n%s\n", strings.TrimSpace(title+" "+spec.operands), spec.summary)
	if names := children(topic); len(names) > 0 {
		fmt.Println("\nCommands")
		width := 15
		for _, name := range names {
			width = max(width, len(name))
		}
		for _, name := range names {
			if name == "list" {
				continue
			}
			printEntry(width, name, commands[canonical(topic+" "+name)].summary)
		}
	}
	if spec.flags != "" {
		fmt.Println("\nOptions")
		printFlags(topic, spec.flags)
	}
	fmt.Println("\nConnection and general options")
	printFlags(topic, globalFlags)
	return nil
}

// Each entry starts with the value placeholder, or a space for a switch.
var descriptions = map[string]string{
	"modifiers":       "KEYS Hold shift, option, control or command (combine with +) with iPad pointer input",
	"pointer":         " Drag with the iPad pointer (implied by --modifiers)",
	"duration":        "DURATION Gesture or recording time (e.g. 500ms)",
	"hold":            "DURATION Hold before moving",
	"count":           "N Number of taps or clicks (1–10)",
	"id":              "IDENTIFIER Exact accessibility identifier",
	"gone":            " Wait for all matches to disappear",
	"crop":            "X,Y,W,H Crop screenshot in pixels",
	"scale":           "FACTOR Resize the screenshot",
	"points":          " Output at one pixel per point",
	"device":          "UDID Select a device by name or UDID",
	"display":         "SCREEN Follow the active screen (auto) or pin outer or inner",
	"float":           " Open a floating simulator (default)",
	"new-window":      " Open in a dedicated window (also --window)",
	"target":          "SESSION Attach to a session by label or ID",
	"read-only":       " Watch without sending terminal input",
	"host-label":      "HOST Choose a saved server",
	"follow":          " Watch for new log lines",
	"lines":           "N Display the last N lines",
	"help":            " Show command help",
	"server":          "ENDPOINT Select a local server name, host label, socket path or URL",
	"account":         "NAME Select an account on the login server",
	"client":          "CLIENT Select an app by name or ID",
	"timeout":         "DURATION Set a connection and request timeout (default 10s)",
	"autostart":       " Start the default local server when missing (default true)",
	"verbose":         " Enable diagnostic output",
	"color":           "WHEN Color table headers (auto, always or never)",
	"session":         "SESSION Select a session by label or ID",
	"window":          "WINDOW Select a window by label or ID",
	"block":           "BLOCK Select a block by label or ID",
	"cwd":             "DIR Start the process in DIR on the server",
	"shell":           "SHELL Choose the shell, or none to execute directly",
	"env":             "NAME[=VALUE] Copy or set a terminal environment variable. Repeatable",
	"interactive":     " Read interactive shell configuration",
	"keep-open":       " Retain the terminal when the command exits",
	"wait":            " Wait for the child and return its exit status",
	"json":            " Print structured JSON",
	"quiet":           " Print only IDs or method names",
	"short":           " Abbreviate IDs. Use --short=false for full IDs",
	"split":           "DIRECTION Place the new pane left, right, above or below",
	"ratio":           "PCT Set the percentage for this pane (default 50)",
	"direction":       "AXIS Choose a horizontal or vertical split",
	"columns":         "N Set terminal width in cells",
	"rows":            "N Set terminal height in cells",
	"label":           "TEXT Set the display label",
	"focus":           " Activate the new window or pane (default true)",
	"action":          "NAME Select an action defined by the script",
	"format":          "FORMAT Use text, vt or html (default text)",
	"trim":            " Drop trailing spaces and blank lines",
	"submit":          " Paste and press Enter atomically (API 35+)",
	"unwrap":          " Join lines split by terminal wrapping",
	"wrap":            " Continue from the opposite edge",
	"on":              " Enable zoom",
	"off":             " Disable zoom",
	"index":           "N Place at position N, starting at 1",
	"before":          "TARGET Insert before TARGET",
	"after":           "TARGET Insert after TARGET",
	"to":              "SESSION Transfer to a different session",
	"all":             " Include every session",
	"options":         "JSON Supply creator options inline, as @FILE or with - for stdin",
	"subprotocol":     "NAME Select the WebSocket data protocol",
	"eval":            "CODE Run inline Lua",
	"args":            "JSON Supply arguments inline, as @FILE or with - for stdin",
	"origin":          "ORIGIN Set the action source to cli, api, palette or key",
	"for":             "DURATION Listen for a bounded interval, such as 5s or 10m",
	"fail-fast":       " Stop on the first Lua event handler error",
	"recursive":       " Include directory trees",
	"progress":        " Report transfer progress",
	"local":           "SPEC Listen here and connect from the server. Repeatable",
	"remote":          "SPEC Listen on the server and connect from here. Repeatable",
	"bind":            "ADDRESS Bind a local address (default 127.0.0.1)",
	"port":            "PORT Choose a listening port. Zero selects an available port",
	"url-only":        " Print the URL and skip launching the browser",
	"agent":           "AGENT Choose agy, claude, codex, opencode or pi. Repeatable",
	"orphaned":        " Close forwards with no active owner",
	"icon":            "NAME Set the host icon",
	"endpoint":        "URL Replace host addresses. Repeatable",
	"request":         "FILE Read the keymap request from FILE or - for stdin",
	"project":         " Use the current project instead of the account",
	"dry-run":         " Preview changes without writing files",
	"force":           " Replace an existing unmanaged guide",
	"session-naming":  " Include session naming guidance in the skill",
	"hooks":           " Install an optional session-start hook for supported agents",
	"runtime-root":    "DIR Select the private runtime directory",
	"accounts":        "FILE Read the account map from FILE",
	"listen":          "ADDRESS Bind a server endpoint",
	"config":          "FILE Read Lua configuration from FILE",
	"state-dir":       "DIR Store server state in DIR",
	"restore":         " Save and restore sessions (default true)",
	"exit-empty":      " Shut down when no sessions or clients remain",
	"allow-anonymous": " Allow unauthenticated TCP clients full shell access",
	"local-only":      " Share only the local Rex socket",
	"restart-idle":    "MODE Restart an older idle default server (manual or service). Use manual only for a standard background server without custom flags.",
	"if-idle":         " Stop only when the server is idle",
	"user":            " Manage the service for this account",
	"entry-only":      " Skip changes to SSH configuration",

	"extra-listen":             "ADDRESS Bind another endpoint (repeatable)",
	"socket-mode":              "MODE Set Unix socket permissions (default 0600). Group access grants full administration",
	"websocket-origin-pattern": "PATTERN Allow an additional browser origin (repeatable)",
	"tailnet-allow-identified": " Allow other identified nodes on host Tailscale listeners",
	"tailnet-deny-self":        " Reject this host's own node on tailnet and tailnet-serve listeners",
}

var shortFlags = map[string]string{
	"target": "t", "read-only": "r",
	"help": "h", "server": "S", "client": "C", "verbose": "v", "session": "s", "window": "w", "block": "b",
	"quiet": "q", "all": "A", "cwd": "c", "action": "a", "eval": "e", "recursive": "r", "local": "L", "remote": "R", "bind": "b", "port": "p",
}

// TakesValue tells the global parser when to preserve the next argument,
// even if that argument looks like a global flag.
func TakesValue(flag string) bool {
	switch flag {
	case "--hostname", "--device-id", "--name", "--control-url", "--advertise-tag", "--auth-key-file",
		"--tailscale-hostname", "--tailscale-control-url", "--tailscale-advertise-tag", "--tailscale-auth-key-file",
		"--tailscaled-socket", "--log-format", "--log-level", "--log-max-size", "--extra-listen", "--socket-mode",
		"--websocket-origin-pattern", "--block-dir", "--max-sessions", "--max-windows", "--max-panes", "--max-blocks", "-n":
		return true
	}
	return takesValue(flag)
}

func takesValue(flag string) bool {
	name := strings.TrimLeft(flag, "-")
	if len(name) == 1 {
		for long, short := range shortFlags {
			if name == short {
				name = long
				break
			}
		}
	}
	return descriptions[name] != "" && !strings.HasPrefix(descriptions[name], " ")
}

func printFlags(topic, names string) {
	for _, key := range strings.Fields(names) {
		desc := descriptions[key]
		switch topic + " " + key {
		case "sim hover label", "sim click label", "sim tap label", "sim longpress label", "sim find label", "sim wait label":
			desc = "TEXT Match the exact accessibility label"
		case "sim wait for":
			desc = "DURATION Maximum wait (default 10s)"
		case "sim shutdown all":
			desc = " Shut down every running iOS simulator"
		case "server logs all":
			desc = " Display the full log"
		case "new window":
			desc = "LABEL Name the first window"
		case "send-key action":
			desc = "ACTION Send only a press, repeat or release"
		case "forward ssh-agent agent":
			desc = "PATH Connect to this agent socket instead of SSH_AUTH_SOCK"
		case "forward close all":
			desc = " Close all session forwards"
		case "client ls all":
			desc = " Include command-line clients"
		case "window move focus":
			desc = " Select the transferred window in its new session"
		case "events all", "do all":
			desc = " Receive events from all sessions and clients"
		}
		arg, help, _ := strings.Cut(desc, " ")
		flag := "    --" + key
		if s := shortFlags[key]; s != "" {
			flag = "-" + s + ", --" + key
		}
		printEntry(26, strings.TrimRight(flag+" "+arg, " "), help)
	}
}
