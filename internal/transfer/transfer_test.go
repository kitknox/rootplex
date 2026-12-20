package transfer

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	uploadRef   = "upload:50872e6f-7a94-49b6-bbc6-1f452297af41"
	downloadRef = "download:1b0a2ac0-1d1c-458d-ba94-cf525a0bcb6a"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func create(t *testing.T, flavor string, opts object) *Block {
	t.Helper()
	b, err := New(flavor, opts, nil)
	check(t, err)
	t.Cleanup(b.Close)
	return b
}

func (b *Block) call(t *testing.T, method string, args object) (object, Stream) {
	t.Helper()
	result, stream, err := b.Call("caller", method, args)
	check(t, err)
	return result, stream
}

func messages(data []byte) func() ([]byte, error) {
	return func() ([]byte, error) {
		n := min(769, len(data))
		frame := data[:n]
		data = data[n:]
		return frame, nil
	}
}

func discard([]byte) error { return nil }

func receive(t *testing.T, stream Stream) []byte {
	t.Helper()
	buf := new(bytes.Buffer)
	ended := false
	check(t, stream(nil, func(msg []byte) error {
		if len(msg) > chunkSize || ended {
			return errors.New("invalid bytes frame")
		}
		ended = len(msg) == 0
		_, err := buf.Write(msg)
		return err
	}))
	if !ended {
		t.Fatal("server omitted end-of-output frame")
	}
	return buf.Bytes()
}

func TestArchiveRoundTrip(t *testing.T) {
	base := t.TempDir()
	mkdir := func(name string) { check(t, os.MkdirAll(filepath.Join(base, name), 0755)) }
	put := func(name string, contents []byte) { check(t, os.WriteFile(filepath.Join(base, name), contents, 0700)) }
	read := func(name string) []byte {
		data, err := os.ReadFile(filepath.Join(base, name))
		check(t, err)
		return data
	}
	mkdir("src/sub")
	longName := strings.Repeat("ñ", 60)
	contents := bytes.Repeat([]byte("1234"), 55000)
	put("src/value", contents)
	put("src/sub/"+longName, []byte("hello"))
	check(t, os.Symlink("value", filepath.Join(base, "src/alias")))
	check(t, os.Symlink("src", filepath.Join(base, "from-link")))
	mtime := time.Unix(1649050051, 0)
	check(t, os.Chtimes(filepath.Join(base, "src/value"), mtime, mtime))
	b := create(t, "fs", object{"working_dir": base})
	args := object{"ref": downloadRef, "paths": []any{"from-*"}}
	if _, _, err := b.Call("caller", "download_begin", args); err == nil {
		t.Fatal("directory without recursive accepted")
	}
	args["recursive"] = true
	got, send := b.call(t, "download_begin", args)
	if got["roots"] != 1 || got["entries"] != 5 || got["size"] != int64(len(contents)+5) {
		t.Fatal(got)
	}
	archive := receive(t, send)
	got["ref"] = uploadRef
	got["path"] = "renamed"
	_, upload := b.call(t, "upload_begin", got)
	check(t, upload(messages(archive), discard))
	if string(read("renamed/sub/"+longName)) != "hello" || !bytes.Equal(read("renamed/alias"), contents) {
		t.Fatal("incorrect tree contents")
	}
	if info, err := os.Stat(filepath.Join(base, "renamed/value")); err != nil || info.Mode().Perm() != 0700 || !info.ModTime().Equal(mtime) {
		t.Fatalf("incorrect metadata %v %v", info, err)
	}
	mkdir("dest/from-link")
	put("dest/from-link/untouched", []byte("keep"))
	put("dest/from-link/value", nil)
	got["path"] = "dest"
	_, upload = b.call(t, "upload_begin", got)
	check(t, upload(messages(archive), discard))
	if string(read("dest/from-link/untouched")) != "keep" || !bytes.Equal(read("dest/from-link/value"), contents) {
		t.Fatal("directory merge failed")
	}
	mkdir("clash/from-link/value")
	put("clash/from-link/alias", []byte("remain"))
	got["path"] = "clash"
	_, upload = b.call(t, "upload_begin", got)
	if err := upload(messages(archive), discard); err == nil || string(read("clash/from-link/alias")) != "remain" {
		t.Fatal("clash replaced a file before preflight finished")
	}
}

