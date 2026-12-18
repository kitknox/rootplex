package transfer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
)

func (b *Block) list(args object) object {
	path := b.resolve(str(args, "path"))
	result := object{"path": path, "home": b.home, "status": "ok", "truncated": false, "entries": []object{}}
	dir, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err == nil {
		defer dir.Close()
		var entries []object
		entries, result["truncated"], err = matching(dir, args)
		if err == nil {
			result["entries"] = entries
			return result
		}
	}
	switch {
	case errors.Is(err, os.ErrNotExist):
		result["status"] = "missing"
	case errors.Is(err, syscall.ENOTDIR):
		result["status"] = "not_dir"
	default:
		result["status"] = "denied"
	}
	return result
}

func matching(dir *os.File, args object) ([]object, bool, error) {
	entries := []object{}
	limit := number(args, "limit")
	if limit <= 0 {
		limit = 2000
	}
	prefix := strings.ToLower(str(args, "prefix"))
	budget := 900 << 10
	for {
		children, err := dir.ReadDir(256)
		if err == io.EOF {
			return entries, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		for _, child := range children {
			if !strings.HasPrefix(strings.ToLower(child.Name()), prefix) {
				continue
			}
			entry := object{"name": child.Name()}
			isDir := child.IsDir()
			if child.Type()&os.ModeSymlink != 0 {
				fi, e := os.Stat(filepath.Join(dir.Name(), child.Name()))
				if e != nil {
					continue
				}
				isDir = fi.IsDir()
				entry["symlink"] = true
			}
			if !isDir {
				if args["files"] != true {
					continue
				}
				entry["file"] = true
			}
			budget -= 6*len(child.Name()) + 42
			if int64(len(entries)) == limit || budget < 0 {
				return entries, true, nil
			}
			entries = append(entries, entry)
		}
	}
}

// A version incorporates change time as well as modification time, so touching
// an edited file back to its original mtime doesn't reuse a cached copy.
func version(fi os.FileInfo) string {
	stat, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	change := changeTime(stat)
	if time.Since(change) < time.Second || time.Since(fi.ModTime()) < time.Second {
		return ""
	}
	hash := sha256.Sum256([]byte(fmt.Sprint(stat.Dev, stat.Ino, change.UnixNano(), fi.ModTime().UnixNano(), fi.Size())))
	return hex.EncodeToString(hash[:])
}

func openFile(path string) (*os.File, os.FileInfo, error) {
	// A request for a FIFO mustn't wait for a writer.
	fi, err := os.Stat(path)
	if err != nil {
		return nil, nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("not a regular file: %s", path)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil || !os.SameFile(info, fi) || !info.Mode().IsRegular() {
		f.Close()
		return nil, nil, fmt.Errorf("file changed: %s", path)
	}
	return f, info, nil
}

// Both ticket preparation and stream opening must enforce the same
// directory boundary, including when an image is replaced by a symlink.
func openAsset(dir, name string) (*os.File, os.FileInfo, error) {
	if !filepath.IsLocal(name) {
		return nil, nil, errors.New("asset must be relative")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	info, err := root.Stat(name)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, errors.New("asset is not a regular file")
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || !os.SameFile(info, fi) {
		f.Close()
		return nil, nil, errors.New("asset changed")
	}
	return f, fi, nil
}

func (b *Block) download(ctx context.Context, args object) (object, Stream, error) {
	name := str(args, "path")
	path := b.resolve(name)
	open := func() (*os.File, os.FileInfo, error) { return openFile(path) }
	if source := str(args, "relative_to"); source != "" {
		dir := filepath.Dir(b.resolve(source))
		path = filepath.Join(dir, name)
		open = func() (*os.File, os.FileInfo, error) { return openAsset(dir, name) }
	}
	f, info, err := open()
	if err != nil {
		return nil, nil, err
	}
	f.Close()
	result := object{"name": info.Name(), "path": path, "size": info.Size(), "modified_at": info.ModTime().UTC().Format(time.RFC3339Nano)}
	v := version(info)
	if v != "" {
		result["version"] = v
		if str(args, "if_none_match") == v {
			result["not_modified"] = true
			return result, nil, nil
		}
	}
	// Don't retain a file descriptor while the ticket is outstanding. Verify
	// file identity before opening the stream and the cache version on finish.
	return result, b.fileStream(ctx, func(ctx context.Context, _ func() ([]byte, error), write func([]byte) error) error {
		f, fi, err := open()
		if err != nil {
			return err
		}
		defer f.Close()
		if !os.SameFile(info, fi) {
			return errors.New("file replaced before download")
		}
		if _, err = io.Copy(frameWriter{ctx, write}, f); err != nil {
			return err
		}
		if v != "" {
			if fi, err = f.Stat(); err != nil || version(fi) != v {
				return errors.New("file changed during download")
			}
		}
		return write(nil)
	}), nil
}

type batchKey struct{ client, id string }

type batch struct {
	resolve  sync.Once
	paths    []string
	complete int
	done     chan struct{}
	err      error
}

// All streams in a batch wait until the whole group has been written and the
// paste has been accepted. The index, not arrival order, determines the paste.
func (b *Block) join(key batchKey, count, index int, drop *DropBatch) (*batch, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var group *batch
	if drop != nil {
		// All refs from a drop share the same result, even if one stream
		// fails before another has redeemed its reference.
		group = drop.group
		select {
		case <-group.done:
			if group.err != nil {
				return nil, group.err
			}
			return nil, errors.New("drop already completed")
		default:
		}
	} else {
		group = b.batches[key]
		if group == nil {
			group = newBatch(count)
			b.batches[key] = group
		}
	}
	if len(group.paths) != count || index < 0 || index >= count || group.paths[index] != "" {
		return nil, errors.New("inconsistent upload batch or duplicate index")
	}
	group.paths[index] = "pending"
	return group, nil
}

func newBatch(count int) *batch {
	return &batch{paths: make([]string, count), done: make(chan struct{})}
}

// The first failure or the final paste owns the outcome. In particular,
// cancellation during Paste must wait for its result before removing files.
// Never hold the block mutex while calling into a terminal.
func (b *Block) finish(key batchKey, group *batch, err error) {
	group.resolve.Do(func() {
		if err == nil {
			err = b.Paste(strings.Join(group.paths, " "))
		}
		group.err = err
		b.mu.Lock()
		if b.batches[key] == group {
			delete(b.batches, key)
		}
		b.mu.Unlock()
		close(group.done)
	})
}

func (b *Block) pasted(ctx context.Context, key batchKey, group *batch, index int, path string, drop *DropBatch) error {
	b.mu.Lock()
	group.paths[index] = quote(path)
	group.complete++
	ready := group.complete == len(group.paths)
	b.mu.Unlock()
	if ready {
		b.finish(key, group, ctx.Err())
		return group.err
	}
	// An early item may be waiting on a much larger sibling. Time out
	// abandoned drops, without imposing a wall-clock limit on active ones.
	const idle = 10 * time.Minute
	timer := time.NewTimer(idle)
	defer timer.Stop()
	for {
		select {
		case <-group.done:
			return group.err
		case <-ctx.Done():
			b.finish(key, group, ctx.Err())
			return group.err
		case <-timer.C:
			if drop != nil {
				if remaining := idle - time.Since(drop.LastProgress()); remaining > 0 {
					timer.Reset(remaining)
					continue
				}
			}
			b.finish(key, group, errors.New("upload batch timed out"))
			return group.err
		}
	}
}

func quote(path string) string {
	return "'" + strings.ReplaceAll(path, "'", "'\\''") + "'"
}

func (b *Block) upload(ctx context.Context, client string, args object) (object, Stream, error) {
	if b.Paste == nil {
		return nil, nil, errors.New("terminal paste unavailable")
	}
	name := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, filepath.Base(str(args, "name")))
	if name == "" || name == "." || name == ".." || name == "/" || len(name) > 255 {
		return nil, nil, errors.New("invalid upload name")
	}
	size := number(args, "size")
	if size < 0 {
		return nil, nil, errors.New("invalid file size")
	}
	if err := checkSpace(os.TempDir(), size); err != nil {
		return nil, nil, err
	}
	key := batchKey{client, str(args, "batch")}
	count, index := 1, 0
	if key.id != "" {
		count, index = int(number(args, "count")), int(number(args, "index"))
		if count < 1 || count > 65536 || index < 0 || index >= count {
			return nil, nil, errors.New("invalid batch count or index")
		}
	} else {
		key.id = str(args, "ref")
	}
	return object{}, b.fileStream(ctx, func(ctx context.Context, read func() ([]byte, error), write func([]byte) error) (err error) {
		group, err := b.join(key, count, index, nil)
		if err != nil {
			return err
		}
		var dir string
		defer func() {
			if err != nil {
				b.finish(key, group, err)
				if dir != "" {
					os.RemoveAll(dir)
				}
			}
		}()
		dir, err = os.MkdirTemp("", "rootplex-upload-")
		if err != nil {
			return err
		}
		path := filepath.Join(dir, name)
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		reader := &frameReader{ctx: ctx, read: read}
		_, copyErr := io.CopyN(f, reader, size)
		closeErr := f.Close()
		if copyErr != nil {
			return fmt.Errorf("incomplete file: %w", copyErr)
		}
		if closeErr != nil {
			return closeErr
		}
		if _, err := reader.Read(make([]byte, 1)); err != io.EOF {
			return errors.New("file size does not match upload")
		}
		if err = b.pasted(ctx, key, group, index, path, nil); err != nil {
			return err
		}
		// Once the terminal has the path it must remain valid even if the
		// client disconnects before receiving the final acknowledgement.
		dir = ""
		return write(nil)
	}), nil
}

func ValidDropName(name string) bool {
	return name != "" && name != "." && name != ".." && len(name) <= 255 && filepath.Base(name) == name && strings.IndexFunc(name, unicode.IsControl) < 0
}

// DropBatch shares an idle clock and a disk budget across all the byte
// streams of one drop. A directory has no declared size. Even files may
// omit it, so charge the actual tar headers before creating entries.
type DropBatch struct {
	group     *batch
	id        string
	count     int
	mu        sync.Mutex
	progress  time.Time
	remaining int64
	reserve   int64
}

const maxDropBytes int64 = 1 << 40

func NewDropBatch(id string, items []any) (*DropBatch, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(os.TempDir(), &stat); err != nil {
		return nil, err
	}
	// Keep ten percent of initial free space (up to one GiB) for other writes.
	free := int64(stat.Bavail) * int64(stat.Bsize)
	if free <= 0 {
		return nil, errors.New("no temporary space for drop")
	}
	reserve := min(free/10, 1<<30)
	limit := min(maxDropBytes, free-reserve)
	var declared int64
	for _, v := range items {
		item, _ := v.(object)
		if item["kind"] != "file" || item["size"] == nil {
			continue
		}
		size := number(item, "size")
		if size < 0 || size > limit-declared {
			return nil, errors.New("invalid size or insufficient space for drop")
		}
		declared += size
	}
	return &DropBatch{group: newBatch(len(items)), id: id, count: len(items), progress: time.Now(), remaining: limit, reserve: reserve}, nil
}

func (d *DropBatch) NoteProgress() {
	d.mu.Lock()
	d.progress = time.Now()
	d.mu.Unlock()
}

func (d *DropBatch) LastProgress() time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.progress
}

func (d *DropBatch) charge(size int64) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if size < 0 || size > d.remaining {
		return errors.New("drop exceeds batch size limit")
	}
	d.remaining -= size
	return nil
}

