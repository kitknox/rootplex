package transfer

import (
	"archive/tar"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

type downloadSelection struct {
	names, globs             map[string]bool
	recursive, requireRename bool
}

// UnpackLocal binds download placement to the original command arguments.
// Only counts come from the remote plan.
func (b *Block) UnpackLocal(paths []string, recursive bool, dest string, plan object) (Stream, error) {
	roots := number(plan, "roots")
	if len(paths) == 0 || roots < int64(len(paths)) || (!recursive && number(plan, "entries") != roots) {
		return nil, errors.New("download counts do not match the requested sources")
	}
	s := &downloadSelection{names: map[string]bool{}, globs: map[string]bool{}, recursive: recursive}
	for _, path := range paths {
		if path == "" {
			return nil, errors.New("empty source path")
		}
		if path == "~" || strings.HasPrefix(path, "~/") {
			path = strings.TrimLeft(path[1:], "/")
		}
		name := filepath.Base(filepath.Clean(path))
		switch {
		case name == "." || name == "..":
			// Only the peer knows its home and working directory names.
			// A forced rename keeps that choice out of the destination.
			if !recursive || len(paths) != 1 {
				return nil, errors.New("unnamed remote directory requires a separate recursive copy")
			}
			s.requireRename = true
		case strings.ContainsAny(name, "*?[\\"):
			if _, err := filepath.Match(name, ""); err != nil {
				return nil, err
			}
			s.globs[name] = true
		case name == "/" || s.names[name]:
			return nil, fmt.Errorf("invalid or duplicate source name %q", name)
		default:
			s.names[name] = true
		}
	}
	if len(s.globs) == 0 && roots != int64(len(paths)) {
		return nil, errors.New("unexpected number of download roots")
	}
	_, stream, err := b.unpack(b.ctx, dest, plan, s)
	return stream, err
}

func (s *downloadSelection) checkRoot(name string, kind byte, matched map[string]bool) error {
	if s.requireRename {
		if kind != tar.TypeDir {
			return fmt.Errorf("expected a directory at %q", name)
		}
		return nil
	}
	if kind != tar.TypeReg && !(s.recursive && kind == tar.TypeDir) {
		return fmt.Errorf("unexpected download type for %q", name)
	}
	allowed := s.names[name]
	if allowed {
		matched[name] = true
	}
	for pattern := range s.globs {
		if ok, err := filepath.Match(pattern, name); err != nil {
			return err
		} else if ok {
			matched[pattern] = true
			allowed = true
		}
	}
	if !allowed {
		return fmt.Errorf("unexpected download name %q", name)
	}
	return nil
}