func TestUnsafeOrTruncatedArchives(t *testing.T) {
	base := t.TempDir()
	guard := filepath.Join(base, "untouched")
	check(t, os.WriteFile(guard, []byte("original"), 0600))
	b := create(t, "fs", object{"working_dir": base})
	for _, tc := range []struct {
		name     string
		headers  []tar.Header
		truncate int
	}{
		{"traversal", []tar.Header{{Name: "../untouched"}}, 0},
		{"absolute", []tar.Header{{Name: guard}}, 0},
		{"symlink parent", []tar.Header{{Name: "x", Typeflag: tar.TypeSymlink, Linkname: base}, {Name: "x/untouched"}}, 0},
		{"hardlink", []tar.Header{{Name: "new", Typeflag: tar.TypeLink, Linkname: guard}}, 0},
		{"duplicate", []tar.Header{{Name: "untouched"}, {Name: "untouched"}}, 0},
		{"missing_end", []tar.Header{{Name: "untouched"}}, 512},
		{"no_end", []tar.Header{{Name: "untouched"}}, 1024},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			w := tar.NewWriter(&buf)
			for _, h := range tc.headers {
				check(t, w.WriteHeader(&h))
			}
			check(t, w.Close())
			_, upload := b.call(t, "upload_begin", object{"ref": uploadRef, "roots": 1, "entries": len(tc.headers), "size": 0})
			if err := upload(messages(buf.Bytes()[:buf.Len()-tc.truncate]), discard); err == nil {
				t.Fatal("accepted unsafe archive")
			}
			data, err := os.ReadFile(guard)
			check(t, err)
			if string(data) != "original" {
				t.Fatal("failed upload changed a file")
			}
			entries, err := os.ReadDir(base)
			check(t, err)
			if len(entries) != 1 {
				t.Fatalf("left staging files %v", entries)
			}
		})
	}
}

func TestTerminal(t *testing.T) {
	base := t.TempDir()
	b := create(t, "terminal", nil)
	b.Cwd = func() string { return base }
	check(t, os.WriteFile(filepath.Join(base, "file"), []byte("value"), 0600))
	check(t, os.Symlink("file", filepath.Join(base, "Link")))
	check(t, os.Symlink("absent", filepath.Join(base, "LinkBroken")))
	check(t, os.Mkdir(filepath.Join(base, "folder"), 0700))
	result, _ := b.call(t, "list_dir", object{"prefix": "li", "files": true})
	entries := result["entries"].([]object)
	if result["status"] != "ok" || result["path"] != base || len(entries) != 1 || entries[0]["name"] != "Link" || entries[0]["symlink"] != true || entries[0]["file"] != true {
		t.Fatal(result)
	}
	result, _ = b.call(t, "list_dir", object{"limit": 1, "files": true})
	if result["truncated"] != true {
		t.Fatal(result)
	}
	for name, status := range map[string]string{"absent": "missing", "file": "not_dir", "folder": "ok"} {
		result, _ = b.call(t, "list_dir", object{"path": name})
		if result["status"] != status {
			t.Fatal(result)
		}
	}
	args := object{"ref": downloadRef, "path": "Link"}
	result, stream := b.call(t, "download_begin", args)
	if string(receive(t, stream)) != "value" || result["name"] != "Link" || result["size"] != int64(5) {
		t.Fatal(result)
	}
	// Wait until the file can be cached. Versions include the change time.
	if result["version"] == nil {
		time.Sleep(1050 * time.Millisecond)
		result, _ = b.call(t, "download_begin", args)
	}
	args["if_none_match"] = result["version"]
	result, stream = b.call(t, "download_begin", args)
	if stream != nil || result["not_modified"] != true {
		t.Fatal(result)
	}
	check(t, os.WriteFile(filepath.Join(base, "file"), []byte("again"), 0600))
	_, stream = b.call(t, "download_begin", args)
	if string(receive(t, stream)) != "again" {
		t.Fatal("stale cache hit")
	}
}

