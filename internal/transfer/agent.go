package transfer

import (
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// A terminal's process keeps one stable SSH_AUTH_SOCK across window transfers.
// One symlink selects its session and a second selects that session's agent.
var agents struct {
	sync.Mutex
	dir    string
	active map[string]*tunnel
}

func agentPath(kind, id string) (string, error) {
	if agents.dir == "" {
		// macOS TMPDIR can itself exceed the Unix socket path length limit.
		dir, err := os.MkdirTemp("/tmp", "rootplex-")
		if err != nil {
			return "", err
		}
		agents.dir = dir
		agents.active = make(map[string]*tunnel)
	}
	hash := sha256.Sum256([]byte(id))
	return filepath.Join(agents.dir, fmt.Sprintf("%s-%x", kind, hash[:16])), nil
}

func linkTo(path, target string) error {
	if target == "" {
		err := os.Remove(path)
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if dest, err := os.Readlink(path); err == nil && dest == target {
		return nil
	}
	tmp := filepath.Join(agents.dir, rand.Text())
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func sessionPath(id string) string {
	path, err := agentPath("s", id)
	if err != nil {
		return os.Getenv("SSH_AUTH_SOCK")
	}
	if agents.active[id] == nil {
		linkTo(path, os.Getenv("SSH_AUTH_SOCK"))
	}
	return path
}

func SessionAgentPath(sessionID string) string {
	agents.Lock()
	defer agents.Unlock()
	return sessionPath(sessionID)
}

// TerminalAgentPath returns the initial SSH_AUTH_SOCK or updates its target
// when a block moves to a different session.
func TerminalAgentPath(sessionID, blockID string) string {
	agents.Lock()
	defer agents.Unlock()
	session := sessionPath(sessionID)
	path, err := agentPath("t", blockID)
	if err != nil || linkTo(path, session) != nil {
		return session
	}
	return path
}

func registerAgent(t *tunnel) error {
	agents.Lock()
	defer agents.Unlock()
	path, err := agentPath("s", t.sessionID)
	if err != nil {
		return err
	}
	if err := linkTo(path, t.addr); err != nil {
		return err
	}
	old := agents.active[t.sessionID]
	agents.active[t.sessionID] = t
	if old != nil {
		go func() {
			old.close()
			if old.emit != nil {
				old.emit("exit", object{})
			}
		}()
	}
	return nil
}

func removeAgent(t *tunnel) {
	agents.Lock()
	defer agents.Unlock()
	if agents.active[t.sessionID] == t {
		delete(agents.active, t.sessionID)
		sessionPath(t.sessionID)
	}
}

// Cleanup removes temporary SSH agent links after all the blocks are closed.
func Cleanup() {
	agents.Lock()
	defer agents.Unlock()
	if agents.dir != "" {
		os.RemoveAll(agents.dir)
		agents.dir = ""
		agents.active = nil
	}
}
