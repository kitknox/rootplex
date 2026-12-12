package transfer

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func receiveDownload(b *Block, paths []string, recursive bool, dest string, plan object, data []byte) error {
	stream, err := b.UnpackLocal(paths, recursive, dest, plan)
	if err != nil {
		return err
	}
	return stream(messages(data), discard)
}

func TestDownloadSelection(t *testing.T) {
	file := func(name string) tar.Header { return tar.Header{Name: name, Typeflag: tar.TypeReg, Size: 3} }
	dir := tar.Header{Name: "report/", Typeflag: tar.TypeDir}
	link := tar.Header{Name: "report", Typeflag: tar.TypeSymlink, Linkname: "other"}
	for _, tc := range []struct {
		name      string
		paths     []string
		recursive bool
		headers   []tar.Header
	}{
		{"different name", []string{"dir/report"}, false, []tar.Header{file("other")}},
		{"extra root", []string{"report"}, false, []tar.Header{file("report"), file("other")}},
		{"late mismatch", []string{"report", "notes"}, false, []tar.Header{file("report"), file("other")}},
		{"missing literal", []string{"report", "*.txt"}, false, []tar.Header{file("1.txt"), file("2.txt")}},
		{"duplicate literal", []string{"a/report", "b/report", "*"}, false, []tar.Header{file("report"), file("other"), file("extra")}},
		{"missing pattern", []string{"*.csv", "*.txt"}, false, []tar.Header{file("1.txt"), file("2.txt")}},
		{"outside glob", []string{"rep*"}, false, []tar.Header{file("report"), file("other")}},
		{"escaped glob", []string{"../re\\*"}, false, []tar.Header{file("report")}},
		{"invalid pattern", []string{"r["}, false, []tar.Header{file("report")}},
		{"unknown home name", []string{"~"}, true, []tar.Header{dir}},
		{"unknown parent name", []string{".."}, true, []tar.Header{dir}},
		{"directory", []string{"report"}, false, []tar.Header{dir}},
		{"subtree", []string{"report"}, false, []tar.Header{dir, file("report/other")}},
		{"symlink", []string{"report"}, false, []tar.Header{link}},
		{"recursive symlink", []string{"report"}, true, []tar.Header{link}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dest := t.TempDir()
			b := create(t, "fs", object{"working_dir": dest})
			check(t, os.WriteFile(filepath.Join(dest, "other"), []byte("keep"), 0600))
			var buf bytes.Buffer
			tw := tar.NewWriter(&buf)
			roots, size := 0, int64(0)
			for _, h := range tc.headers {
				h.Mode = 0700
				check(t, tw.WriteHeader(&h))
				if h.Size != 0 {
					_, err := tw.Write([]byte("new"))
					check(t, err)
				}
				size += h.Size
				if filepath.Dir(filepath.Clean(h.Name)) == "." {
					roots++
				}
			}
			check(t, tw.Close())
			plan := object{"roots": roots, "entries": len(tc.headers), "size": size,
				"paths": []string{"*"}, "recursive": true, "path": "other"}
			if err := receiveDownload(b, tc.paths, tc.recursive, ".", plan, buf.Bytes()); err == nil {
				t.Error("accepted an archive outside the local selection")
			}
			entries, err := os.ReadDir(dest)
			check(t, err)
			data, err := os.ReadFile(filepath.Join(dest, "other"))
			check(t, err)
			if len(entries) != 1 || string(data) != "keep" {
				t.Fatalf("destination changed before validation: %v, other = %q", entries, data)
			}
		})
	}
}

func TestDownloadSelectionRoundTrip(t *testing.T) {
	base := t.TempDir()
	b := create(t, "fs", object{"working_dir": base})
	check(t, os.MkdirAll(filepath.Join(base, "src/notes"), 0700))
	check(t, os.Mkdir(filepath.Join(base, "dest"), 0700))
	for _, path := range []string{"1.txt", "2.txt", "report[2]", "notes/file"} {
		check(t, os.WriteFile(filepath.Join(base, "src", path), []byte(path), 0600))
	}
	check(t, os.Symlink("file", filepath.Join(base, "src/notes/alias")))
	sender := create(t, "fs", object{"working_dir": filepath.Join(base, "src")})
	sender.home = sender.wd
	copyFrom := func(paths []string, recursive bool, dest string) {
		t.Helper()
		plan, send := sender.call(t, "download_begin", object{"ref": downloadRef, "paths": paths, "recursive": recursive})
		plan["path"] = "unrequested"
		check(t, receiveDownload(b, paths, recursive, dest, plan, receive(t, send)))
	}
	copyFrom([]string{"~/[12].txt", "../src/notes/"}, true, "dest")
	copyFrom([]string{"report\\[2\\]"}, false, "renamed")
	copyFrom([]string{"."}, true, "directory-copy")
	for path, want := range map[string]string{
		"dest/1.txt": "1.txt", "dest/2.txt": "2.txt", "dest/notes/alias": "notes/file", "renamed": "report[2]",
		"directory-copy/notes/file": "notes/file",
	} {
		got, err := os.ReadFile(filepath.Join(base, path))
		check(t, err)
		if string(got) != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
}
