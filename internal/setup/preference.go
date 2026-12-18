package setup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

func ConfigDir() string {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if !filepath.IsAbs(dir) {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "rootplex")
}

// LocalServers lists the socket names that bypass the saved host directory.
func LocalServers() []string {
	return []string{"rootplex", "rex"}
}

// Store only a local name. Resolve its socket in the current user's state
// directory each time, independently of the server's Lua configuration.
func ServerPreference() (string, error) {
	path := filepath.Join(ConfigDir(), "active-server")
	if !filepath.IsAbs(path) {
		return "", nil
	}
	data, err := read(path)
	if err != nil || data == nil {
		return "", err
	}
	name := strings.TrimSpace(string(data))
	if !slices.Contains(LocalServers(), name) {
		return "", fmt.Errorf("invalid selection in %s. Run rootplex use default to reset it", path)
	}
	return name, nil
}

func SetServerPreference(name string) error {
	if name != "default" && !slices.Contains(LocalServers(), name) {
		return errors.New("choose rootplex, rex or default")
	}
	return savePreference("active-server", name)
}

// TermProgram reads the server account's preference for each new process.
// A missing or damaged preference must not prevent launching a shell.
func TermProgram() string {
	path := filepath.Join(ConfigDir(), "term-program")
	if filepath.IsAbs(path) {
		if data, err := read(path); err == nil && strings.TrimSpace(string(data)) == "rex" {
			return "rex"
		}
	}
	return "rootplex"
}

// SimulatorEnabled is shared by offline commands and the running server.
// Only an explicit opt-in on a Mac enables device access.
func SimulatorEnabled() bool {
	if runtime.GOOS != "darwin" {
		return false
	}
	path := filepath.Join(ConfigDir(), "simulator")
	if !filepath.IsAbs(path) {
		return false
	}
	data, err := read(path)
	return err == nil && strings.TrimSpace(string(data)) == "on"
}

func SetSimulatorEnabled(enabled bool) error {
	if !enabled {
		return savePreference("simulator", "default")
	}
	if runtime.GOOS != "darwin" {
		return errors.New("Xcode simulators require macOS")
	}
	return savePreference("simulator", "on")
}

func savePreference(file, name string) error {
	path := filepath.Join(ConfigDir(), file)
	if !filepath.IsAbs(path) {
		return errors.New("set HOME or XDG_CONFIG_HOME to save a preference")
	}
	info, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if info != nil && !info.Mode().IsRegular() {
		return fmt.Errorf("expected a regular preference file at %s", path)
	}
	if name == "default" {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	return replace(path, []byte(name+"\n"))
}
