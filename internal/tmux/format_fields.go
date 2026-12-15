//go:build tmux

package tmux

import (
	"cmp"
	"os"
	"strconv"
	"strings"

	"github.com/kitknox/rootplex/internal/wire"
)

// Clients use this value to decide which commands to send. Per-window
// sizing belongs to this profile. New layout encoding is negotiated
// separately and does not imply support for newer clipboard protocols.
const formatVersion = "3.4"

var formatHost, _ = os.Hostname()

func formatBool(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

func (f formatContext) field(name string) string {
	// Titles and labels may originate in a pane. A field cannot introduce
	// another record in a line-oriented command reply.
	value := f.lookup(name)
	if strings.HasPrefix(name, "@") {
		// User options may include literal column separators.
		return strings.ReplaceAll(wire.DisplayText(value), "\n", " ")
	}
	return wire.DisplayLine(value)
}

func (f formatContext) quotedField(name string) string {
	if strings.HasPrefix(name, "@") {
		return quoteFormat(wire.DisplayText(f.lookup(name)))
	}
	return quoteFormat(f.field(name))
}

func (f formatContext) lookup(name string) string {
	s, w, p := f.s, f.w, f.p
	// Target-specific values supplied by the live client, terminal metadata
	// and user options take precedence over inherited defaults.
	var fields [4]map[string]string
	if p != nil {
		fields[0] = p.Fields
	}
	if w != nil {
		fields[1] = w.Fields
	}
	if s != nil {
		fields[2] = s.Fields
	}
	fields[3] = optionDefaults
	for _, values := range fields {
		if value, ok := values[name]; ok {
			switch name {
			case "automatic-rename", "allow-rename", "mouse", "synchronize-panes", "set-titles", "renumber-windows":
				switch value {
				case "on":
					return "1"
				case "off":
					return "0"
				}
			}
			return value
		}
	}
	switch name {
	case "version":
		return formatVersion
	case "host":
		return formatHost
	case "host_short":
		short, _, _ := strings.Cut(formatHost, ".")
		return short
	case "pid":
		return strconv.Itoa(os.Getpid())
	case "start_time", "client_created", "client_activity":
		return started
	case "client_control_mode", "client_utf8":
		return "1"
	case "client_name", "client_tty":
		return "control"
	case "client_flags":
		return "control-mode"
	case "status-interval":
		return "15"
	case "status-left":
		return "[#S] "
	case "status-right":
		return "%H:%M %d-%b-%y"
	case "get-clipboard":
		return "off"
	case "pane-border-lines":
		return "single"
	case "client_readonly", "client_prefix", "renumber-windows":
		return "0"
	case "history_limit":
		return f.lookup("history-limit")
	}
	if s != nil {
		switch name {
		case "session_id":
			return "$" + strconv.Itoa(s.ID)
		case "session_name", "client_session":
			return s.Name
		case "session_windows":
			return strconv.Itoa(len(s.Windows))
		case "session_many_attached":
			count, _ := strconv.Atoi(s.Fields["session_attached"])
			return formatBool(count > 1)
		case "session_attached", "session_grouped", "session_alerts_count":
			return "0"
		case "session_activity", "session_last_attached", "session_created":
			return cmp.Or(s.Fields["session_created"], started)
		case "session_width", "client_width":
			return strconv.Itoa(s.Width)
		case "session_height", "client_height":
			return strconv.Itoa(s.Height)
		}
	}
	if w != nil {
		active := s != nil && w == s.Active
		switch name {
		case "window_id":
			return "@" + strconv.Itoa(w.ID)
		case "window_name":
			return w.Name
		case "window_index":
			return strconv.Itoa(w.Index)
		case "window_active":
			return formatBool(active)
		case "window_linked", "window_last_flag", "window_activity_flag", "window_bell_flag", "window_silence_flag":
			return "0"
		case "window_start_flag":
			return formatBool(s != nil && len(s.Windows) != 0 && w == s.Windows[0])
		case "window_end_flag":
			return formatBool(s != nil && len(s.Windows) != 0 && w == s.Windows[len(s.Windows)-1])
		case "window_activity", "window_created":
			return cmp.Or(w.Fields["window_created"], started)
		case "window_width":
			return strconv.Itoa(w.Width)
		case "window_height":
			return strconv.Itoa(w.Height)
		case "window_panes":
			return strconv.Itoa(len(w.Panes))
		case "window_layout":
			return layout(w)
		case "window_visible_layout":
			return visibleLayout(w)
		case "window_zoomed_flag":
			return formatBool(w.Zoomed)
		case "window_flags", "window_raw_flags":
			var flags string
			if active {
				flags = "*"
			}
			if w.Fields["window_last_flag"] == "1" {
				flags += "-"
			}
			if w.Zoomed {
				flags += "Z"
			}
			return flags
		}
	}
	if p != nil {
		active := w != nil && p == w.Active
		switch name {
		case "pane_id":
			return "%" + strconv.Itoa(p.ID)
		case "pane_index":
			return strconv.Itoa(p.Index)
		case "pane_title":
			return cmp.Or(p.Name, formatHost)
		case "pane_current_command":
			return p.Name
		case "pane_width":
			return strconv.Itoa(p.Width)
		case "pane_height":
			return strconv.Itoa(p.Height)
		case "pane_left", "pane_x":
			return strconv.Itoa(p.X)
		case "pane_top", "pane_y":
			return strconv.Itoa(p.Y)
		case "pane_right":
			return strconv.Itoa(p.X + p.Width - 1)
		case "pane_bottom":
			return strconv.Itoa(p.Y + p.Height - 1)
		case "pane_at_left":
			return formatBool(p.X == 0)
		case "pane_at_top":
			return formatBool(p.Y == 0)
		case "pane_at_right":
			return formatBool(w != nil && p.X+p.Width == w.Width)
		case "pane_at_bottom":
			return formatBool(w != nil && p.Y+p.Height == w.Height)
		case "pane_active":
			return formatBool(active)
		case "pane_floating_flag":
			return formatBool(p.Floating)
		case "pane_zoomed_flag":
			return formatBool(w != nil && w.ZoomPane == p)
		case "pane_z":
			return strconv.Itoa(p.z)
		case "pane_flags":
			var flags string
			if active {
				flags = "*"
			}
			if p.Fields["pane_last"] == "1" {
				flags += "-"
			}
			if w != nil && p == w.ZoomPane {
				flags += "Z"
			}
			if p.Floating {
				flags += "F"
			}
			return flags
		case "pane_in_mode":
			return formatBool(p.Fields["pane_mode"] != "")
		case "pane_key_mode":
			return "VT10x"
		case "cursor_shape":
			return "default"
		case "pane_tabs":
			var tabs []string
			for x := 8; x < p.Width; x += 8 {
				tabs = append(tabs, strconv.Itoa(x))
			}
			return strings.Join(tabs, ",")
		case "scroll_region_lower":
			return strconv.Itoa(max(0, p.Height-1))
		case "cursor_flag", "wrap_flag":
			return "1"
		case "alternate_saved_x", "alternate_saved_y":
			return "4294967295"
		case "mouse_any_flag":
			return formatBool(p.Fields["mouse_standard_flag"] == "1" || p.Fields["mouse_button_flag"] == "1" || p.Fields["mouse_all_flag"] == "1")
		case "cursor_x", "cursor_y", "cursor_blinking", "scroll_region_upper", "insert_flag", "alternate_on",
			"keypad_flag", "keypad_cursor_flag", "origin_flag", "mouse_button_flag", "mouse_all_flag", "mouse_standard_flag",
			"mouse_utf8_flag", "mouse_sgr_flag", "bracket_paste_flag", "bracketed_paste", "pane_dead", "pane_input_off",
			"pane_last", "pane_marked", "history_bytes", "history_size":
			return "0"
		}
	}
	return ""
}
