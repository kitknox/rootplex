// Package setup manages optional per-account service and terminal integration.
// None of these operations requires a running multiplexer or contacts one.
package setup

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func Run(args []string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	if !filepath.IsAbs(home) {
		return errors.New("expected an absolute home directory")
	}
	if len(args) > 0 && args[0] == "terminfo" {
		return terminfo(home, args[1:])
	}
	if len(args) > 1 && args[0] == "server" && (args[1] == "install" || args[1] == "uninstall") {
		return service(home, args[1], args[2:])
	}
	return errors.New("expected server install, server uninstall, or terminfo")
}

func report(asJSON bool, v any, format string, values ...any) error {
	if asJSON {
		return json.NewEncoder(os.Stdout).Encode(v)
	}
	_, err := fmt.Printf(format+"\n", values...)
	return err
}

// Do not follow symlinks or replace special files while editing user config.
func read(path string) ([]byte, error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("refusing to edit non-regular file %s", path)
	}
	return os.ReadFile(path)
}

func replace(path string, content []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".rootplex-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(content)
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
