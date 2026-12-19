package server

import (
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/kitknox/rootplex/internal/setup"
	"github.com/kitknox/rootplex/internal/simulator"
	"github.com/kitknox/rootplex/internal/wire"
)

func simulatorEnabled() bool { return setup.SimulatorEnabled() }

func (s *Server) hasSimulatorOverride(c *client) bool {
	return s.lua != nil && s.lua.functions[simulator.Action] != nil || c.script != nil && c.script.functions[simulator.Action] != nil
}

// Rex and rootshell use the wire kind "lua" for palette actions that run
// on the server. Keep user-defined actions with the same name in charge.
func simulatorAction() M {
	return M{"name": simulator.Action, "kind": "lua", "title": "Open Xcode Simulator…", "category": "Simulator", "source": "rootplex"}
}

func (s *Server) openSimulator(c *client, a M) (M, error) {
	sid := str(a, "session_id")
	args := obj(a["args"])
	sess := s.model.Session(sid)
	wid := sess.Active
	if a["origin"] == "palette" || a["origin"] == "key" {
		wid = sess.WindowID(str(a, "block_id"))
	}
	if anchor := str(args, "anchor_id"); anchor != "" {
		wid = sess.WindowID(anchor)
	}
	if wid == "" {
		return nil, missing("window")
	}
	// Device discovery may start CoreSimulatorService. Do not hold the
	// session lock during discovery or while the user chooses a device.
	conn := c.conn
	s.mu.Unlock()
	devices, err := simulator.Devices()
	s.mu.Lock()
	if err != nil {
		return nil, bad(err.Error())
	}
	if c.conn != conn || conn == nil {
		return nil, unavailable("Simulator requester disconnected")
	}
	query, explicit := args["device"].(string)
	if !explicit && len(devices) > 0 {
		var items []any
		for _, d := range devices {
			items = append(items, M{"id": d.UDID, "title": d.Name, "subtitle": fmt.Sprintf("iOS %s · %s · %.8s", d.Runtime, d.State, d.UDID)})
		}
		prompt := M{"kind": "pick", "title": "Open Xcode Simulator", "items": items}
		answer, err := s.prompt(c, M{"action": simulator.Action, "prompt": prompt, "timeout_ms": 30000}, 30*time.Second, true)
		if err != nil {
			return nil, err
		}
		ids := arr(obj(answer)["ids"])
		if len(ids) != 1 {
			return M{"client_actions": []any{}}, nil
		}
		query, _ = ids[0].(string)
	}
	device, err := simulator.Select(devices, query, true)
	if err != nil {
		return nil, bad(err.Error())
	}
	if err = device.CheckDisplay(str(args, "display")); err != nil {
		return nil, bad(err.Error())
	}
	if s.model.Session(sid) != sess || sess.Window(wid) == nil || c.conn != conn {
		return nil, conflict("Simulator window is no longer available")
	}
	if anchor := str(args, "anchor_id"); anchor != "" && sess.WindowID(anchor) != wid {
		return nil, conflict("Simulator anchor moved or closed during device selection")
	}
	if !simulatorEnabled() {
		return nil, unavailable("Simulator integration was disabled during device selection")
	}
	result, err := s.simulatorPane(c, sid, wid, device, args)
	if err != nil {
		return nil, err
	}
	result["device"] = device.UDID
	return M{"client_actions": []any{}, "result": result}, nil
}

func (s *Server) simulatorPane(c *client, sid, wid string, d simulator.Device, args M) (M, error) {
	sess := s.model.Session(sid)
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	command := []any{exe, "sim", "view", d.UDID}
	label := d.PaneTitle()
	if display := str(args, "display"); display != "" && display != "auto" {
		command = append(command, "--display", display)
	}
	focus := flag(args, "focus")
	for id, block := range sess.Blocks {
		// A user can rename a pane. Match the launched viewer by device instead.
		cmd := arr(block.Options["command"])
		if block.Flavor != wire.Terminal+".shell" || sess.WindowID(id) != wid ||
			!slices.Equal(cmd, command) {
			continue
		}
		layer := sess.BlockLayer(id)
		if layer.Minimized {
			if _, err := s.call(c, "session.set_layer_state", M{"session_id": sid, "layer_id": layer.ID, "state": "normal", "focus": false}); err != nil {
				return nil, err
			}
		}
		if focus {
			if _, err := s.call(c, "session.focus_block", M{"session_id": sid, "block_id": id}); err != nil {
				return nil, err
			}
		}
		return M{"block_ids": []any{id}, "reused": true}, nil
	}

	block := M{"flavor": wire.Terminal + ".shell", "label": label, "options": M{"command": command, "shell": "none"}}
	p := M{"session_id": sid, "layout": M{"block": block}, "focus": focus}
	method := "session.new_layer"
	switch {
	case str(args, "direction") != "":
		method = "session.new_split"
		for _, k := range []string{"direction", "side", "ratio"} {
			p[k] = args[k]
		}
		if anchor := str(args, "anchor_id"); anchor != "" {
			p["anchor_id"] = anchor
		} else {
			p["window_id"] = wid
		}
	case flag(args, "new_window"):
		method = "session.new_window"
		p["window_label"] = label
	default:
		p["window_id"] = wid
		p["bounds"] = []any{.63, .05, .35, .90}
	}
	result, err := s.call(c, method, p)
	if err == nil && method == "session.new_layer" {
		// Viewer events wait for s.mu until placement is complete.
		sess.ExpectSimulatorDisplay(str(result, "layer_id"))
	}
	return result, err
}
