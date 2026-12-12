//go:build tmux

package tmux

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Parse the command line that arrives on the control stream. Native clients
// already pack argv into distinct strings and bypass this tokenizer.
func parseCommands(line string) ([][]string, error) {
	var commands [][]string
	var args []string
	var word strings.Builder
	started := false
	var quote byte
	endWord := func() {
		if started {
			args = append(args, word.String())
			word.Reset()
			started = false
		}
	}
	endCommand := func() {
		endWord()
		if len(args) != 0 {
			commands = append(commands, args)
			args = nil
		}
	}
	for i := 0; i < len(line); i++ {
		c := line[i]
		if c == 0 {
			return nil, errors.New("NUL in command")
		}
		if quote == 0 {
			switch c {
			case ' ', '\r', '\n', '\t':
				endWord()
				continue
			case ';':
				endCommand()
				continue
			case '#':
				if !started {
					endCommand()
					return commands, nil
				}
			case '\'', '"':
				quote = c
				started = true
				continue
			}
		} else if c == quote {
			quote = 0
			continue
		}
		started = true
		if c != '\\' || quote == '\'' {
			word.WriteByte(c)
			continue
		}
		i++
		if i == len(line) {
			return nil, errors.New("missing character after backslash")
		}
		switch c = line[i]; c {
		case 'n':
			word.WriteByte('\n')
		case 'r':
			word.WriteByte('\r')
		case 't':
			word.WriteByte('\t')
		case 'b':
			word.WriteByte('\b')
		case 'a':
			word.WriteByte('\a')
		case 'e':
			word.WriteByte(27)
		case 'v':
			word.WriteByte('\v')
		case 'f':
			word.WriteByte('\f')
		case 's':
			word.WriteByte(' ')
		case 'u', 'U':
			n := 4
			if c == 'U' {
				n = 8
			}
			if len(line)-i <= n {
				return nil, errors.New("incomplete Unicode escape")
			}
			code, err := strconv.ParseUint(line[i+1:i+1+n], 16, 32)
			if err != nil || !utf8.ValidRune(rune(code)) {
				return nil, errors.New("invalid Unicode escape")
			}
			i += n
			word.WriteRune(rune(code))
		default:
			if c >= '0' && c <= '7' && len(line)-i >= 3 {
				if code, err := strconv.ParseUint(line[i:i+3], 8, 8); err == nil {
					word.WriteByte(byte(code))
					i += 2
					continue
				}
			}
			word.WriteByte(c)
		}
	}
	if quote != 0 {
		return nil, errors.New("unfinished quoted string")
	}
	endCommand()
	return commands, nil
}

// Each entry names a command, its short aliases, and the option letters it
// accepts. A colon marks an argument that may consume the rest of the word.
var commandFlags = map[string]string{
	"attach-session attach a at":                   "c:dEf:rt:x",
	"new-session new":                              "Ac:dDe:EF:f:n:Ps:t:x:Xy:",
	"has-session has":                              "t:",
	"switch-client switchc":                        "c:EFlnO:pt:rT:Z",
	"detach-client detach det":                     "aE:s:t:P",
	"kill-session kill-ses":                        "aCgf:t:",
	"kill-window killw":                            "af:t:",
	"unlink-window unlinkw":                        "kt:",
	"kill-pane killp":                              "af:t:",
	"rename-session rename":                        "nt:",
	"rename-window renamew":                        "nt:",
	"list-sessions ls":                             "F:f:O:r",
	"list-windows lsw":                             "aF:f:O:rt:",
	"list-panes lsp":                               "aF:f:O:rst:",
	"list-clients lsc":                             "F:f:O:rt:",
	"display-message display":                      "aCc:d:jlINpt:F:v",
	"capture-pane capturep":                        "ab:CeE:FHIJLMNpPqRS:Tt:",
	"clear-history clearhist":                      "Ht:",
	"send-keys send":                               "c:FHKlMN:Rt:X",
	"send-prefix":                                  "2t:",
	"new-window neww":                              "abc:de:EF:kn:PSt:",
	"new-pane newp":                                "c:de:F:Pt:x:X:y:Y:",
	"split-window splitw split":                    "Abc:de:EfF:hIkl:p:Pt:vZ",
	"select-window selectw":                        "lnpTt:",
	"next-window next":                             "at:",
	"previous-window prev":                         "at:",
	"last-window last":                             "t:",
	"select-pane selectp":                          "DdegLlMmnP:RT:t:UZ",
	"last-pane lastp":                              "det:Z",
	"move-window movew":                            "abdkrs:t:",
	"move-pane movep":                              "AbdD:fhl:L:MP:R:s:t:U:vWx:X:y:Y:z:",
	"join-pane joinp":                              "Abdfhl:p:s:t:vWx:X:y:Y:",
	"swap-pane swapp":                              "dDs:t:UZ",
	"swap-window swapw":                            "ds:t:",
	"break-pane breakp":                            "abdPF:n:s:t:Wx:X:y:Y:",
	"resize-pane resizep":                          "DLMRTt:Ux:y:Z",
	"resize-window resizew":                        "aADLRt:Ux:y:",
	"select-layout selectl":                        "Enopt:",
	"refresh-client refresh":                       "A:B:cC:Df:r:F:lLqRSt:U",
	"set-option set":                               "aFgopqst:uUw",
	"set-window-option setw":                       "aFgoqt:u",
	"show-options show-option show":                "AgF:Hpqst:vw",
	"show-window-options show-window-option showw": "F:gqvt:",
	"list-keys lsk":                                "1aNP:T:",
	"list-commands lscm":                           "F:",
	"copy-mode":                                    "deHMqSt:u",
	"set-buffer setb":                              "ab:t:n:w",
	"delete-buffer deleteb":                        "b:",
	"show-buffer showb":                            "b:",
	"list-buffers lsb":                             "F:f:O:r",
	"paste-buffer pasteb":                          "b:dprs:t:",
}

