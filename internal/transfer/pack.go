package transfer

import (
	"archive/tar"
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

type source struct {
	path, name string
	info       os.FileInfo
}

// PackLocal copies exactly the filenames passed by the local shell. Only
// remote download requests support pattern matching.
func (b *Block) PackLocal(paths []string, recursive bool) (object, Stream, error) {
	return b.pack(b.ctx, object{"paths": paths, "recursive": recursive}, true)
}

func (b *Block) pack(ctx context.Context, args object, literal bool) (object, Stream, error) {
	var patterns []string
	switch paths := args["paths"].(type) {
	case []string:
		patterns = paths
	case []any:
		for _, p := range paths {
			name, _ := p.(string)
			patterns = append(patterns, name)
		}
	}
	if len(patterns) == 0 {
		return nil, nil, errors.New("no paths specified")
	}
	var files []source
	var size int64
	roots := map[string]bool{}
	for _, pattern := range patterns {
		if pattern == "" {
			return nil, nil, errors.New("empty source path")
		}
		matches := []string{pattern}
		if literal {
			if !filepath.IsAbs(pattern) {
				matches[0] = filepath.Join(b.wd, pattern)
			}
		} else {
			var err error
			matches, err = filepath.Glob(b.resolve(pattern))
			if err != nil {
				return nil, nil, err
			}
		}
		if len(matches) == 0 {
			return nil, nil, fmt.Errorf("%s: %w", pattern, os.ErrNotExist)
		}
		for _, match := range matches {
			name := filepath.Base(match)
			if !fs.ValidPath(name) || name == "." || roots[name] {
				return nil, nil, fmt.Errorf("invalid or duplicate source name %q", name)
			}
			roots[name] = true
			// Follow the source named by the user, keeping nested symlinks.
			base, err := filepath.EvalSymlinks(match)
			if err != nil {
				return nil, nil, err
			}
			err = filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if err = b.ctx.Err(); err != nil {
					return err
				}
				if err = ctx.Err(); err != nil {
					return err
				}
				if path == base && d.IsDir() && args["recursive"] != true {
					return fmt.Errorf("%s is a directory (use -r)", path)
				}
				info, err := d.Info()
				if err != nil {
					return err
				}
				switch {
				case info.Mode().IsRegular():
					if info.Size() > math.MaxInt64-size {
						return errors.New("download too large")
					}
					size += info.Size()
				case info.IsDir(), info.Mode()&os.ModeSymlink != 0:
				case path == base:
					return fmt.Errorf("unsupported file type: %s", path)
				default:
					return nil
				}
				files = append(files, source{path, name + strings.TrimPrefix(path, base), info})
				return nil
			})
			if err != nil {
				return nil, nil, err
			}
		}
	}
	result := object{"roots": len(roots), "entries": len(files), "size": size}
	return result, b.fileStream(ctx, func(ctx context.Context, _ func() ([]byte, error), write func([]byte) error) error {
		out := bufio.NewWriterSize(frameWriter{ctx, write}, chunkSize)
		tw := tar.NewWriter(out)
		for _, file := range files {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := file.pack(tw); err != nil {
				return err
			}
		}
		if err := tw.Close(); err != nil {
			return err
		}
		if err := out.Flush(); err != nil {
			return err
		}
		return write(nil)
	}), nil
}

func (s source) pack(tw *tar.Writer) error {
	// Build the PAX header explicitly. Owner names and IDs are private to
	// this machine, and special mode bits are not part of a copy.
	h := tar.Header{Format: tar.FormatPAX, Name: s.name, Mode: int64(s.info.Mode().Perm()), ModTime: s.info.ModTime()}
	switch {
	case s.info.IsDir():
		h.Typeflag = tar.TypeDir
		h.Name += "/"
	case s.info.Mode()&os.ModeSymlink != 0:
		link, err := os.Readlink(s.path)
		if err != nil {
			return err
		}
		h.Typeflag, h.Linkname = tar.TypeSymlink, link
	default:
		h.Typeflag, h.Size = tar.TypeReg, s.info.Size()
	}
	if err := tw.WriteHeader(&h); err != nil {
		return err
	}
	if h.Typeflag != tar.TypeReg {
		return nil
	}
	f, info, err := openFile(s.path)
	if err != nil {
		return err
	}
	defer f.Close()
	if !sameSource(s.info, info) {
		return fmt.Errorf("source changed: %s", s.path)
	}
	if _, err = io.CopyN(tw, f, h.Size); err != nil {
		return err
	}
	current, err := f.Stat()
	if err != nil {
		return err
	}
	if !sameSource(s.info, current) {
		return fmt.Errorf("source changed during transfer: %s", s.path)
	}
	return nil
}

func sameSource(start, current os.FileInfo) bool {
	if !os.SameFile(start, current) || start.Size() != current.Size() || !start.ModTime().Equal(current.ModTime()) {
		return false
	}
	return changeTime(start.Sys().(*syscall.Stat_t)).Equal(changeTime(current.Sys().(*syscall.Stat_t)))
}
