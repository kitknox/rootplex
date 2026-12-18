package layout

import (
	"math/rand/v2"
	"strconv"
	"strings"
)

// Mix terminal states with moods, and Unix inhabitants with literal roots and shells.
var sessionAdjectives = [...]string{
	"amber", "ancient", "async", "atomic", "baffled", "balmy",
	"bashful", "binary", "blinking", "bootable", "bouncy", "boxed",
	"branched", "brave", "breezy", "bubbly", "buffered", "buggy",
	"bundled", "busy", "buttered", "bytewise", "cached", "caffeinated",
	"calm", "capped", "chained", "chatty", "cheeky", "chewy",
	"chill", "chunky", "clever", "cloned", "cloudless", "clumsy",
	"coded", "compact", "compiled", "compressed", "concurrent", "cosmic",
	"cozy", "cranky", "crispy", "crunchy", "cryptic", "curious",
	"curly", "dapper", "daring", "dazed", "debugged", "decoded",
	"default", "delayed", "detached", "dialup", "digital", "dizzy",
	"docked", "dotted", "double", "dreamy", "dusty", "dynamic",
	"eager", "echoed", "elastic", "electric", "empty", "encoded",
	"endless", "escaped", "fancy", "fast", "feisty", "feral",
	"fiery", "fizzy", "flaky", "floating", "fluffy", "forked",
	"fresh", "frosty", "frozen", "full", "funky", "fuzzy",
	"gentle", "giggly", "global", "glowing", "golden", "goofy",
	"greedy", "green", "groovy", "grumpy", "happy", "hashed",
	"hasty", "haunted", "headless", "hex", "hidden", "hot",
	"hungry", "icy", "idle", "inline", "instant", "jittery",
	"jolly", "juicy", "jumbo", "jumpy", "keyed", "lazy",
	"leafy", "linked", "little", "local", "locked", "looping",
	"loose", "lost", "lowkey", "lucky", "masked", "mellow",
	"merged", "midnight", "mighty", "minty", "misty", "modular",
	"moody", "muddy", "muted", "native", "neon", "nested",
	"nimble", "noisy", "nosy", "null", "odd", "offline",
	"online", "open", "optional", "parallel", "patched", "paused",
	"pending", "peppy", "pickled", "piped", "pixelated", "playful",
	"pluggable", "plush", "polite", "polling", "portable", "private",
	"proud", "public", "puzzled", "queued", "quiet", "quoted",
	"rainy", "random", "raw", "rebased", "rebooted", "recursive",
	"recycled", "redacted", "remote", "restless", "roaming", "rogue",
	"rooted", "rusty", "salty", "sandboxed", "scripted", "sealed",
	"serial", "shared", "shiny", "shy", "signed", "silent",
	"silly", "slashed", "sleek", "sleepy", "slippery", "slow",
	"smoky", "snappy", "sneaky", "soggy", "sour", "sparse",
	"spicy", "split", "spooky", "spry", "squeaky", "stacked",
	"stale", "static", "stealth", "stealthy", "sticky", "stormy",
	"striped", "stubby", "sudo", "sunny", "swapped", "sweet",
	"synced", "tabby", "tagged", "thirsty", "threaded", "timed",
	"tiny", "toasty", "turbo", "typed", "unbound", "unboxed",
	"undead", "unplugged", "unsigned", "untamed", "untitled", "verbose",
	"virtual", "wavy", "wild", "wired", "wobbly", "wonky",
	"yawning", "zen", "zipped", "zippy",
}