// Each requested item travels as an independent one-root tar. Keep it
// out of the working tree, like upload_begin, and paste only as a batch.
func (b *Block) Drop(ctx context.Context, client string, drop *DropBatch, index int, item object) Stream {
	key := batchKey{client, drop.id}
	run := b.fileStream(ctx, func(ctx context.Context, read func() ([]byte, error), write func([]byte) error) (err error) {
		group, err := b.join(key, drop.count, index, drop)
		if err != nil {
			return err
		}
		var dir string
		defer func() {
			if err != nil && dir != "" {
				os.RemoveAll(dir)
			}
		}()
		dir, err = os.MkdirTemp("", "rootplex-drop-")
		if err != nil {
			return err
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			return err
		}
		defer root.Close()
		want := manifest{1, 65536, maxDropBytes}
		folder := item["kind"] == "directory"
		if !folder {
			want.entries = 1
			if item["size"] != nil {
				want.size = number(item, "size")
				if want.size < 0 {
					return errors.New("invalid drop size")
				}
			}
		}
		var sinceCheck int64
		next := func() ([]byte, error) {
			data, err := read()
			if err == nil && len(data) > 0 {
				drop.NoteProgress()
				sinceCheck += int64(len(data))
				if sinceCheck >= 8<<20 {
					if err := checkSpace(dir, drop.reserve); err != nil {
						return nil, err
					}
					sinceCheck = 0
				}
			}
			return data, err
		}
		entries, err := extractArchive(root, &frameReader{ctx: ctx, read: next}, want, nil, drop)
		if err != nil {
			return err
		}
		name := str(item, "name")
		if entries[0].name != name || entries[0].dir != folder {
			return errors.New("drop metadata mismatch")
		}
		if !folder {
			info, e := root.Lstat(name)
			if e != nil || !info.Mode().IsRegular() || (item["size"] != nil && info.Size() != want.size) {
				return errors.New("invalid dropped file")
			}
		}
		if err = b.pasted(ctx, key, group, index, filepath.Join(dir, name), drop); err != nil {
			return err
		}
		dir = ""
		return write(nil)
	})

	// fileStream can return before entering the callback if its context
	// has already been cancelled. That reference has still been consumed.
	return func(read func() ([]byte, error), write func([]byte) error) error {
		err := run(read, write)
		if err != nil {
			b.finish(key, drop.group, err)
		}
		return err
	}
}
