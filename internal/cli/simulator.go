package cli

import (
	"errors"
	"fmt"
	"strings"

	"github.com/kitknox/rootplex/internal/setup"
	"github.com/kitknox/rootplex/internal/simulator"
	"github.com/kitknox/rootplex/internal/wire"
)

func (o options) simulatorDevice() (simulator.Device, error) {
	query := o.flags["device"]
	switch o.command {
	case "sim view", "sim boot", "sim restart":
		if o.arg(0) != "" {
			query = o.arg(0)
		}
	}
	opening := o.command == "sim view" || o.command == "sim boot"
	devices, err := simulator.Devices()
	if err != nil {
		return simulator.Device{}, err
	}
	return simulator.Select(devices, query, opening)
}

func (o options) shutdownSimulators() error {
	devices, err := simulator.Devices()
	if err != nil {
		return err
	}
	query := o.flags["device"]
	if o.arg(0) != "" {
		query = o.arg(0)
	}
	running, err := simulator.Running(devices, query, o.on("all"))
	if err != nil {
		return err
	}
	if len(running) == 0 {
		fmt.Println("Already shut down")
	}
	// One device failing should not leave the others running.
	var failures []error
	for _, d := range running {
		if err := d.Shutdown(); err != nil {
			failures = append(failures, err)
			continue
		}
		fmt.Printf("Shut down %s (%s)\n", wire.DisplayLine(d.Name), d.UDID)
	}
	return errors.Join(failures...)
}

func (o options) simulatorPreference() error {
	updated := 0
	if o.command != "sim status" {
		if err := setup.SetSimulatorEnabled(o.command == "sim on"); err != nil {
			return err
		}
		var err error
		updated, err = refreshSimulatorGuides()
		if err != nil {
			return fmt.Errorf("simulator preference saved, but some guides could not be refreshed: %w", err)
		}
	}
	enabled := setup.SimulatorEnabled()
	if o.on("json") {
		return output(M{"enabled": enabled})
	}
	state := "off"
	if enabled {
		state = "on"
	}
	fmt.Println("Xcode simulator integration is", state)
	if o.command != "sim status" {
		fmt.Printf("Updated %d managed skill file(s). Reload skills in agents that cache them.\n", updated)
	}
	return nil
}

func (o options) simulator() error {
	if _, ok := commands[o.command]; !ok {
		return usageError{errors.New("see rootplex help sim")}
	}
	if o.command == "sim ls" {
		devices, err := simulator.Devices()
		if err != nil {
			return err
		}
		if o.on("json") {
			return output(devices)
		}
		for _, d := range devices {
			fmt.Printf("%s  iOS %-6s %-10s %s\n", d.UDID, d.Runtime, d.State, wire.DisplayLine(d.Name))
		}
		return nil
	}
	if o.command == "sim shutdown" {
		return o.shutdownSimulators()
	}
	d, err := o.simulatorDevice()
	if err != nil {
		return err
	}
	env := map[string]string{}
	for k, v := range o.env {
		env[k] = v.(string)
	}
	return d.Run(simulator.Request{Action: strings.TrimPrefix(o.command, "sim "), Display: o.flags["display"], Args: o.args, Flags: o.flags, Env: env})
}

// Resolve the caller through the normal pane selector. A different client
// can have activated another window since this terminal was created.
func (c *client) simulatorTarget() (M, error) {
	if c.flags["block"] != "" {
		return c.target("block", c.flags["block"])
	}
	caller, err := c.caller()
	if err != nil {
		return nil, fmt.Errorf("cannot identify simulator pane: %w. Specify -s SESSION -b BLOCK", err)
	}
	if id := str(caller, "block_id"); id != "" {
		if c.flags["session"] != "" {
			return c.target("block", id)
		}
		// Resolving again without a scope would use the daemon's session.
		sid := str(caller, "session_id")
		_, err := c.attach(sid)
		return M{"session_id": sid, "block_id": id}, err
	}
	sid, err := c.session()
	return M{"session_id": sid}, err
}

func (c *client) openSimulator() error {
	split := c.flags["split"]
	if c.on("new-window") && (split != "" || c.on("float")) || split != "" && c.on("float") {
		return errors.New("choose one simulator placement")
	}
	if split == "" && c.flags["ratio"] != "" {
		return errors.New("use --split with --ratio")
	}
	query := c.flags["device"]
	if c.arg(0) != "" {
		query = c.arg(0)
	}
	target, err := c.simulatorTarget()
	if err != nil {
		return err
	}
	args := M{"device": query, "display": c.flags["display"], "focus": c.on("focus"), "new_window": c.on("new-window")}
	if split != "" {
		if err = c.position(args, split); err != nil {
			return err
		}
	}
	put(args, "anchor_id", str(target, "block_id"))
	reply, err := c.call("client.action", M{"session_id": target["session_id"], "action": simulator.Action, "args": args})
	if err != nil {
		return err
	}
	r := obj(reply["result"])
	if c.on("json") {
		return output(r)
	}
	for _, id := range arr(r["block_ids"]) {
		fmt.Println(id)
	}
	return nil
}
