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

func (b *Block) download(ctx context.Context, args object) (object, Stream, error) {
	path := b.resolve(str(args, "path"))
	f, info, err := openFile(path)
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
		f, fi, err := openFile(path)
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
	paths    []string
	complete int
	done     chan struct{}
	err      error
}

// All streams in a batch wait until the whole group has been written and the
// paste has been accepted. The index, not arrival order, determines the paste.
func (b *Block) join(key batchKey, count, index int) (*batch, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	group := b.batches[key]
	if group == nil {
		group = &batch{paths: make([]string, count), done: make(chan struct{})}
		b.batches[key] = group
	}
	if len(group.paths) != count || group.paths[index] != "" {
		return nil, errors.New("inconsistent upload batch or duplicate index")
	}
	group.paths[index] = "pending"
	return group, nil
}

func (b *Block) finish(key batchKey, group *batch, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.batches[key] == group {
		group.err = err
		delete(b.batches, key)
		close(group.done)
	}
}

func (b *Block) pasted(ctx context.Context, key batchKey, group *batch, index int, path string) error {
	b.mu.Lock()
	group.paths[index] = quote(path)
	group.complete++
	ready := group.complete == len(group.paths) && b.batches[key] == group
	b.mu.Unlock()
	if ready {
		err := ctx.Err()
		if err == nil {
			err = b.Paste(strings.Join(group.paths, " "))
		}
		b.finish(key, group, err)
	}
	select {
	case <-group.done:
	case <-ctx.Done():
		b.finish(key, group, ctx.Err())
	case <-time.After(10 * time.Minute):
		b.finish(key, group, errors.New("upload batch timed out"))
	}
	return group.err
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
		group, err := b.join(key, count, index)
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
		if err = b.pasted(ctx, key, group, index, path); err != nil {
			return err
		}
		// Once the terminal has the path it must remain valid even if the
		// client disconnects before receiving the final acknowledgement.
		dir = ""
		return write(nil)
	}), nil
}
