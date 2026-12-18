package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html/template"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/kitknox/rootplex/internal/wire"
)

// Control keys are complete method names. Creator methods are indexed by
// their short names so the same summary can appear on the individual block.
var summaries = map[string]string{
	"server.plugin_restart":          "Reload a local block plugin.",
	"input":                          "Queue text, paste and key parts as one terminal write.",
	"drop":                           "Paste file paths into the terminal after receiving any requested files.",
	"block.close":                    "Close a block by ID or close the focused block of a window. Set undoable_for_secs (maximum 600) to keep it briefly for recovery.",
	"block.event":                    "Deliver a key, paste, focus, mouse or wheel event directly to the block, bypassing client key bindings.",
	"block.method":                   "Call a block method by its short name. Put the method's own parameters in args.",
	"block_creator.list":             "Discover the block creators on this host, including their flavors, options, methods and event types.",
	"client.action":                  "Run a configured action or block operation and collect its result and any actions queued for the caller.",
	"client.inspect":                 "Look up one client and the actions it has registered.",
	"client.key":                     "Try the client's key bindings first. Unhandled keys go to the specified or focused block, except wheel steps. Send wheel input to programs with block.event. The handled flag reports whether a binding took the key.",
	"client.keymap":                  "Combine client defaults and overrides with server bindings and report the resulting actions, modes and diagnostics.",
	"client.list":                    "List clients and their connection states. Filter by session or client kind.",
	"client.perform":                 "Ask a connected client to perform an action and wait for its reply within the specified timeout.",
	"client.reply":                   "Finish a pending client call by returning a result or an error with its call_id.",
	"client.set_label":               "Change how this client appears in client lists.",
	"client.set_script":              "Replace the scripts associated with this connection and inspect their bindings and diagnostics.",
	"client.undo_close":              "Restore the most recent eligible closure for this client and return the restored resource IDs.",
	"data.connect":                   "Issue a short-lived, single-use ticket for a block's data stream.",
	"focus_history.reverse":          "Revisit an earlier focus location. Use the returned cursor to continue through the history.",
	"help.all":                       "Read the API catalog available to this connection, including request and response schemas.",
	"hosts.list":                     "Read the saved hosts and the hash of the current host list.",
	"hosts.put":                      "Save a named host and its endpoints. Supply the existing ID to update a host.",
	"hosts.remove":                   "Delete a host by ID and report whether the list changed.",
	"server.apple.grant_file_access": "Check which absolute paths are readable and try any supplied macOS file grants for inaccessible paths.",
	"server.apple.privacy_status":    "Check the server's macOS privacy permissions without requesting access.",
	"server.config_reload":           "Reload the local configuration and return its generation and diagnostics.",
	"server.pairing.close":           "Stop accepting new pairing requests.",
	"server.pairing.confirm":         "Approve a pending device after verifying its identity.",
	"server.pairing.open":            "Open a pairing invitation and return a link to share privately with the intended device.",
	"server.pairing.reject":          "Decline a pending pairing request by device ID.",
	"server.pairing.remove":          "Revoke a previously paired device's access.",
	"server.rex":                     "Inspect or change the persistent Rex socket and same-owner Tailscale listeners without restarting the server.",
	"server.status":                  "Inspect the running instance, listeners, session count, configuration and network status.",
	"server.stop":                    "Shut down the server. Set if_idle to refuse shutdown while sessions or other clients remain.",
	"server.tailscale.disable":       "Disconnect the embedded Tailscale node and keep its enrollment for later use.",
	"server.tailscale.enable":        "Bring the embedded Tailscale node online or update who can connect to it.",
	"server.tailscale.login":         "Start interactive Tailscale sign-in for an enabled node.",
	"server.tailscale.logout":        "Sign the embedded node out of Tailscale and disable it.",
	"server.tailscale.rename":        "Set a new hostname for the enabled Tailscale node.",
	"server.version":                 "Read the server build version, platform and API revision.",
	"server.whoami":                  "Identify the server account and the identity associated with this connection.",
	"session.attach":                 "Attach this client to one session and return its current view.",
	"session.attach_all":             "Subscribe to events across sessions and return the ordered session list. Attach individually for ownership and data access.",
	"session.bootstrap":              "Subscribe to events, inspect the server and attach to the selected sessions in one call. Optionally request data tickets for matching blocks.",
	"session.close_layer":            "Close a floating layer and the blocks it contains.",
	"session.close_window":           "Close a window and all its panes. Omit window_id to use the active window.",
	"session.create":                 "Create a session with optional initial windows. A session can start empty.",
	"session.describe_block":         "Inspect a block's placement and the methods and events supported by its creator.",
	"session.destroy":                "Close a session and its blocks. Request an undoable closure to allow brief recovery.",
	"session.detach":                 "Stop this client's attachment to a session and release its ownership claims there.",
	"session.detach_block":           "Remove a block from the window layout while keeping it running in the session.",
	"session.disown_block":           "Withdraw ownership claims on the selected blocks, allowing other clients to take over.",
	"session.float_block":            "Place a block in its own floating layer at the requested bounds.",
	"session.focus_block":            "Focus a block and activate its containing window.",
	"session.focus_direction":        "Move focus to a neighboring pane in the given direction.",
	"session.focus_next_pane":        "Advance focus to the next pane, optionally wrapping at the end.",
	"session.focus_next_window":      "Activate the next window in session order.",
	"session.focus_previous_pane":    "Move focus to the previous pane, optionally wrapping at the beginning.",
	"session.focus_previous_window":  "Activate the preceding window in session order.",
	"session.focus_window":           "Select a window by ID and restore focus within it.",
	"session.help":                   "Read the catalog of session operations and available block types.",
	"session.list":                   "List live sessions in display order with their labels and IDs.",
	"session.list_blocks":            "Enumerate every block in a session, including detached blocks.",
	"session.list_clients":           "List the clients attached to this session and when they attached.",
	"session.lower_layer":            "Move a floating layer backward in the stacking order, optionally relative to another layer.",
	"session.move":                   "Reorder a session before another session or move it to the end.",
	"session.move_block":             "Move a block into a split beside the anchor block and report the affected split IDs.",
	"session.move_window":            "Reorder a window before a specified window or move it to the end.",
	"session.new_block":              "Start a detached block using a flavor and its creation options.",
	"session.new_layer":              "Create a floating layer with its own layout and return the layer and block IDs.",
	"session.new_split":              "Divide an anchor pane and put a new layout on the requested side.",
	"session.new_window":             "Create a window from a layout and optionally make it active.",
	"session.own_block":              "Claim ownership of selected blocks. Use request to wait for an existing owner or take to acquire ownership immediately.",
	"session.raise_layer":            "Move a floating layer forward in the stacking order, optionally relative to another layer.",
	"session.resize_layer":           "Set a floating layer's position and dimensions as fractions of the window.",
	"session.resize_pane":            "Adjust the divider between panes by setting the fraction allocated to the before side.",
	"session.set_block_label":        "Rename a block or clear its custom label.",
	"session.set_label":              "Rename the session or supply an empty label to restore its default name.",
	"session.set_layer_state":        "Change a floating layer's display state and optionally focus it.",
	"session.set_window_label":       "Rename a window or restore its default name with an empty label.",
	"session.swap_blocks":            "Exchange the positions of two blocks in the session layout.",
	"session.transfer_window":        "Move a window and its blocks to another session and return both session revisions.",
	"session.view":                   "Fetch the current layout revision, active window, focus, layers and split trees.",
	"session.zoom_block":             "Toggle a pane's zoom or explicitly set its zoom state.",
	"target.complete":                "Suggest matching targets for a partially typed selector within the requested scope.",
	"target.resolve":                 "Resolve selectors to resource IDs using the supplied context and allowed target kinds.",

	"download_begin":         "Prepare a download and request a byte stream ticket. A terminal serves one file and a filesystem block serves a tar archive.",
	"upload_begin":           "Reserve an upload and obtain a byte stream ticket. Send one file to a terminal or a tar archive to a filesystem block.",
	"set_step":               "Change the onboarding step and return its new generation.",
	"state":                  "Read the current onboarding step and generation.",
	"blob_read":              "Read the next portion of a paged capture by ID and byte offset.",
	"clear":                  "Clear terminal history and bring the current line to the top of the primary screen.",
	"clipboard_read":         "Read all or part of a recent clipboard copy by ID. Omit the ID for the latest copy.",
	"format":                 "Capture text, HTML or VT. Select an area with from, to and rectangle. Set max_bytes for paging.",
	"input_mode":             "Check whether the PTY echoes input, buffers complete lines or interprets signal keys.",
	"watch_file":             "Supply an absolute path and a watch ID for private file_changed events.",
	"unwatch_file":           "Stop a file watch by its watch ID.",
	"list_dir":               "Browse paths on the terminal host with optional name filtering and file entries.",
	"modes":                  "Inspect the active terminal screen and the current and default values of tracked modes.",
	"ports":                  "List listening TCP sockets and the processes that own them within this terminal.",
	"process":                "Inspect the terminal's child, foreground process, ancestors, working directories and last exit.",
	"program_resume_records": "Inspect reported restart commands and their trust decisions. Arguments can contain sensitive data.",
	"program_status":         "Read the latest OSC 7501 status records, including task progress and requests for input.",
	"pwd":                    "Read the working directory last reported by the program through a terminal escape sequence.",
	"reset":                  "Reset the terminal emulator and clear its screen and history while the process continues.",
	"resize":                 "Request a grid size in columns and rows with optional pixel dimensions for each cell.",
	"set_theme":              "Set the preferred terminal colors, palette overrides and light or dark color scheme.",
	"size":                   "Read the effective grid, cell dimensions, current owner and clients' requested sizes.",
	"title":                  "Read the title set by the terminal program and its source process when known.",
	"write":                  "Queue UTF-8 input for the running process and return the number of bytes accepted.",
	"info":                   "Inspect a tunnel's addresses, forwarding direction and connection count.",
}