type command struct {
	name  string
	flags map[byte][]string
	args  []string
}

func (c command) has(key byte) bool { return len(c.flags[key]) != 0 }
func (c command) get(key byte) string {
	if values := c.flags[key]; len(values) != 0 {
		return values[len(values)-1]
	}
	return ""
}
func (c command) arg(i int) string {
	if i < len(c.args) {
		return c.args[i]
	}
	return ""
}

func commandName(raw string) (string, string, error) {
	var match, options string
	ambiguous := false
	for names, flags := range commandFlags {
		name, _, _ := strings.Cut(names, " ")
		for _, alias := range strings.Fields(names) {
			if alias == raw {
				return name, flags, nil
			}
		}
		if strings.HasPrefix(name, raw) {
			ambiguous = match != ""
			match, options = name, flags
		}
	}
	if ambiguous || match == "" {
		return "", "", fmt.Errorf("unknown or ambiguous command %q", raw)
	}
	return match, options, nil
}

func parseCommand(argv []string) (command, error) {
	if len(argv) == 0 {
		argv = []string{"new-session"}
	}
	name, spec, err := commandName(argv[0])
	if err != nil {
		return command{}, err
	}
	c := command{name: name, flags: make(map[byte][]string)}
	args := argv[1:]
	for len(args) != 0 && len(args[0]) > 1 && args[0][0] == '-' {
		token := args[0]
		args = args[1:]
		if token == "--" {
			break
		}
		for i := 1; i < len(token); i++ {
			key := token[i]
			j := strings.IndexByte(spec, key)
			if j < 0 || key == ':' {
				return c, fmt.Errorf("%s has no -%c option", name, key)
			}
			value := "1"
			if name == "resize-pane" && strings.IndexByte("LRUD", key) != -1 {
				// Newer clients specify a separate signed distance for
				// each edge. A trailing positional count also works.
				value = ""
				if _, err := strconv.ParseInt(token[i+1:], 10, 32); err == nil {
					value, i = token[i+1:], len(token)
				} else if i+1 == len(token) && len(args) > 0 {
					if _, err := strconv.ParseInt(args[0], 10, 32); err == nil {
						value, args = args[0], args[1:]
					}
				}
			} else if j+1 < len(spec) && spec[j+1] == ':' {
				switch {
				case i+1 < len(token):
					value = token[i+1:]
					i = len(token)
				case len(args) > 0:
					value, args = args[0], args[1:]
				default:
					return c, fmt.Errorf("%s -%c needs a value", name, key)
				}
			}
			c.flags[key] = append(c.flags[key], value)
		}
	}
	c.args = args
	// Reject unexpected operands before dispatch. In particular, a misplaced
	// source or target must not turn into an operation on the active pane.
	switch c.name {
	case "new-session", "new-window", "new-pane", "split-window", "send-keys":
	case "set-option", "set-window-option":
		if len(args) > 2 {
			return command{}, fmt.Errorf("too many arguments to %s", name)
		}
	case "display-message", "list-keys", "list-commands", "rename-session", "rename-window",
		"show-options", "show-window-options", "resize-pane", "resize-window", "select-layout", "set-buffer":
		if len(args) > 1 {
			return command{}, fmt.Errorf("too many arguments to %s", name)
		}
	default:
		if len(args) != 0 {
			return command{}, fmt.Errorf("%s takes no positional arguments", name)
		}
	}
	return c, nil
}