var sessionNouns = [...]string{
	"acorn", "alias", "almond", "ampersand", "anchor", "archive",
	"armadillo", "arrow", "asterisk", "atlas", "awk", "backtick",
	"backup", "badge", "banner", "barnacle", "bash", "basil",
	"bean", "beet", "bell", "bin", "bison", "bit",
	"bitmap", "blob", "block", "boot", "brace", "bracket",
	"branch", "buffer", "bug", "bulb", "burrito", "bus",
	"byte", "cache", "cactus", "capslock", "caret", "carrot",
	"cashew", "cat", "chestnut", "chickpea", "chip", "chipmunk",
	"chmod", "clam", "cli", "clock", "clone", "cloud",
	"coconut", "code", "colon", "comma", "commit", "conch",
	"console", "cookie", "coral", "core", "crab", "crawfish",
	"cron", "curl", "cursor", "daemon", "daikon", "dash",
	"debugger", "diff", "dill", "disk", "docker", "dolphin",
	"dongle", "dot", "dotfile", "driver", "dumpling", "echo",
	"editor", "egg", "emoji", "escape", "ethernet", "fern",
	"file", "filter", "fish", "flag", "floppy", "font",
	"fork", "frame", "garlic", "ghost", "ginger", "git",
	"glob", "gopher", "grep", "grid", "hash", "hazelnut",
	"heap", "hermit", "hook", "host", "indent", "inode",
	"job", "kelp", "kernel", "key", "keyboard", "keycap",
	"keystroke", "kiwi", "lambda", "laptop", "leek", "lentil",
	"lime", "link", "lobster", "localhost", "log", "loop",
	"macro", "mail", "mango", "map", "maple", "mask",
	"merge", "modem", "module", "monitor", "mount", "mouse",
	"mussel", "nano", "nautilus", "node", "noodle", "octopus",
	"onion", "otter", "oyster", "packet", "pane", "parsnip",
	"patch", "path", "pea", "peanut", "pearl", "penguin",
	"pepper", "perl", "pickle", "pinecone", "ping", "pipe",
	"pistachio", "pixel", "plugin", "port", "potato", "prawn",
	"pretzel", "process", "prompt", "proxy", "pumpkin", "python",
	"queue", "raccoon", "radish", "ram", "ramen", "reboot",
	"reef", "regex", "repo", "return", "rootshell", "router",
	"ruby", "rust", "sandwich", "scallop", "script", "scroll",
	"seaweed", "sed", "seed", "server", "shell", "shift",
	"shortcut", "shrimp", "signal", "slash", "slice", "snail",
	"socket", "spacebar", "spinner", "sprout", "squid", "stack",
	"starfish", "stderr", "stdout", "stream", "string", "subshell",
	"switch", "symlink", "syntax", "tab", "taco", "tarball",
	"task", "terminal", "thread", "tilde", "toast", "token",
	"tomato", "truffle", "tunnel", "turnip", "turtle", "unix",
	"uptime", "vector", "vim", "walnut", "wasabi", "widget",
	"wildcard", "window", "wizard", "wrapper", "xterm", "yam",
	"yaml", "zip", "zombie", "zsh",
}

const sessionPairs = len(sessionAdjectives) * len(sessionNouns)

func sessionPair(i int) string {
	return sessionAdjectives[i/len(sessionNouns)] + "-" + sessionNouns[i%len(sessionNouns)]
}

func (m *Model) newSessionLabel() string {
	// Reserve names that clearing a label or undoing a close could bring back.
	used := make(map[string]bool)
	reserve := func(s *Session) {
		used[strings.ToLower(s.Label)] = true
		used[strings.ToLower(s.DefaultLabel)] = true
	}
	for _, s := range m.Sessions {
		reserve(s)
	}
	for _, h := range m.closed {
		if h.method == "session.destroy" {
			reserve(h.session)
		}
	}

	// Start at a random pair and try every pair before adding a number.
	start := rand.IntN(sessionPairs)
	for round := 1; ; round++ {
		suffix := ""
		if round > 1 {
			suffix = "-" + strconv.Itoa(round)
		}
		for i := range sessionPairs {
			name := sessionPair((start+i)%sessionPairs) + suffix
			if !used[name] {
				return name
			}
		}
	}
}