type guideEntry struct {
	Name, Summary, Required, Optional, Returns string
	Notes                                      []string
	Request, Response                          string
	Local                                      bool
}

type guideSection struct {
	Title, Text, Example string
	Entries              []guideEntry
}

func guidePayload(raw string) string {
	if len(raw) < 90 {
		return raw
	}
	var data bytes.Buffer
	if json.Indent(&data, []byte(raw), "", "  ") != nil {
		return raw
	}
	return data.String()
}

func guideMethod(method M, block bool) guideEntry {
	input := obj(method["input_schema"])
	if block {
		input = obj(method["args_schema"])
	}
	required := []string{}
	optional := []string{}
	for _, field := range slices.Sorted(maps.Keys(obj(input["properties"]))) {
		if slices.Contains(arr(input["required"]), any(field)) {
			required = append(required, field)
		} else {
			optional = append(optional, field)
		}
	}
	output := slices.Sorted(maps.Keys(obj(obj(method["output_schema"])["properties"])))
	var notes []string
	for _, value := range arr(method["validation_notes"]) {
		if note, ok := value.(string); ok {
			notes = append(notes, note)
		}
	}
	return guideEntry{
		Name:     str(obj(method["invoke"]), "method"),
		Summary:  str(method, "description"),
		Local:    flag(method, "local"),
		Required: strings.Join(required, ", "),
		Optional: strings.Join(optional, ", "),
		Returns:  strings.Join(output, ", "),
		Notes:    notes,
		Request:  guidePayload(str(method, "request_example")),
		Response: guidePayload(str(method, "response_example")),
	}
}

