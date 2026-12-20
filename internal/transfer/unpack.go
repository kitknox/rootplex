package transfer

import (
	"archive/tar"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type manifest struct{ roots, entries, size int64 }

func (b *Block) unpack(ctx context.Context, name string, args object, selection *downloadSelection) (object, Stream, error) {
	want := manifest{number(args, "roots"), number(args, "entries"), number(args, "size")}
	if want.roots < 1 || want.entries < want.roots || want.size < 0 {
		return nil, nil, errors.New("invalid upload counts")
	}
	path := b.resolve(name)
	parent, rename := path, ""
	info, err := os.Stat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	if info == nil || !info.IsDir() {
		if strings.HasSuffix(name, "/") || want.roots != 1 {
			return nil, nil, fmt.Errorf("%s is not a directory", path)
		}
		parent, rename = filepath.Dir(path), filepath.Base(path)
	}
	if selection != nil && selection.requireRename && rename == "" {
		return nil, nil, errors.New("remote source has no known basename, specify a new destination name")
	}
	if err := checkSpace(parent, want.size); err != nil {
		return nil, nil, err
	}
	return object{"path": path}, b.fileStream(ctx, func(ctx context.Context, read func() ([]byte, error), write func([]byte) error) error {
		holder, err := os.OpenRoot(parent)
		if err != nil {
			return err
		}
		defer holder.Close()
		tmp := ".rootplex-" + rand.Text()
		if err := holder.Mkdir(tmp, 0700); err != nil {
			return err
		}
		defer holder.RemoveAll(tmp)
		stage, err := holder.OpenRoot(tmp)
		if err != nil {
			return err
		}
		defer stage.Close()
		items, err := extract(stage, &frameReader{ctx: ctx, read: read}, want, selection)
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := place(holder, tmp, items, rename); err != nil {
			return err
		}
		return write(nil)
	}), nil
}

type item struct {
	name string
	dir  bool
	mode os.FileMode
	mod  time.Time
}

// Extract only in a private directory. Directory entries must precede their
// children, so a previously unpacked symlink can never become a parent.
func extract(stage *os.Root, r *frameReader, want manifest, selection *downloadSelection) ([]item, error) {
	return extractArchive(stage, r, want, selection, nil)
}

// A dropped directory has no manifest. Apply the same private-root and
// archive validation with upper bounds instead of an exact entry count.
func extractArchive(stage *os.Root, r *frameReader, want manifest, selection *downloadSelection, drop *DropBatch) ([]item, error) {
	tr := tar.NewReader(r)
	var got manifest
	var entries []item
	dirs := map[string]bool{".": true}
	matched := map[string]bool{}
	for {
		before := r.count
		h, err := tr.Next()
		if err == io.EOF {
			// The Go tar reader accepts a missing or partial end marker,
			// but this protocol requires both complete zero blocks.
			pad := (512 - before%512) % 512
			if r.count-before != pad+1024 || got.roots != want.roots || (drop == nil && got != want) {
				return nil, errors.New("incomplete tar or incorrect upload counts")
			}
			if selection != nil && len(matched) != len(selection.names)+len(selection.globs) {
				return nil, errors.New("download omitted a requested source")
			}
			if _, err := r.Read(make([]byte, 1)); err != io.EOF {
				return nil, errors.New("unexpected data after tar or missing end-of-input")
			}
			return entries, nil
		}
		if err != nil {
			return nil, err
		}
		entry := item{h.Name, h.Typeflag == tar.TypeDir, os.FileMode(h.Mode) & 0777, h.ModTime}
		if entry.dir {
			entry.name = strings.TrimSuffix(entry.name, "/")
		}
		if !fs.ValidPath(entry.name) || entry.name == "." || !dirs[filepath.Dir(entry.name)] {
			return nil, fmt.Errorf("unsafe or unordered tar entry %q", entry.name)
		}
		if filepath.Dir(entry.name) == "." {
			if selection != nil {
				if err := selection.checkRoot(entry.name, h.Typeflag, matched); err != nil {
					return nil, err
				}
			}
			got.roots++
		}
		got.entries++
		if got.roots > want.roots || got.entries > want.entries || h.Size < 0 || h.Size > want.size-got.size || (h.Typeflag != tar.TypeReg && h.Size != 0) {
			return nil, errors.New("archive exceeds declared upload")
		}
		if drop != nil {
			if err := drop.charge(h.Size); err != nil {
				return nil, err
			}
			if err := checkSpace(stage.Name(), h.Size+drop.reserve); err != nil {
				return nil, err
			}
		}
		got.size += h.Size
		switch h.Typeflag {
		case tar.TypeDir:
			err = stage.Mkdir(entry.name, 0700)
			dirs[entry.name] = true
		case tar.TypeSymlink:
			err = stage.Symlink(h.Linkname, entry.name)
		case tar.TypeReg:
			err = writeFile(stage, entry, tr)
		default:
			return nil, fmt.Errorf("unsupported entry type for %q", entry.name)
		}
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
}

func writeFile(stage *os.Root, entry item, source io.Reader) error {
	f, err := stage.OpenFile(entry.name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, source)
	if err == nil {
		err = setAttributes(f, entry)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

func setAttributes(f *os.File, entry item) error {
	tv := syscall.NsecToTimeval(entry.mod.UnixNano())
	if err := syscall.Futimes(int(f.Fd()), []syscall.Timeval{tv, tv}); err != nil {
		return err
	}
	return f.Chmod(entry.mode)
}

// Preflight every clash before moving anything. A new subtree is one rename,
// an existing directory is merged without changing its permission bits.
func place(holder *os.Root, tmp string, entries []item, rename string) error {
	type move struct{ from, to string }
	var moves []move
	var newDirs []item
	insideNew := map[string]bool{}
	for _, entry := range entries {
		if insideNew[filepath.Dir(entry.name)] {
			if entry.dir {
				newDirs = append(newDirs, entry)
				insideNew[entry.name] = true
			}
			continue
		}
		to := entry.name
		if rename != "" {
			to = rename
		}
		if to == tmp {
			return errors.New("destination conflicts with temporary directory")
		}
		prev, err := holder.Lstat(to)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if prev != nil {
			if prev.IsDir() != entry.dir {
				return fmt.Errorf("directory/file conflict at %q", to)
			}
			if entry.dir {
				continue
			}
		}
		if entry.dir {
			newDirs = append(newDirs, entry)
			insideNew[entry.name] = true
		}
		moves = append(moves, move{filepath.Join(tmp, entry.name), to})
	}
	// Finalize child directories before their parents might become read-only.
	for i := len(newDirs) - 1; i >= 0; i-- {
		entry := newDirs[i]
		f, err := holder.Open(filepath.Join(tmp, entry.name))
		if err != nil {
			return err
		}
		err = setAttributes(f, entry)
		f.Close()
		if err != nil {
			return err
		}
	}
	for _, op := range moves {
		if err := holder.Rename(op.from, op.to); err != nil {
			return err
		}
	}
	return nil
}
