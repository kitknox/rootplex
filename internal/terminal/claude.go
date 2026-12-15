package terminal

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Claude starts hooks in a separate session without a controlling tty.
// Only write to the pane device if a Claude ancestor owns that very PTY.
// The server independently verifies the token, owner and executable.
func ReportClaudeSession(input io.Reader) {
	token, path := os.Getenv("OSC7577_TOKEN"), os.Getenv("ROOTPLEX_TTY")
	if token == "" || !absolute(path) || !(strings.HasPrefix(path, "/dev/ttys") || strings.HasPrefix(path, "/dev/pts/")) {
		return
	}
	exe, err := exec.LookPath("claude")
	if err != nil {
		return
	}
	pid := os.Getppid()
	for i := 0; i < 8 && pid > 1; i++ {
		if sameProgram(executablePath(pid), exe) {
			tty, err := os.OpenFile(path, os.O_WRONLY|unix.O_NOCTTY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
			if err != nil {
				return
			}
			defer tty.Close()
			var stat unix.Stat_t
			if unix.Fstat(int(tty.Fd()), &stat) != nil || stat.Mode&unix.S_IFMT != unix.S_IFCHR || ownerStart(pid, os.Getuid(), uint32(stat.Rdev)) == 0 {
				return
			}
			reportClaude(input, tty, pid, token)
			return
		}
		_, pid = processInfo(pid)
	}
}

func reportClaude(input io.Reader, tty io.Writer, pid int, token string) {
	var event struct {
		Name string `json:"hook_event_name"`
		ID   string `json:"session_id"`
	}
	if json.NewDecoder(io.LimitReader(input, 1<<20)).Decode(&event) != nil || event.Name != "SessionStart" || !canonicalUUID.MatchString(event.ID) {
		return
	}
	encode := base64.StdEncoding.EncodeToString
	body := fmt.Sprintf("pid=%d:time=%d:argv=%s,%s,%s", pid, time.Now().Unix(), encode([]byte("claude")), encode([]byte("--resume")), encode([]byte(event.ID)))
	sum := sha256.Sum256([]byte(body + ":" + token))
	fmt.Fprintf(tty, "\x1b]7577;%s:mac=%x\x1b\\", body, sum)
}
