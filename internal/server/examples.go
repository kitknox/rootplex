package server

import (
	"encoding/json"
	"maps"

	"github.com/kitknox/rootplex/internal/wire"
)

// Discovery uses JSON strings for example payloads. Keep the examples as
// objects until catalog construction so related calls can share the same IDs.
type methodExample struct {
	note              string
	request, response M
}

func (e methodExample) apply(method M) {
	if e.note != "" {
		method["validation_notes"] = []any{e.note}
	}
	for key, payload := range map[string]M{"request_example": e.request, "response_example": e.response} {
		if payload != nil {
			data, err := json.Marshal(payload)
			if err != nil {
				panic(err)
			}
			method[key] = string(data)
		}
	}
}

func controlExamples() map[string]methodExample {
	const (
		sid   = "session:019355ab-9812-7001-8fee-2fedbb3ae491"
		dst   = "session:019355ab-9812-7002-8fee-2fedbb3ae492"
		wid   = "window:019355ab-9812-7003-8fee-2fedbb3ae493"
		bid   = "block:019355ab-9812-7004-8fee-2fedbb3ae494"
		other = "block:019355ab-9812-7005-8fee-2fedbb3ae495"
		lid   = "layer:019355ab-9812-7006-8fee-2fedbb3ae496"
		split = "split:019355ab-9812-7007-8fee-2fedbb3ae497"
		cid   = "client:36456c30-7653-448c-8b46-4d4e65522e8c"
		now   = "2026-01-10T12:00:00Z"
		shell = termCreator + ".shell"
	)
	session := M{"session_id": sid}
	window := M{"session_id": sid, "window_id": wid}
	block := M{"session_id": sid, "block_id": bid}
	layer := M{"session_id": sid, "layer_id": lid}
	bounds := []float64{.2, .1, .6, .5}
	full := []int{0, 0, 1, 1}
	layout := M{"block": M{"flavor": shell, "label": "Logs"}}
	summary := M{"session_id": sid, "label": "Build"}
	sessions := M{"sessions": []M{summary}}
	pane := M{"block_id": bid, "label": "Logs", "creator_name": termCreator, "flavor": shell}
	placed := maps.Clone(pane)
	placed["placement"], placed["window_id"] = "placed", wid
	base := M{
		"layer_id": "layer:019355ab-9812-7008-8fee-2fedbb3ae498", "kind": "tiled", "bounds": full,
		"layout": M{"block_id": bid, "rect": full}, "blocks": []M{pane},
	}
	view := M{
		"session_id": sid, "label": "Build", "revision": 1, "active_window_id": wid,
		"windows": []M{{"window_id": wid, "label": "Output", "focused_block_id": bid, "layers": []M{base}}},
	}
	created := M{"window_id": wid, "block_ids": []string{bid}, "revision": 1}
	changed := M{"revision": 2}
	advance := M{"session_id": sid, "wrap": true}
	identity := peer(501, 20, 1827)
	client := M{"client_id": cid, "principal": identity, "connected_at": now, "connection_state": "connected", "info": M{"kind": "app", "name": "Monitor"}}
	clientList := M{"clients": []M{client}}
	status := M{
		"pid": 1826, "instance_id": "1dc01429-6333-4858-bbb5-34599f8f141d", "started_at": now,
		"exit_empty": false, "session_count": 1, "api_revision": Revision,
		"config": M{"generation": 1, "hash": hash(nil)},
	}
	host := M{"label": "Builder", "endpoints": []string{"https://build.example.org"}}
	saved := maps.Clone(host)
	saved["id"], saved["updated_at"] = "host:878e708a-9e80-4084-80d6-02329af36851", now
	target := M{"kind": "session", "session_id": sid, "label": "Build"}
	device := M{"device_id": "nodekey:1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef"}
	closed := M{"pairing": M{"state": "off"}}
	open := M{"state": "on", "open_until": "2026-01-10T12:05:00Z"}
	disabled := M{"tailscale": M{"state": "disabled", "allow_tailnet_members": false}}
	const labelNote = "Labels are trimmed and limited to 128 characters. Blank text restores the default. Embedded control characters are rejected."
	const layerNote = "Use a floating layer. A relative layer must be another float in the same window. Omit it to move all the way in the requested direction."
	const wrapPane = "Minimized panes are skipped. Set wrap to continue from the opposite end of the pane list."
	const wrapWindow = "Navigation starts at the active window. With wrap omitted, focus stops at the edge of the window list."
	const claimNote = "Attach to the session first. Omitting block_ids or passing an empty list selects every block, including detached blocks."
	return map[string]methodExample{
		"block.close": {
			"Choose one of block_id and window_id. With keep_last enabled, closing the only pane in a window fails.",
			M{"session_id": sid, "block_id": bid, "undoable_for_secs": 60}, M{"block_id": bid, "revision": 2},
		},
		"block.event": {
			"Terminal events need an object in event.payload. For a paste, put the text in payload.text.",
			M{"session_id": sid, "block_id": bid, "event": M{"type": "paste", "payload": M{"text": "build logs"}}}, M{},
		},
		"block.method": {
			"Use a method defined by the block's creator. Its args schema applies to the nested object, and its output schema describes the result.",
			M{"session_id": sid, "block_id": bid, "method": "format", "args": M{"format": "text", "trim": true}}, M{"content": "Build complete"},
		},
		"block_creator.list": {note: "Use a returned flavor identifier when creating a block. Check options_schema for the options accepted by that flavor."},
		"client.action": {
			"Block actions take the full creator method name and require a session. The script origin is reserved.",
			M{"session_id": sid, "block_id": bid, "action": termCreator + ".title"}, M{"result": M{"title": "Build output"}, "client_actions": []M{}},
		},
		"client.inspect": {"Use an ID from client.list. Registered actions can change when the client updates its keymap.", M{"client_id": cid}, M{"client": client}},
		"client.key": {
			"Supply the physical key, modifier strings and text together. Without a block ID, unhandled keyboard input goes to the focused pane. Unhandled wheel steps are never forwarded to a pane.",
			M{"session_id": sid, "key": M{"key": "key_g", "action": "press", "mods": "", "consumed_mods": "", "text": "g", "unshifted_codepoint": 103, "composing": false}},
			M{"handled": false},
		},
		"client.keymap": {
			"Give every defaults and overrides layer a distinct nonempty name without colons. Use server_actions to select none, configured or all actions.",
			M{"server_actions": "none"}, M{"bindings": []M{}, "diagnostics": []M{}, "config": M{"path": "/etc/rootplex/init.lua", "exists": false, "generation": 1, "instance_id": status["instance_id"], "hash": hash(nil)}},
		},
		"client.list": {"Filters apply together. A session filter keeps only clients attached to that session.", M{"kinds": []string{"app"}}, clientList},
		"client.perform": {
			"Choose a connected client. The response timeout starts when the request is sent and defaults to 10 seconds, with a 30 second maximum.",
			M{"client_id": cid, "action": "show_sidebar", "timeout_ms": 3000}, M{"performed_by": cid},
		},
		"client.reply": {
			"Reply on the connection that received the call. Include exactly one of result and error.",
			M{"call_id": "call:835cac34-0370-4479-b5be-c3bd72770e5c", "result": M{"visible": true}}, M{},
		},
		"client.set_label":  {"A trimmed client label can contain up to 64 bytes with no control characters. An empty string removes the label.", M{"label": "Review desk"}, M{}},
		"client.set_script": {"Sending an empty scripts array clears this client's scripts and bindings.", M{"scripts": []M{}}, M{"bindings": []string{}, "diagnostics": []M{}}},
		"client.undo_close": {"The client that requested the close can undo it until the hold expires. Detaching releases held panes and windows.", nil, M{"session_id": sid, "window_id": wid, "block_id": bid}},
		"data.connect": {
			"Attach to the session first. Redeem the ticket once on /api/data with the selected WebSocket subprotocol before it expires.",
			M{"session_id": sid, "block_id": bid, "data_ref_id": "terminal", "subprotocol": termProto},
			M{"ticket": "AAAAAAAAAAAAAAAAAAAAAA", "expires_in_ms": streamLifetime.Milliseconds()},
		},
		"focus_history.reverse": {
			"A session filter requires attachment. A cursor selects earlier visits. When reversed is false there is no earlier matching location.",
			session, M{"reversed": true, "cursor": 7, "session_id": sid, "window_id": wid, "block_id": bid},
		},
		"help.all":     {note: "This catalog reflects the connection's permissions. Local operations are omitted on remote connections."},
		"hosts.list":   {"Compare hash between reads to detect changes in the visible host list.", nil, M{"hosts": []M{saved}, "hash": hostsHash([]M{saved})}},
		"hosts.put":    {"Choose a unique label and at least one endpoint. Addresses containing a password, query or fragment are rejected.", M{"host": host}, M{"host": saved, "hash": hostsHash([]M{saved})}},
		"hosts.remove": {"Use the host record's id. A valid ID that is already absent returns removed set to false.", M{"id": saved["id"]}, M{"removed": true, "hash": hostsHash([]M{})}},
		"server.apple.grant_file_access": {
			"Send at most 256 absolute paths. Check access separately for each returned file.",
			M{"files": []M{{"path": "/etc/hosts"}}}, M{"files": []M{{"path": "/etc/hosts", "access": "readable"}}},
		},
		"server.apple.privacy_status": {
			"Check each service separately. Unknown status means the server could not determine the permission.",
			nil, M{"services": []M{{"service": "full_disk_access", "status": "unknown"}, {"service": "screen_recording", "status": "denied"}, {"service": "microphone", "status": "not_determined"}, {"service": "camera", "status": "not_determined"}}},
		},
		"server.config_reload": {"Use a local connection and check diagnostics after reloading the configuration.", nil, M{"generation": 2, "diagnostics": []M{}}},
		"server.pairing.close": {"Closing the invitation leaves already paired devices enrolled.", nil, closed},
		"server.pairing.confirm": {
			"Verify the displayed code with the intended device and use the pending request's device_id before the invitation expires.",
			device, M{"pairing": M{"state": "on", "devices": []M{{"id": device["device_id"], "name": "Tablet", "paired_at": now}}}},
		},
		"server.pairing.open":      {"Pairing requires the optional pairing build. A fresh invitation replaces the previous link and expires after five minutes.", M{"name": "Build machine"}, M{"pairing": open, "link": "<private invitation>"}},
		"server.pairing.reject":    {"Use the pending request's device_id. The invitation remains open for other devices.", device, M{"pairing": open}},
		"server.pairing.remove":    {"Use an enrolled device's ID. Removing it also closes its existing connections.", device, closed},
		"server.rex":               {"Omit enabled to check status. Set local_only to skip Tailscale.", M{"enabled": true, "local_only": true}, M{"enabled": true, "local_only": true, "active": true, "socket": "/home/user/.local/state/rex/server.sock"}},
		"server.status":            {"Use instance_id to detect a restart. Network details depend on the connection and build options.", nil, status},
		"server.stop":              {"With if_idle enabled, any live session or additional client prevents shutdown.", M{"if_idle": true}, M{}},
		"server.tailscale.disable": {"Disabling the embedded node closes its connections and preserves enrollment.", nil, disabled},
		"server.tailscale.enable": {
			"Requires the optional Tailscale build. Advertised tags require allow_tailnet_members. A running node only updates its access setting.",
			M{"hostname": "build-box", "allow_tailnet_members": false}, M{"tailscale": M{"state": "starting", "allow_tailnet_members": false, "https": M{"state": "pending"}}},
		},
		"server.tailscale.login":  {"Enable the node first. The sign-in URL may appear in a later local status update.", nil, M{"tailscale": M{"state": "needs_login", "allow_tailnet_members": false}}},
		"server.tailscale.logout": {"Sign out while the node is enabled. A disabled node skips the logout operation.", nil, disabled},
		"server.tailscale.rename": {"Enable the node first and supply a single hostname label.", M{"hostname": "compile-box"}, M{"tailscale": M{"state": "running", "allow_tailnet_members": false}}},
		"server.plugin_restart":   {"Local only. Reload the executable plugin catalog without replacing active blocks.", M{"name": "example.plugin"}, M{}},
		"server.version":          {note: "Use api_revision when choosing the control protocol revision for a connection."},
		"server.whoami":           {"Principal fields depend on the transport. Unix peers can include numeric user, group and process IDs.", nil, M{"principal": identity, "account": "builder"}},
		"session.attach":          {"Repeated attachment is safe. Ownership requires a separate claim.", session, M{"client_id": cid, "view": view}},
		"session.attach_all":      {"Use session for block events from attached sessions or all for block events across sessions. This subscription alone grants no ownership.", M{"event_scope": "session"}, sessions},
		"session.bootstrap": {
			"Use event_scope session or all. With attach_session_ids, read attached_sessions instead of selected_session. Request at most eight kinds of data ticket.",
			M{"event_scope": "session", "preferred_session_id": sid},
			M{"client_id": cid, "server_status": status, "attach_all": sessions, "selected_session": M{"session": summary, "view": view}},
		},
		"session.close_layer":  {"Only floating layers can be closed. Closing the final pane also removes its window.", layer, changed},
		"session.close_window": {"Attach before requesting an undoable close. The window ID must belong to the session.", M{"session_id": sid, "window_id": wid, "undoable_for_secs": 60}, changed},
		"session.create": {
			"Each initial window needs a layout containing a block or a split. Retry with the same idempotency_key within a minute to reuse the result.",
			M{"label": "Build", "initial_windows": []M{{"window_label": "Output", "layout": layout}}}, M{"session_id": sid, "initial_windows": []M{created}},
		},
		"session.describe_block":        {"A detached block has no window_id. Its creator determines the available methods and events.", block, M{"block": placed}},
		"session.destroy":               {"Undo requires an attached client and at least one window in the session.", M{"session_id": sid, "undoable_for_secs": 60}, M{}},
		"session.detach":                {"Detaching releases this client's ownership claims, streams and held closures in the session.", session, M{}},
		"session.detach_block":          {"Use the existing block ID with session.move_block to place the running block again.", block, changed},
		"session.disown_block":          {claimNote, M{"session_id": sid, "block_ids": []string{bid}}, M{"blocks": []M{{"block_id": bid}}}},
		"session.float_block":           {"Choose a tiled block. Bounds are normalized x, y, width and height values inside the window.", M{"session_id": sid, "block_id": bid, "bounds": bounds}, M{"layer_id": lid, "revision": 2}},
		"session.focus_block":           {"The block must be placed. Focusing a minimized pane restores its layer.", block, changed},
		"session.focus_direction":       {"Use up, down, left or right. Without wrap, focus stays put when no pane lies in that direction. When several panes touch that side, the one you focused most recently wins.", M{"session_id": sid, "direction": "right"}, changed},
		"session.focus_next_pane":       {wrapPane, advance, changed},
		"session.focus_next_window":     {wrapWindow, advance, changed},
		"session.focus_previous_pane":   {wrapPane, advance, changed},
		"session.focus_previous_window": {wrapWindow, advance, changed},
		"session.focus_window":          {"Supply the ID of an existing window in this session. Its last pane selection is preserved.", window, changed},
		"session.help":                  {"Attach or subscribe to the session first. The result excludes server administration methods.", session, nil},
		"session.list":                  {"An empty sessions list means there are no live sessions. Labels can repeat, so use session_id for subsequent calls.", nil, sessions},
		"session.list_blocks":           {"Check placement before focusing a block. Only placed blocks have a window_id.", session, M{"blocks": []M{placed}}},
		"session.list_clients":          {"Attach or subscribe before listing clients. Each connected_at value records the session attachment time.", session, clientList},
		"session.lower_layer":           {layerNote, layer, changed},
		"session.move":                  {"Supply another live session in before_session_id or omit it to place this session last.", M{"session_id": sid, "before_session_id": dst}, M{}},
		"session.move_block": {
			"The anchor must be a different placed block in the same session. A detached source can be placed directly.",
			M{"session_id": sid, "block_id": other, "anchor_block_id": bid, "direction": "vertical", "side": "after"}, M{"created_split_id": split, "revision": 2},
		},
		"session.move_window": {"Both windows must belong to the same session. Omit before_window_id to put the window last.", window, changed},
		"session.new_block":   {"Use a flavor advertised by block_creator.list. The block starts detached and leaves the layout revision unchanged.", M{"session_id": sid, "flavor": shell}, M{"block_id": other, "revision": 1}},
		"session.new_layer": {
			"The bounds must fit in the window with positive width and height. Omit window_id to use the active window.",
			M{"session_id": sid, "bounds": bounds, "layout": layout, "focus": true}, M{"layer_id": lid, "block_ids": []string{other}, "revision": 2},
		},
		"session.new_split": {
			"Choose anchor_id or window_id, or omit both for the active pane. Direction and side are required. A ratio of 0.5 divides the space equally.",
			M{"session_id": sid, "anchor_id": bid, "direction": "horizontal", "side": "after", "ratio": .6, "layout": layout},
			M{"anchor_id": bid, "block_ids": []string{other}, "split_ids": []string{split}, "revision": 2},
		},
		"session.new_window":   {"Supply a block or split layout. The first window becomes active even when focus is false.", M{"session_id": sid, "window_label": "Output", "layout": layout}, created},
		"session.own_block":    {claimNote, M{"session_id": sid, "block_ids": []string{bid}, "mode": "request"}, M{"blocks": []M{{"block_id": bid, "owner": cid}}}},
		"session.raise_layer":  {layerNote, layer, changed},
		"session.resize_layer": {"Use a floating layer and a positive rectangle contained in the unit square.", M{"session_id": sid, "layer_id": lid, "bounds": bounds}, changed},
		"session.resize_pane": {
			"Identify panes on opposite sides of the divider in tree order. The direction must match the split and the ratio must be strictly between zero and one.",
			M{"session_id": sid, "before_block_id": bid, "after_block_id": other, "direction": "horizontal", "ratio": .65}, changed,
		},
		"session.set_block_label":  {labelNote, M{"session_id": sid, "block_id": bid, "label": "Compiler"}, changed},
		"session.set_label":        {labelNote, M{"session_id": sid, "label": "Release"}, changed},
		"session.set_layer_state":  {"A minimized layer cannot receive focus. Keep at least one pane visible in the window.", M{"session_id": sid, "layer_id": lid, "state": "normal", "focus": true}, changed},
		"session.set_window_label": {labelNote, M{"session_id": sid, "window_id": wid, "label": "Build results"}, changed},
		"session.swap_blocks":      {"Choose two distinct placed blocks in the same session. Their windows may differ.", M{"session_id": sid, "block_id": bid, "other_block_id": other}, changed},
		"session.transfer_window": {
			"Choose a different destination session. Reopen the window's streams there after transfer.",
			M{"session_id": sid, "window_id": wid, "to_session_id": dst, "focus": true}, M{"revision": 2, "to_revision": 1},
		},
		"session.view":       {"Compare revision within a single session. An empty session has no active window.", session, view},
		"session.zoom_block": {"Choose at most one of block_id and window_id. Omitting zoom toggles the selected pane.", M{"session_id": sid, "block_id": bid, "zoom": true}, M{"block_id": bid, "zoomed": true, "revision": 2}},
		"target.complete": {
			"Prefixes match without regard to case. A window scope is valid only for block completions.",
			M{"kinds": []string{"session"}, "prefix": "bu"}, M{"completions": []M{{"form": "label", "value": "Build", "target": target}}},
		},
		"target.resolve": {
			"Provide at least one query and distinct kinds. Client queries require client as the only kind. Check each result for ambiguity.",
			M{"kinds": []string{"session"}, "queries": []string{"Build"}}, M{"results": []M{{"query": "Build", "status": "resolved", "target": target}}},
		},
	}
}