func (s *Server) guideSections(local bool) []guideSection {
	sections := []guideSection{
		{Title: "Discover the API", Text: "GET /api/help returns JSON schemas for this connection. Use help.all over the control connection for the same catalog. Methods marked local require the server's Unix socket. A network feature may require a corresponding build option. Treat the endpoint as shell access and keep credentials, reconnect tokens and stream tickets private."},
		{Title: "Open a control connection",
			Text:    fmt.Sprintf("Upgrade /api/control to WebSocket with subprotocol %s. Send a UTF-8 JSON hello under 512 bytes within five seconds. Read welcome before sending requests. It gives the negotiated revision, message size limit, client ID and reconnect token.", control),
			Example: fmt.Sprintf(`{"type":"hello","api_revision":%d,"api_min_revision":%d,"client":{"kind":"app","name":"example"}}`, Revision, wire.MinimumClientRevision)},
		{Title: "List sessions",
			Text: "Send one JSON object per text message. Give each outstanding request a unique nonempty string ID. Match the response by ID and read payload on success or error.code, error.status and error.message on failure. Events may arrive before a response.",
			Example: `{"type":"request","id":"1","method":"session.list","payload":{}}
{"type":"response","id":"1","seq":0,"payload":{"sessions":[]}}`},
		{Title: "Create a shell and attach",
			Text: "This example starts a shell in one window. Replace SESSION with the returned session_id. Use the attached view's focused_block_id in place of BLOCK in later examples. For an existing workspace, session.bootstrap can combine event subscription, session selection and stream ticket requests.",
			Example: `{"type":"request","id":"2","method":"session.create","payload":{"initial_windows":[{"layout":{"block":{"flavor":"` + termCreator + `.shell"}}}]}}
{"type":"request","id":"3","method":"session.attach","payload":{"session_id":"SESSION"}}`},
		{Title: "Choose the current window",
			Text: `When the user says "this window" or "the current window", use the session's active window. The conversation may be in a background window. Use rootplex whoami --json to identify its block. Shared agent daemons can inherit stale ROOTPLEX_BLOCK_ID values. Verify the pane explicitly if lookup fails. For session.new_layer, omit window_id to use the active window. If you need an explicit ID, read active_window_id from session.view.`},
		{Title: "Read and update a pane",
			Text: "Use session_id and block_id at the top level of the request payload. Put the creator method's own fields inside args. The first request captures a pane. The second sends a line of text to its process.",
			Example: `{"type":"request","id":"4","method":"` + termCreator + `.format","payload":{"session_id":"SESSION","block_id":"BLOCK","args":{"format":"text","trim":true,"max_bytes":49152}}}
{"type":"request","id":"5","method":"block.method","payload":{"session_id":"SESSION","block_id":"BLOCK","method":"write","args":{"data":"pwd\r"}}}`},
		{Title: "Follow changes",
			Text:    "Subscribe through session.attach_all or session.bootstrap. Use event_scope=session for session changes across the server and block events in attached sessions. Use event_scope=all for every session's block events too. Each event has a connection sequence number. A session_event contains a session ID and a nested event. Refresh session.view after session_view_changed when the revision advances. If event_dropped arrives, refetch the affected state.",
			Example: `{"type":"event","seq":1,"payload":{"type":"session_event","payload":{"session_id":"SESSION","event":{"type":"session_view_changed","payload":{"revision":2}}}}}`},
		{Title: "Open a terminal stream",
			Text:    "Attach first, then call data.connect. Upgrade /api/data with the requested WebSocket subprotocol. Decode the single-use ticket as unpadded base64url. Send a binary message containing byte 0x01 followed by the 16 decoded bytes. A reply beginning with 0x82 rejects the request. On success the 32-byte welcome starts with 0x81.",
			Example: `{"type":"request","id":"6","method":"data.connect","payload":{"session_id":"SESSION","block_id":"BLOCK","data_ref_id":"terminal","subprotocol":"` + termProto + `"}}`},
		{Title: "Decode output and resume",
			Text: "The first terminal bytes after the welcome form a libghostty-vt snapshot. Feed the remaining bytes to the VT parser, separating server messages framed as ESC _ " + strings.TrimPrefix(wire.APCPrefix, "\x1b_") + "NONCE;JSON ESC backslash. NONCE is the decimal value of the little-endian integer in welcome bytes 24 through 31. Preserve message fragments across WebSocket frames. Server messages include resize, theme and child_exited. Send input over the control connection."},
		{Title: "Recover after a dropped connection",
			Text: "For control, include the latest reconnect_token in a new hello and check welcome.client.resumed. Refresh the session view after reconnecting. For a terminal, send 0x02, the 16-byte token from welcome bytes 1 through 16, and a little-endian uint64 offset counting all stream bytes consumed after the welcome. Save the new token after each resume. If the replay window expired, get a fresh ticket and decode a new snapshot."},
		{Title: "Transfer bytes",
			Text: "Use " + byteProto + " on /api/data for files and forwarded connections. Open it with the ticket returned by the transfer or connection request. An empty binary message ends one direction of the transfer. Check the final WebSocket close status for success (1000)."},
	}
	catalog := s.discovery(local, false)
	controls := guideSection{Title: "Control methods", Text: "Examples show the payload of each request and successful response. Replace sample IDs with values from your connection. See /api/help for nested types and constraints."}
	for _, v := range arr(catalog["methods"]) {
		controls.Entries = append(controls.Entries, guideMethod(obj(v), false))
	}
	sections = append(sections, controls)
	for _, v := range arr(catalog["block_types"]) {
		group := obj(v)
		name := str(group, "creator")
		section := guideSection{Title: "Block methods for " + name, Text: "Every call takes session_id and block_id. The input fields listed below go inside args."}
		for _, item := range arr(group["methods"]) {
			section.Entries = append(section.Entries, guideMethod(obj(item), true))
		}
		sections = append(sections, section)
	}
	return sections
}

