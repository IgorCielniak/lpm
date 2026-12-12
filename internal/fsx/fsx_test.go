package fsx

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHelpers(t *testing.T) {
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "a"), []byte("12345"), 0o644)
	os.MkdirAll(filepath.Join(d, "sub"), 0o755)
	os.WriteFile(filepath.Join(d, "sub", "b"), []byte("123"), 0o644)
	os.Symlink("a", filepath.Join(d, "l"))
	if !IsDir(d) || IsDir(filepath.Join(d, "a")) || IsDir(filepath.Join(d, "nothing")) {
		t.Error("IsDir")
	}
	if n := TreeSize(d); n != 8 {
		t.Errorf("TreeSize %d, want 8 (regular files only)", n)
	}
	if err := CopyFile(filepath.Join(d, "a"), filepath.Join(d, "c")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(d, "c")); string(b) != "12345" {
		t.Errorf("copy %q", b)
	}
	if err := CopyFile(filepath.Join(d, "a"), filepath.Join(d, "l")); err != nil { // the same file
		t.Fatal(err)
	}
	if err := CopyFile(filepath.Join(d, "none"), filepath.Join(d, "x")); err == nil {
		t.Error("copied a missing file")
	}
	e := filepath.Join(d, "empty", "deeper")
	os.MkdirAll(e, 0o755)
	if !NoFiles(filepath.Join(d, "empty")) || NoFiles(d) {
		t.Error("NoFiles")
	}
	if _, err := os.Stat(filepath.Join(d, "x.tmp")); err == nil {
		t.Error("left a temporary file")
	}
}