func TestTerminalBatch(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	b := create(t, "terminal", nil)
	pasted := make(chan string, 1)
	b.Paste = func(s string) error { pasted <- s; return nil }
	errs := make(chan error, 2)
	for index, name := range []string{"../first one", "last'one\n"} {
		_, stream := b.call(t, "upload_begin", object{"ref": uploadRef, "size": 2, "batch": "test", "name": name, "index": index, "count": 2})
		go func() { errs <- stream(messages([]byte("ok")), discard) }()
	}
	for range 2 {
		select {
		case err := <-errs:
			check(t, err)
		case <-time.After(time.Second):
			t.Fatal("batch did not release every stream")
		}
	}
	paths := <-pasted
	if !strings.Contains(paths, "/first one' '") || !strings.HasSuffix(paths, "/last'\\''one'") {
		t.Fatalf("bad paste %q", paths)
	}
	for _, name := range []string{"first one", "last'one"} {
		found, err := filepath.Glob(filepath.Join(tmp, "*", name))
		check(t, err)
		if len(found) != 1 {
			t.Fatalf("missing %s", name)
		}
	}
	_, stream := b.call(t, "upload_begin", object{"ref": uploadRef, "size": 3, "name": "bad"})
	err := stream(func() ([]byte, error) { return nil, io.EOF }, discard)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("wanted incomplete upload, got %v", err)
	}
}

func TestUploadFinalAcknowledgementLost(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	block := create(t, "terminal", nil)
	var pasted string
	block.Paste = func(path string) error { pasted = path; return nil }
	_, upload := block.call(t, "upload_begin", object{"ref": uploadRef, "name": "data", "size": 2})
	err := upload(messages([]byte("ok")), func([]byte) error { return io.ErrClosedPipe })
	if !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal("expected failed acknowledgement")
	}
	matches, err := filepath.Glob(filepath.Join(dir, "*", "data"))
	check(t, err)
	if len(matches) != 1 || quote(matches[0]) != pasted {
		t.Fatal("acknowledgement failure invalidated pasted path")
	}
}

func TestPackDetectsConcurrentEdit(t *testing.T) {
	base := t.TempDir()
	block := create(t, "fs", object{"working_dir": base})
	file := filepath.Join(base, "data")
	check(t, os.WriteFile(file, make([]byte, 3*chunkSize), 0600))
	_, download := block.call(t, "download_begin", object{"ref": downloadRef, "paths": []string{"data"}})
	edited := false
	err := download(nil, func(frame []byte) error {
		if !edited {
			edited = true
			changed := time.Unix(1649050051, 0)
			return os.Chtimes(file, changed, changed)
		}
		return nil
	})
	if !edited || err == nil || !strings.Contains(err.Error(), "source changed") {
		t.Fatalf("undetected edit, err %v", err)
	}
}

