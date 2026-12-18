package transfer

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPreviewAsset(t *testing.T) {
	d := t.TempDir()
	sub := filepath.Join(d, "doc")
	if err := os.Mkdir(sub, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "ok.png"), []byte("sample"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "outside"), []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../outside", filepath.Join(sub, "link.png")); err != nil {
		t.Fatal(err)
	}
	f, _, err := openAsset(sub, "ok.png")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	for _, name := range []string{"../outside", "link.png", filepath.Join(d, "outside"), "."} {
		if f, _, err := openAsset(sub, name); err == nil {
			f.Close()
			t.Fatal(name)
		}
	}
}
