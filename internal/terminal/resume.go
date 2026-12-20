package terminal

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type resumeIdentity struct {
	born uint64
	at   int64
}

func resumeUser() bool {
	return os.Getuid() != 0 && os.Getuid() == os.Geteuid() && os.Getgid() == os.Getegid()
}

func (t *Terminal) ownerBorn(pid int) uint64 {
	if !resumeUser() || t.tty == 0 || t.cmd.Process == nil || t.lastExit != nil || !t.contains(pid) {
		return 0
	}
	return ownerStart(pid, os.Getuid(), t.tty)
}

// OSC 7577 is an authenticated hint. Matching the per-PTY token doesn't
// authorize execution. Only local rules can trust a command. Never include it in events.
var resumePair = regexp.MustCompile("^[a-z]+=[A-Za-z0-9_.,+/=-]*$")

func (t *Terminal) programResume(seq string) {
	body, ok := strings.CutPrefix(seq, "7577;")
	if !ok || t.secret == "" {
		return
	}
	i := strings.LastIndex(body, ":mac=")
	if i < 0 || len(body)-i != 69 {
		return
	}
	data, mac := body[:i], body[i+5:]
	sum := sha256.Sum256([]byte(data + ":" + t.secret))
	if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(mac)) != 1 {
		return
	}
	m := map[string]string{}
	valid := true
	for part := range strings.SplitSeq(data, ":") {
		k, v, _ := strings.Cut(part, "=")
		if _, dup := m[k]; dup || k == "mac" || !resumePair.MatchString(part) {
			valid = false
		}
		m[k] = v
	}
	at, err := strconv.ParseInt(m["time"], 10, 64)
	now := time.Now().Unix()
	if err != nil || at < now-60 || at > now+60 || strconv.FormatInt(at, 10) != m["time"] {
		return
	}
	pid, err := strconv.Atoi(m["pid"])
	if err != nil || pid <= 0 || pid > 1<<31-1 || strconv.Itoa(pid) != m["pid"] {
		return
	}
	if prev := t.resumeSeen[pid]; at < prev.at {
		return
	}
	if needs, ok := m["need"]; ok {
		for need := range strings.SplitSeq(needs, ",") {
			switch need {
			case "pid", "time", "argv", "clear", "cwd", "mac", "need":
			default:
				valid = false
			}
		}
	}
	if raw, ok := m["cwd"]; ok {
		if dir, ok := resumeText(raw); !ok || !filepath.IsAbs(dir) {
			valid = false
		}
	}
	born := t.ownerBorn(pid)
	if born == 0 {
		valid = false
	}
	// An authenticated report, even a withdrawal, takes precedence over
	// optional foreground detection for the life of this process.
	if born != 0 {
		t.resumeSeen[pid] = resumeIdentity{born: born, at: at}
	}
	old := len(t.resume)
	t.resume = slices.DeleteFunc(t.resume, func(record object) bool { return record["owner"].(object)["pid"] == pid })
	delete(t.expired, pid)
	_, clear := m["clear"]
	_, args := m["argv"]
	if clear && valid && !args && m["clear"] == "1" {
		if old != len(t.resume) {
			t.resumeChanged("clear")
		}
		return
	}
	if valid && args && !clear {
		if r := t.resumeRecord(pid, born, at, m); r != nil {
			t.resume = append([]object{r}, t.resume[:min(len(t.resume), 7)]...)
			t.resumeChanged("report")
			return
		}
	}
	if old != len(t.resume) {
		t.resumeChanged("rejected")
	}
}

func resumeText(v string) (string, bool) {
	enc := base64.StdEncoding
	if !strings.HasSuffix(v, "=") {
		enc = base64.RawStdEncoding
	}
	p, err := enc.Strict().DecodeString(v)
	s := string(p)
	return s, err == nil && utf8.Valid(p) && strings.IndexFunc(s, unicode.IsControl) < 0
}

func (t *Terminal) resumeRecord(pid int, born uint64, at int64, m map[string]string) object {
	p, _ := processInfo(pid)
	if p == nil || p["user_id"] != os.Getuid() || t.ownerBorn(pid) != born {
		return nil
	}
	argv := strings.Split(m["argv"], ",")
	if len(argv) > 256 {
		return nil
	}
	for i, v := range argv {
		s, ok := resumeText(v)
		if !ok {
			return nil
		}
		if strings.Contains(s, t.secret) {
			return nil
		}
		argv[i] = s
	}
	first := argv[0]
	if first == "" || first == "." || first == ".." || strings.HasPrefix(first, "-") || !filepath.IsAbs(first) && strings.Contains(first, "/") {
		return nil
	}
	cwd, _ := p["cwd"].(string)
	if raw, exists := m["cwd"]; exists {
		var ok bool
		cwd, ok = resumeText(raw)
		if !ok || !filepath.IsAbs(cwd) || strings.Contains(cwd, t.secret) {
			return nil
		}
	}
	if cwd == "" {
		cwd = t.home
	}
	return object{"owner": object{"pid": pid, "name": p["name"]}, "program": filepath.Base(first), "reported_at": time.Unix(at, 0).UTC(), "command": argv, "untrusted_reason": "no_rule", "cwd": cwd}
}

func (t *Terminal) contains(pid int) bool {
	for i := 0; i < 64 && pid > 1; i++ {
		if pid == t.cmd.Process.Pid {
			return true
		}
		_, pid = processInfo(pid)
	}
	return false
}

func (t *Terminal) pruneResume() {
	n := len(t.resume)
	t.resume = slices.DeleteFunc(t.resume, func(r object) bool {
		pid := r["owner"].(object)["pid"].(int)
		if born := t.ownerBorn(pid); born != 0 && born == t.resumeSeen[pid].born {
			delete(t.expired, pid)
			return false
		}
		if at, ok := t.expired[pid]; !ok {
			t.expired[pid] = time.Now()
		} else if time.Since(at) > 2*time.Second {
			delete(t.expired, pid)
			return true
		}
		return false
	})
	now := time.Now().Unix()
	for pid, seen := range t.resumeSeen {
		if seen.at < now-60 && !slices.ContainsFunc(t.resume, func(r object) bool { return r["owner"].(object)["pid"] == pid }) {
			if seen.at == 0 || t.ownerBorn(pid) != seen.born {
				delete(t.resumeSeen, pid)
			}
		}
	}
	if n != len(t.resume) {
		t.resumeChanged("owner_exited")
	}
}

func (t *Terminal) resumeChanged(reason string) {
	t.chooseResume()
	t.emitResume(reason)
}

func (t *Terminal) emitResume(reason string) {
	records := make([]object, len(t.resume))
	for i, r := range t.resume {
		records[i] = maps.Clone(r)
		for _, k := range []string{"command", "reported_command", "env", "program_path"} {
			delete(records[i], k)
		}
	}
	t.emit("program_resume_changed", object{"reason": reason, "records": records})
}
