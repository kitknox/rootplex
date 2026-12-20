package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/kitknox/rootplex/internal/layout"
)

// Discovery is opt-in. Executables run with the server account's privileges.
func pluginFiles(dirs []string) ([]string, string, error) {
	var files []string
	var signature strings.Builder
	for _, dir := range dirs {
		absolute, e := filepath.Abs(dir)
		if e != nil {
			return nil, "", e
		}
		entries, e := os.ReadDir(absolute)
		if e != nil {
			return nil, "", e
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".") || !entry.Type().IsRegular() {
				continue
			}
			info, e := entry.Info()
			if e != nil {
				return nil, "", e
			}
			if info.Mode().Perm()&0111 == 0 {
				continue
			}
			path := filepath.Join(absolute, entry.Name())
			fmt.Fprintf(&signature, "%q %d %d\n", path, info.Size(), info.ModTime().UnixNano())
			files = append(files, path)
		}
	}
	return files, hash([]byte(signature.String())), nil
}

type commandOutput struct{ data bytes.Buffer }

func (b *commandOutput) Write(data []byte) (int, error) {
	if b.data.Len()+len(data) > maxMessage {
		return 0, errors.New("command output exceeded one MiB")
	}
	return b.data.Write(data)
}

func executePlugin(ctx context.Context, path, op string, payload M) (M, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, op)
	cmd.WaitDelay = 500 * time.Millisecond
	if payload != nil {
		b, e := json.Marshal(payload)
		if e != nil {
			return nil, e
		}
		cmd.Stdin = bytes.NewReader(append(b, '\n'))
	}
	var output commandOutput
	cmd.Stdout = &output
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("block executable failed: %w", err)
	}
	var reply M
	if json.Unmarshal(output.data.Bytes(), &reply) != nil || reply == nil {
		return nil, errors.New("plugin must write a JSON object")
	}
	return reply, nil
}

