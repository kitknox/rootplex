package terminal

import (
	"fmt"
	"maps"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Return only public process metadata. Arbitrary command arguments can
// contain credentials and must stay out of process_changed and ports.
func describeProcess(info object, invoked string) {
	uid := strconv.Itoa(info["user_id"].(int))
	account, err := user.Current()
	if err != nil || account.Uid != uid {
		account, err = user.LookupId(uid)
	}
	if err == nil {
		info["user"] = account.Username
	}
	argv0, _ := info["argv0"].(string)
	if len(argv0) > 256 {
		info["argv0"] = strings.ToValidUTF8(argv0[:256], "")
	}
	path, _ := info["path"].(string)
	if path == "" {
		return
	}
	name := filepath.Base(path)
	info["name"] = name
	cwd, _ := info["cwd"].(string)
	for _, candidate := range []string{argv0, invoked} {
		if !filepath.IsAbs(candidate) && strings.Contains(candidate, "/") && filepath.IsAbs(cwd) {
			candidate = filepath.Join(cwd, candidate)
		}
		if absolute(candidate) && sameProgram(path, candidate) {
			info["invoked_path"] = candidate
			break
		}
	}
	switch strings.TrimRight(strings.ToLower(name), ".0123456789") {
	case "python", "node", "nodejs", "ruby", "perl", "bun", "sh", "bash", "zsh", "dash", "fish":
		if script := scriptPath(cwd, processArgv(info["pid"].(int))); script != "" {
			info["script"] = script
		}
	}
}

// Only skip switches known to take no arguments. In particular, an inline
// command, a module name or an option value is never a script path.
func scriptPath(cwd string, argv []string) string {
	if len(argv) < 2 {
		return ""
	}
	for _, word := range argv[1:] {
		switch word {
		case "-u", "-B", "-E", "-O", "-OO", "-s", "-S", "-I", "-i", "-x", "-v", "--":
			continue
		}
		if word == "" || strings.HasPrefix(word, "-") || !safeText(word) {
			return ""
		}
		if !filepath.IsAbs(word) {
			if !filepath.IsAbs(cwd) {
				return ""
			}
			word = filepath.Join(cwd, word)
		}
		if f, err := os.Stat(word); err == nil && f.Mode().IsRegular() {
			return word
		}
		break
	}
	return ""
}

func (t *Terminal) reporter() object {
	if t.cmd.Process == nil || t.lastExit != nil {
		return nil
	}
	pid := t.foregroundPID()
	if pid <= 0 {
		pid = t.cmd.Process.Pid
	}
	// A foreground exec can replace the program without changing its PID
	// between monitor ticks. Attribute an immediate OSC to the new image.
	if path := executablePath(pid); path != "" {
		return object{"pid": pid, "name": filepath.Base(path)}
	}
	p := t.foreground
	if p["pid"] != pid {
		p, _ = processInfo(pid)
	}
	if p == nil {
		return nil
	}
	return object{"pid": pid, "name": p["name"]}
}

func (t *Terminal) process() object {
	result := object{"home": t.home, "last_exit": t.lastExit}
	if t.term == nil || t.lastExit != nil {
		return result
	}
	pid := t.cmd.Process.Pid
	child, _ := processInfo(pid)
	result["child"] = child
	fg := t.foregroundPID()
	if fg <= 0 || fg == pid {
		result["foreground"] = child
		return result
	}
	front, parent := processInfo(fg)
	result["foreground"] = front
	var ancestors []object
	for parent > 1 && len(ancestors) < 16 {
		p, ppid := processInfo(parent)
		if p == nil {
			break
		}
		ancestors = append(ancestors, p)
		if parent == pid {
			result["ancestors"] = ancestors
			break
		}
		parent = ppid
	}
	return result
}

func (t *Terminal) Cwd() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	p := t.process()
	for _, key := range []string{"foreground", "child"} {
		proc, _ := p[key].(object)
		if dir, _ := proc["cwd"].(string); dir != "" {
			return dir
		}
	}
	return t.cmd.Dir
}

func (t *Terminal) processChanged(fg object, ancestors any) {
	if maps.Equal(t.foreground, fg) {
		return
	}
	t.foreground = fg
	t.generation++
	event := object{"generation": t.generation, "foreground": fg}
	keep := map[any]bool{fg["pid"]: true}
	chain, _ := ancestors.([]object)
	if len(chain) > 0 {
		event["ancestors"] = chain
	}
	t.emit("process_changed", event)
	for _, p := range chain {
		keep[p["pid"]] = true
	}
	var removed []string
	for id, record := range t.status {
		owner, _ := record["owner"].(object)
		if owner != nil && !keep[owner["pid"]] && transientStatus(record) {
			removed = append(removed, id)
			delete(t.status, id)
		}
	}
	t.removed(removed, "foreground")
}

func (t *Terminal) monitor() {
	ticker := time.NewTicker(350 * time.Millisecond)
	defer ticker.Stop()
	var lastScan time.Time
	for {
		t.mu.Lock()
		if t.term == nil || t.lastExit != nil {
			t.mu.Unlock()
			return
		}
		p := t.process()
		fg, _ := p["foreground"].(object)
		t.processChanged(fg, p["ancestors"])
		t.pruneResume()
		t.refreshDetection()
		if time.Since(lastScan) > 5*time.Minute || t.active && time.Since(lastScan) > time.Second {
			t.active = false
			t.ports()
			lastScan = time.Now()
		}
		t.mu.Unlock()
		select {
		case <-t.done:
			return
		case <-ticker.C:
		}
	}
}

type listener struct {
	pid, port int
	address   string
}

func (t *Terminal) ports() object {
	current := map[string]time.Time{}
	ports, procs := []object{}, []object{}
	status := "ok"
	if t.lastExit != nil {
		status = "unsupported"
	} else {
		pids := []int{t.cmd.Process.Pid}
		for i := 0; i < len(pids); i++ {
			if len(pids) >= 512 {
				pids = pids[:512]
				status = "partial"
				break
			}
			pids = append(pids, children(pids[i])...)
		}
		sockets, ok := sockets(pids)
		if !ok {
			status = "partial"
		}
		seen := map[int]bool{}
		for _, s := range sockets {
			id := fmt.Sprintf("%d/%s/%d", s.pid, s.address, s.port)
			if _, exists := current[id]; exists {
				continue
			}
			since, ok := t.listeners[id]
			if !ok {
				since = time.Now().UTC()
			}
			current[id] = since
			ports = append(ports, object{"pid": s.pid, "port": s.port, "address": s.address, "protocol": "tcp", "first_seen_at": since})
			if !seen[s.pid] {
				if p, _ := processInfo(s.pid); p != nil {
					procs = append(procs, p)
				}
				seen[s.pid] = true
			}
		}
	}
	slices.SortFunc(ports, func(a, b object) int { return a["port"].(int) - b["port"].(int) })
	result := object{"ports": ports, "status": status, "processes": procs}
	if !maps.Equal(current, t.listeners) {
		t.emit("ports_changed", result)
	}
	t.listeners = current
	return result
}
