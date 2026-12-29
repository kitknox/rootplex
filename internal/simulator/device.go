// Package simulator runs an Xcode device inside an ordinary graphics terminal.
package simulator

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kitknox/rootplex/internal/wire"
)

const Action = "rootplex_sim_open"

type Device struct {
	Name    string `json:"name"`
	UDID    string `json:"udid"`
	Runtime string `json:"runtime"`
	State   string `json:"state"`
	Type    string `json:"deviceTypeIdentifier"`
}

// PaneTitle fits the layout label limit and is safe in an OSC title.
func (d Device) PaneTitle() string {
	name := strings.TrimSpace(wire.DisplayLine(d.Name))
	if name == "" {
		name = "Simulator"
	}
	if d.Runtime != "" {
		name += " · iOS " + wire.DisplayLine(d.Runtime)
	}
	title := []rune(name)
	if len(title) > 128 {
		return string(title[:127]) + "…"
	}
	return name
}

// Xcode 27 uses CoreDevice touchscreens for simulated iOS devices.
func (d Device) guestInput() bool {
	version, _, _ := strings.Cut(d.Runtime, ".")
	major, _ := strconv.Atoi(version)
	return d.duo() || major >= 27
}

func (d Device) duo() bool { return strings.HasSuffix(d.Type, ".iPhone-Duo") }

func run(tool string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, tool, args...)
	b, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return nil, fmt.Errorf("%s: %w: %s", tool, err, strings.TrimSpace(string(exit.Stderr)))
	}
	return b, err
}

func simctl(args ...string) ([]byte, error) {
	return run("/usr/bin/xcrun", append([]string{"simctl"}, args...)...)
}

func Devices() ([]Device, error) {
	if runtime.GOOS != "darwin" {
		return nil, errors.New("sim requires a Mac with Xcode and an iOS simulator runtime")
	}
	b, err := simctl("list", "devices", "available", "--json")
	if err != nil {
		return nil, err
	}
	var list struct{ Devices map[string][]Device }
	if err = json.Unmarshal(b, &list); err != nil {
		return nil, err
	}
	var all []Device
	for runtime, devices := range list.Devices {
		version, ok := strings.CutPrefix(runtime, "com.apple.CoreSimulator.SimRuntime.iOS-")
		if !ok {
			continue
		}
		for _, d := range devices {
			d.Runtime = strings.ReplaceAll(version, "-", ".")
			all = append(all, d)
		}
	}
	slices.SortFunc(all, func(a, b Device) int {
		if a.State == "Booted" && b.State != "Booted" {
			return -1
		}
		if b.State == "Booted" && a.State != "Booted" {
			return 1
		}
		if c := compareRuntime(b.Runtime, a.Runtime); c != 0 {
			return c
		}
		if c := strings.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return strings.Compare(a.UDID, b.UDID)
	})
	return all, nil
}

// Xcode lists runtime identifiers as dotted numeric components.
func compareRuntime(a, b string) int {
	for a != "" || b != "" {
		var x, y string
		x, a, _ = strings.Cut(a, ".")
		y, b, _ = strings.Cut(b, ".")
		left, _ := strconv.Atoi(x)
		right, _ := strconv.Atoi(y)
		if order := cmp.Compare(left, right); order != 0 {
			return order
		}
	}
	return 0
}

func Select(devices []Device, query string, opening bool) (Device, error) {
	var matches []Device
	for _, d := range devices {
		if query != "" && !strings.EqualFold(query, d.UDID) && !strings.EqualFold(query, d.Name) {
			continue
		}
		if !opening && d.State != "Booted" {
			continue
		}
		matches = append(matches, d)
	}
	if len(matches) == 0 {
		return Device{}, errors.New("no matching iOS simulator (use rootplex sim list, then sim open DEVICE)")
	}
	if query == "" && opening && matches[0].State != "Booted" {
		for _, d := range matches {
			if strings.HasPrefix(d.Name, "iPhone") {
				return d, nil
			}
		}
	}
	if len(matches) > 1 && matches[0].State == matches[1].State && (!opening || query != "" && matches[0].Runtime == matches[1].Runtime) {
		return Device{}, errors.New("multiple matching devices, select a UDID with --device")
	}
	return matches[0], nil
}

func (d Device) CheckDisplay(display string) error {
	if display == "" || display == "auto" || display == "outer" || display == "inner" && d.duo() {
		return nil
	}
	return errors.New("choose auto, outer or (on Duo) inner")
}

func (d Device) Boot() error {
	if d.State == "Booted" {
		return nil
	}
	return d.waitBoot()
}

// CoreSimulator reports Booted before startup finishes. Wait for the device
// to become usable, booting it first if necessary.
func (d Device) waitBoot() error {
	_, err := simctl("bootstatus", d.UDID, "-b")
	return err
}

func (d Device) Shutdown() error {
	_, err := simctl("shutdown", d.UDID)
	return err
}

func (d Device) restart() error {
	if err := d.Shutdown(); err != nil {
		return err
	}
	return d.waitBoot()
}

// Running selects devices to shut down, including any still booting. The
// result is empty when every match is already shut down.
func Running(devices []Device, query string, all bool) ([]Device, error) {
	var running []Device
	found := query == ""
	for _, d := range devices {
		if query != "" && !strings.EqualFold(query, d.UDID) && !strings.EqualFold(query, d.Name) {
			continue
		}
		found = true
		if d.State != "Shutdown" {
			running = append(running, d)
		}
	}
	if !found {
		return nil, errors.New("no matching iOS simulator (use rootplex sim list)")
	}
	if len(running) > 1 && !all {
		return nil, errors.New("multiple running devices match, select a UDID with --device")
	}
	return running, nil
}

func angle(arg string) (string, error) {
	switch arg {
	case "open":
		return "180", nil
	case "partial":
		return "90", nil
	case "closed":
		return "0", nil
	case "get":
		return arg, nil
	}
	n, err := strconv.ParseFloat(arg, 64)
	if err != nil || !(n >= 0 && n <= 180) {
		return "", errors.New("use closed, partial, open, get or 0–180 degrees")
	}
	return strconv.FormatFloat(n, 'f', -1, 64), nil
}