var pluginName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{0,62}$`)

func (s *Server) addPlugins(ctx context.Context, files []string, stamp string) error {
	s.plugins = map[string]string{}
	for _, path := range files {
		creator, e := executePlugin(ctx, path, "--describe", nil)
		if e != nil {
			return fmt.Errorf("discovering %s: %w", path, e)
		}
		if e = s.registerPlugin(path, creator); e != nil {
			return fmt.Errorf("%s: %w", path, e)
		}
	}
	for _, entry := range []M{s.creators, s.help} {
		data, err := json.Marshal(entry)
		if err != nil || len(data) > maxMessage-4096 {
			return errors.New("combined discovery catalog exceeds the control message limit")
		}
	}
	s.fingerprint = stamp
	return nil
}

func (s *Server) registerPlugin(path string, c M) error {
	name := str(c, "name")
	parts := strings.Split(name, ".")
	if len(parts) < 2 || len(name) > 192 || s.byCreator[name] != nil {
		return errors.New("expected a unique, qualified creator name")
	}
	for _, part := range parts {
		if !pluginName.MatchString(part) {
			return errors.New("invalid creator name")
		}
	}
	flavors := []any{}
	for _, v := range arr(c["flavors"]) {
		f := obj(v)
		id := str(f, "name")
		full := name + "." + id
		if !pluginName.MatchString(id) || slices.Contains(flavors, any(full)) {
			return errors.New("invalid or duplicate block flavor")
		}
		f["flavor"] = full
		flavors = append(flavors, full)
	}
	if len(flavors) == 0 {
		return errors.New("plugin must provide a flavor")
	}
	methods := obj(obj(c["api"])["methods"])
	if methods == nil {
		return errors.New("plugin must describe its methods")
	}
	list := []any{}
	for _, short := range slices.Sorted(maps.Keys(methods)) {
		spec := obj(methods[short])
		full := name + "." + short
		if !pluginName.MatchString(short) || spec == nil || s.byName[full] != nil {
			return errors.New("invalid or duplicate method")
		}
		m := M{"name": short, "invoke": M{"method": full}, "args_schema": spec["input_schema"], "output_schema": spec["output_schema"], "description": spec["description"]}
		list = append(list, m)
		s.byName[full] = m
		s.actions = append(s.actions, M{"kind": "block", "name": full, "args": spec["input_schema"]})
	}
	c["plugin"] = name
	c["host_id"] = s.host
	s.help["block_types"] = append(arr(s.help["block_types"]), M{"creator": name, "flavors": flavors, "methods": list})
	s.creators["creators"] = append(arr(s.creators["creators"]), c)
	s.byCreator[name] = c
	s.plugins[name] = path
	return nil
}

func (s *Server) pluginCall(x *block, b *layout.Block, client, name string, args, spec M) (M, error) {
	if x.busy {
		return nil, conflict("Another request is using this block")
	}
	path := s.plugins[b.Creator]
	input := M{"method": name, "client_id": client, "session_id": b.SessionID, "block_id": b.ID, "flavor": b.Flavor, "options": b.Options, "args": args, "state": b.PluginState}
	x.busy = true
	reply, err := func() (M, error) {
		s.mu.Unlock()
		defer s.mu.Lock()
		return executePlugin(context.Background(), path, "--call", input)
	}()
	x.busy = false
	if err != nil {
		return nil, err
	}
	if s.closing || s.blocks[b.ID] != x || path != s.plugins[b.Creator] {
		return nil, conflict("Block changed during plugin call")
	}
	if reason := str(reply, "error"); reason != "" {
		return nil, bad(reason)
	}
	result := obj(reply["result"])
	if result == nil {
		return nil, bad("Block executable did not return a result object")
	}
	if err := validate(obj(spec["output_schema"]), result, "result"); err != nil {
		return nil, err
	}
	events := obj(obj(s.byCreator[b.Creator]["api"])["events"])
	for _, item := range arr(reply["events"]) {
		ev := obj(item)
		schema, ok := events[str(ev, "name")]
		if !ok {
			return nil, bad("Undeclared plugin event")
		}
		if e := validate(obj(schema), ev["payload"], "event"); e != nil {
			return nil, e
		}
	}
	if state, ok := reply["state"]; ok {
		if state != nil && obj(state) == nil {
			return nil, bad("Plugin state must be an object or null")
		}
		b.PluginState = obj(state)
	}
	for _, item := range arr(reply["events"]) {
		ev := obj(item)
		s.emit(b.SessionID, "block_event", M{"block_id": b.ID, "creator_name": b.Creator, "name": ev["name"], "payload": ev["payload"]})
	}
	return result, nil
}

func (s *Server) watchPlugins(ctx context.Context) {
	timer := time.NewTicker(time.Second)
	defer timer.Stop()
	last := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			if e := s.refreshPlugins(ctx); e != nil {
				if last != e.Error() {
					slog.Warn("Keeping the current plugin catalog", "error", e)
					last = e.Error()
				}
			} else {
				last = ""
			}
		}
	}
}

func (s *Server) refreshPlugins(ctx context.Context) error {
	return s.reloadPlugins(ctx, false)
}

func (s *Server) reloadPlugins(ctx context.Context, force bool) error {
	files, stamp, e := pluginFiles(s.cfg.BlockDirs)
	if e != nil {
		return e
	}
	s.mu.Lock()
	generation := s.catalog.generation
	same := !force && stamp == s.fingerprint
	next := &Server{cfg: s.cfg, host: s.host}
	s.mu.Unlock()
	if same {
		return nil
	}
	next.initCatalog()
	if e = next.addPlugins(ctx, files, stamp); e != nil {
		return e
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing || s.catalog.generation != generation {
		return nil
	}
	for b := range s.model.RetainedBlocks() {
		if s.plugins[b.Creator] == "" {
			continue
		}
		if !slices.ContainsFunc(arr(next.byCreator[b.Creator]["flavors"]), func(v any) bool { return str(obj(v), "flavor") == b.Flavor }) {
			return fmt.Errorf("live or undoable block needs %s", b.Flavor)
		}
	}
	next.catalog.generation = generation + 1
	s.catalog = next.catalog
	s.emit("", "block_creators_changed", M{"generation": s.catalog.generation})
	s.emit("", "plugins_changed", M{"generation": s.catalog.generation})
	for _, sess := range s.model.Sessions {
		s.emit(sess.ID, "creator_changed", M{})
	}
	return nil
}
