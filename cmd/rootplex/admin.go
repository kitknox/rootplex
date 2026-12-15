package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/kitknox/rootplex/internal/cli"
)

func enrollmentKey(path string) (string, error) {
	var source io.Reader = os.Stdin
	if path != "-" {
		file, e := os.Open(path)
		if e != nil {
			return "", e
		}
		defer file.Close()
		source = file
	}
	data, e := io.ReadAll(io.LimitReader(source, 8193))
	if e != nil {
		return "", e
	}
	key := strings.TrimSpace(string(data))
	if key == "" || len(data) > 8192 || strings.ContainsAny(key, " \n\r\t") {
		return "", errors.New("expected one enrollment key of up to 8192 bytes")
	}
	return key, nil
}

func admin(endpoint, label, account string, timeout time.Duration, args []string) error {
	if len(args) == 0 {
		return cli.Help([]string{"server"})
	}
	group := args[0]
	args = args[1:]
	method := "server." + group
	flags := flag.NewFlagSet("rootplex server "+group, flag.ContinueOnError)
	asJSON := flags.Bool("json", false, "write machine-readable output")
	input := cli.M{}
	var qr bool
	var positional string
	var keyfile string
	var tags []string
	var allowMembers, idle, localOnly bool
	field := func(name, key string) {
		flags.Func(name, "set "+key, func(v string) error { input[key] = v; return nil })
	}
	switch group {
	case "stop":
		flags.BoolVar(&idle, "if-idle", false, "require the server to be empty")
	case "status":
	case "rex":
		if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			switch args[0] {
			case "on", "off":
				input["enabled"] = args[0] == "on"
				if args[0] == "on" {
					flags.BoolVar(&localOnly, "local-only", false, "only share the local Rex socket")
				}
			case "status":
			default:
				return errors.New("expected server rex on, off or status")
			}
			args = args[1:]
		}
	case "pairing", "tailscale":
		command := "status"
		if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			command = args[0]
			args = args[1:]
		}
		if group == "tailscale" {
			switch command {
			case "on":
				command = "enable"
			case "off":
				command = "disable"
			}
		}
		method += "." + command
		switch method {
		case "server.tailscale.pair":
			qr = true
			method = "server.status"
		case "server.tailscale.status", "server.pairing.status":
			method = "server.status"
		case "server.tailscale.enable":
			flags.BoolVar(&allowMembers, "allow-tailnet-members", false, "admit other members allowed by tailnet ACLs")
			field("hostname", "hostname")
			field("control-url", "control_url")
			flags.StringVar(&keyfile, "auth-key-file", "", "read a one-time key from this file or -")
			flags.Func("advertise-tag", "add a tag during enrollment", func(tag string) error { tags = append(tags, tag); return nil })
		case "server.tailscale.rename":
			positional = "hostname"
			field("hostname", positional)
		case "server.pairing.open":
			field("name", "name")
			flags.BoolVar(&qr, "qr", false, "display a QR code")
		case "server.pairing.confirm", "server.pairing.reject", "server.pairing.remove":
			positional = "device_id"
			field("device-id", positional)
		case "server.pairing.close", "server.tailscale.login", "server.tailscale.logout", "server.tailscale.disable":
		default:
			return fmt.Errorf("unknown %s command %q", group, command)
		}
	default:
		return fmt.Errorf("unknown server command %q", group)
	}
	if positional != "" && len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		input[positional] = args[0]
		args = args[1:]
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() == 1 && positional != "" && input[positional] == nil {
		input[positional] = flags.Arg(0)
	} else if flags.NArg() != 0 {
		return fmt.Errorf("unexpected argument %s", flags.Arg(0))
	}
	if positional != "" && input[positional] == nil {
		return fmt.Errorf("missing %s", positional)
	}
	if method == "server.tailscale.enable" {
		input["allow_tailnet_members"] = allowMembers
		if len(tags) > 0 {
			input["advertise_tags"] = tags
		}
	}
	if group == "rex" && input["enabled"] == true {
		input["local_only"] = localOnly
	}
	if idle {
		input["if_idle"] = true
	}
	out, err := cli.AdminCallWithPayload(endpoint, label, account, timeout, method, func() (cli.M, error) {
		if keyfile != "" {
			k, e := enrollmentKey(keyfile)
			if e != nil {
				return nil, e
			}
			input["auth_key"] = k
		}
		return input, nil
	})
	if err != nil {
		return err
	}
	if group == "rex" && input["enabled"] == true {
		deadline := time.Now().Add(min(timeout, 3*time.Second))
		for out["connecting"] == true && time.Now().Before(deadline) {
			time.Sleep(100 * time.Millisecond)
			out, err = cli.AdminCall(endpoint, label, account, timeout, method, cli.M{})
			if err != nil {
				return err
			}
		}
	}
	if group == "status" && !*asJSON {
		if v, err := cli.AdminCall(endpoint, label, account, timeout, "server.version", nil); err == nil {
			if version, ok := v["rex_version"].(string); ok && olderServer(version) {
				fmt.Fprintf(os.Stderr, "Server %s is older than this CLI. Run rootplex upgrade on the server host for restart guidance.\n", version)
			}
		}
	}
	if group == "rex" && !*asJSON {
		state := "off"
		if out["active"] == true {
			state = "on"
		} else if out["enabled"] == true {
			state = "enabled but unavailable"
		}
		fmt.Printf("Rex mode %s (%s)\n", state, out["socket"])
		switch {
		case out["url"] != nil:
			fmt.Printf("Connect from Rex on your Tailscale account: %s\n", out["url"])
		case out["tailnet_error"] != nil:
			fmt.Printf("Direct Tailscale access unavailable: %s\n", out["tailnet_error"])
		case out["connecting"] == true:
			fmt.Println("Checking Tailscale. Run rootplex server rex status for the address.")
		case out["local_only"] == true:
			fmt.Println("Local socket only. Run rootplex server rex on to enable Tailscale access.")
		}
		return nil
	}
	if qr {
		link, _ := out["link"].(string)
		if group == "tailscale" {
			ts, _ := out["tailscale"].(cli.M)
			https, _ := ts["https"].(cli.M)
			link, _ = https["url"].(string)
			if https["state"] != "available" || !strings.HasPrefix(link, "https://") {
				return errors.New("wait for a Tailscale HTTPS address before pairing")
			}
			out = cli.M{"url": link}
		}
		if link == "" {
			return errors.New("server returned no pairing link")
		}
		if !*asJSON {
			return printCode(link)
		}
	}
	return json.NewEncoder(os.Stdout).Encode(out)
}