// Transfer methods share short names but take different arguments on
// terminals and filesystem blocks. Key these notes by the full method.
var blockNotes = map[string]string{
	fsCreator + ".download_begin":           "Use a download ref with a lowercase UUID. Include recursive when a path or pattern selects a directory. The stream contains a tar archive.",
	fsCreator + ".upload_begin":             "Use an upload ref with a lowercase UUID. Declare the top-level roots, total entry count and file bytes. Multiple roots require a directory destination.",
	wire.Onboarding + ".set_step":           "Repeating the current step leaves the generation unchanged and sends no step_changed event.",
	wire.Onboarding + ".state":              "Compare generation on the same block to determine whether the selected step has changed.",
	termCreator + ".blob_read":              "Use the ID returned by format. Advance offset by the UTF-8 byte length of the decoded text. An offset inside a character is invalid.",
	termCreator + ".clear":                  "Clearing preserves the active input line and has no effect on the alternate screen.",
	termCreator + ".clipboard_read":         "An omitted ID selects the most recent retained copy. Use its returned ID for subsequent pages so a newer copy cannot change the selection.",
	termCreator + ".download_begin":         "Use a ref beginning with download: followed by a lowercase UUID. A matching if_none_match version returns not_modified without a stream ticket. Set relative_to to a document path to confine an asset to its directory.",
	termCreator + ".input":                  "Each part has exactly one of text, paste or key. The entire sequence is queued together.",
	termCreator + ".drop":                   "Send named files or directories without source refs. Connect each returned ref to a byte stream and send one tar per item.",
	termCreator + ".format":                 "Choose text, html or vt. Use a positive max_bytes to request paging and pass the returned ID to blob_read if the capture continues.",
	termCreator + ".input_mode":             "These flags describe the PTY line discipline. Query modes separately for the terminal emulator's state.",
	termCreator + ".watch_file":             "Supply an absolute path and a watch ID for private file_changed events.",
	termCreator + ".unwatch_file":           "Stop a file watch by its watch ID.",
	termCreator + ".list_dir":               "Set files to include regular files. The prefix filter ignores case. Check status before treating an empty result as an empty directory.",
	termCreator + ".modes":                  "Screen is primary or alternate. Each mode reports its current value in set. Omitted default values are false.",
	termCreator + ".ports":                  "Check status before relying on the list. A partial result can omit listeners and an exited terminal reports unsupported.",
	termCreator + ".process":                "The foreground program can differ from the launched child. Process details may be absent after exit.",
	termCreator + ".program_resume_records": "Inspect trusted and chosen separately. A reported command alone does not authorize a restart.",
	termCreator + ".program_status":         "A terminal can have several records. Use the record ID when present to correlate updates from the same program.",
	termCreator + ".pwd":                    "The pwd field is absent until a program reports its working directory. Use process for an independent process lookup.",
	termCreator + ".reset":                  "The emulator resets its modes and screen without restarting the child program. Use clear to preserve the input line.",
	termCreator + ".resize":                 "Provide both pixel dimensions together if specified. Dimensions range from 1 to 65535, with a maximum of 4194304 cells. A nonowner's request is stored until ownership changes.",
	termCreator + ".set_theme":              "Use six hexadecimal digits per color and light or dark for scheme. Palette entries pair an index from 0 to 255 with a color, such as 4=#336699.",
	termCreator + ".size":                   "Read columns and rows for the applied size. The desired list contains client requests in order of most recent update.",
	termCreator + ".title":                  "The title can be empty. The optional owner identifies the reporting process.",
	termCreator + ".upload_begin":           "Use a ref beginning with upload: followed by a lowercase UUID. Supply the file size in bytes. Batched uploads use zero-based indexes below count.",
	termCreator + ".write":                  "The server queues the data as supplied. Include a carriage return to submit a shell line. bytes_written counts UTF-8 bytes.",
	wire.Tunnel + ".info":                   "Forwarding details depend on the block's flavor. The connections count covers active streams, and last_owner can remain after a disconnection.",
}