func TestCancelTerminalBatch(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	b := create(t, "terminal", nil)
	b.Paste = func(string) error { t.Error("cancelled batch pasted"); return nil }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, stream, err := b.CallContext(ctx, "test", "upload_begin", object{"ref": uploadRef, "batch": "test", "count": 2, "index": 0, "size": 2, "name": "one"})
	check(t, err)
	result := make(chan error, 1)
	go func() { result <- stream(messages([]byte("ok")), discard) }()
	for end := time.Now().Add(time.Second); ; {
		b.mu.Lock()
		group := b.batches[batchKey{"test", "test"}]
		waiting := group != nil && group.complete == 1
		b.mu.Unlock()
		if waiting {
			break
		}
		if time.Now().After(end) {
			t.Fatal("batch did not reach wait")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled batch still waiting")
	}
	if files, err := os.ReadDir(os.TempDir()); err != nil || len(files) != 0 {
		t.Fatal("pending uploads left behind", files, err)
	}
}

func TestDropSpaceBudget(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	if _, err := NewDropBatch("too big", []any{object{"kind": "file", "size": maxDropBytes}, object{"kind": "file", "size": 1}}); err == nil {
		t.Fatal("oversized batch accepted")
	}
	b := create(t, "terminal", nil)
	b.Paste = func(string) error { t.Fatal("incomplete batch was pasted"); return nil }
	for _, folder := range []bool{false, true} {
		item := object{"kind": "file", "name": "a"}
		if folder {
			item["kind"] = "directory"
		}
		d, err := NewDropBatch("test", []any{item})
		check(t, err)
		d.remaining = 5
		check(t, d.charge(2))
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		name := "a"
		if folder {
			check(t, tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: "a/"}))
			name = "a/nested"
		}
		check(t, tw.WriteHeader(&tar.Header{Name: name, Size: 4, Mode: 0600}))
		_, err = tw.Write([]byte("test"))
		check(t, err)
		check(t, tw.Close())
		before := d.LastProgress()
		err = b.Drop(t.Context(), "client", d, 0, item)(messages(buf.Bytes()), discard)
		if err == nil || !strings.Contains(err.Error(), "batch size limit") {
			t.Fatal("did not enforce shared budget", err)
		}
		if !d.LastProgress().After(before) {
			t.Fatal("missing progress")
		}
		entries, err := os.ReadDir(os.TempDir())
		check(t, err)
		if len(entries) != 0 {
			t.Fatal("failed drop left files", entries)
		}
	}
}

func TestCancelDuringTerminalPaste(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	b := create(t, "terminal", nil)
	entered, release := make(chan struct{}), make(chan struct{})
	b.Paste = func(string) error {
		close(entered)
		<-release
		return nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	results := make(chan error, 2)
	for i, name := range []string{"first", "second"} {
		_, stream, err := b.CallContext(ctx, "test", "upload_begin", object{"ref": uploadRef, "name": name, "size": 2, "batch": "cancel", "index": i, "count": 2})
		check(t, err)
		go func() { results <- stream(messages([]byte("ok")), discard) }()
	}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("paste did not start")
	}
	cancel()
	select {
	case err := <-results:
		close(release)
		t.Fatal("stream returned before paste outcome", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	for range 2 {
		select {
		case err := <-results:
			check(t, err)
		case <-time.After(2 * time.Second):
			t.Fatal("paste did not release streams")
		}
	}
	for _, name := range []string{"first", "second"} {
		matches, err := filepath.Glob(filepath.Join(dir, "*", name))
		check(t, err)
		if len(matches) != 1 {
			t.Fatalf("lost pasted file %s", name)
		}
	}
}

func TestFailedDropRejectsLateStream(t *testing.T) {
	for _, earlyCancel := range []bool{false, true} {
		b := create(t, "terminal", nil)
		b.Paste = func(string) error { t.Error("failed drop pasted"); return nil }
		item := object{"kind": "file", "name": "item"}
		d, err := NewDropBatch("failed", []any{item, item})
		check(t, err)
		ctx, cancel := context.WithCancel(t.Context())
		first := b.Drop(ctx, "client", d, 0, item)
		second := b.Drop(t.Context(), "client", d, 1, item)
		if earlyCancel {
			cancel()
		}
		failure := first(messages([]byte("truncated")), discard)
		cancel()
		if failure == nil {
			t.Fatal("first stream succeeded")
		}
		err = second(func() ([]byte, error) { t.Fatal("late stream attempted to read"); return nil, nil }, discard)
		if !errors.Is(err, failure) {
			t.Fatalf("missing original failure: %v, got %v", failure, err)
		}
	}
}