var guideHTML = template.Must(template.New("guide").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{.Title}}</title>
<style>
:root{color-scheme:light dark;font:100%/1.55 system-ui,sans-serif}
body{max-width:52rem;margin:auto;padding:1rem}
h2{margin-top:2rem}pre{padding:1rem;background:#8882;overflow:auto}
code,pre{font:0.95em/1.5 ui-monospace,monospace}p,dd,h3{overflow-wrap:anywhere}
article{border-top:1px solid #8886}article h3{margin-bottom:.4rem}
dt{font-weight:600}dd{margin:0 0 .5rem}a{color:inherit;text-underline-offset:.2em}
</style></head><body><main>
<h1>{{.Title}}</h1><nav><a href="/api/help">JSON schemas</a> · <a href="/llms.txt">Plain text</a></nav>
{{range .Sections}}<section><h2>{{.Title}}</h2><p>{{.Text}}</p>
{{if .Example}}<pre><code>{{.Example}}</code></pre>{{end}}
{{range .Entries}}<article id="{{.Name}}">
<h3><a href="#{{.Name}}"><code>{{.Name}}</code></a>{{if .Local}} (local){{end}}</h3>
<p>{{.Summary}}</p><dl>
{{if .Required}}<dt>Required</dt><dd><code>{{.Required}}</code></dd>{{end}}
{{if .Optional}}<dt>Optional</dt><dd><code>{{.Optional}}</code></dd>{{end}}
{{if .Returns}}<dt>Returns</dt><dd><code>{{.Returns}}</code></dd>{{end}}
</dl>{{range .Notes}}<p>{{.}}</p>{{end}}
{{if or .Request .Response}}<details><summary>Example payloads</summary>
{{if .Request}}<h4>Request</h4><pre><code>{{.Request}}</code></pre>{{end}}
{{if .Response}}<h4>Response</h4><pre><code>{{.Response}}</code></pre>{{end}}
</details>{{end}}</article>{{end}}</section>{{end}}
</main></body></html>`))

func (s *Server) guide(w http.ResponseWriter, local, asHTML bool) {
	title := fmt.Sprintf("rootplex API revision %d", Revision)
	sections := s.guideSections(local)
	if asHTML {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = guideHTML.Execute(w, struct {
			Title    string
			Sections []guideSection
		}{title, sections})
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprintf(w, "# %s\n", title)
	for _, section := range sections {
		fmt.Fprintf(w, "\n## %s\n\n%s\n", section.Title, section.Text)
		if section.Example != "" {
			fmt.Fprintf(w, "\n%s\n", section.Example)
		}
		for _, entry := range section.Entries {
			name := entry.Name
			if entry.Local {
				name += " (local)"
			}
			fmt.Fprintf(w, "\n### %s\n\n%s\n", name, entry.Summary)
			if entry.Required != "" {
				fmt.Fprintf(w, "- Required  %s\n", entry.Required)
			}
			if entry.Optional != "" {
				fmt.Fprintf(w, "- Optional  %s\n", entry.Optional)
			}
			if entry.Returns != "" {
				fmt.Fprintf(w, "- Returns  %s\n", entry.Returns)
			}
			for _, note := range entry.Notes {
				fmt.Fprintf(w, "\n%s\n", note)
			}
			if entry.Request != "" {
				fmt.Fprintf(w, "\nRequest payload\n\n%s\n", entry.Request)
			}
			if entry.Response != "" {
				fmt.Fprintf(w, "\nResponse payload\n\n%s\n", entry.Response)
			}
		}
	}
}
