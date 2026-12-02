package archive

import (
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, p, data string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Placing into a merged-/usr root: lib is a symlink to usr/lib, so lib/x
// must land in usr/lib/x, also for later entries served from the cache.
func TestPlaceMergedUsr(t *testing.T) {
	root, stage := t.TempDir(), t.TempDir()
	os.MkdirAll(filepath.Join(root, "usr/lib"), 0o755)
	os.Symlink("usr/lib", filepath.Join(root, "lib"))
	write(t, filepath.Join(stage, "lib/a.so"), "a")
	write(t, filepath.Join(stage, "lib/b.so"), "b")
	write(t, filepath.Join(stage, "lib/sub/c.so"), "c")
	x := &Extractor{Root: root}
	for _, e := range []Entry{{"lib", KDir}, {"lib/a.so", KFile}, {"lib/b.so", KFile}, {"lib/sub", KDir}, {"lib/sub/c.so", KFile}} {
		if err := x.Place(stage, e); err != nil {
			t.Fatalf("%s: %v", e.Path, err)
		}
	}
	for f, want := range map[string]string{"usr/lib/a.so": "a", "usr/lib/b.so": "b", "usr/lib/sub/c.so": "c"} {
		if got := readFile(t, filepath.Join(root, f)); got != want {
			t.Fatalf("%s = %q", f, got)
		}
	}
	if fi, err := os.Lstat(filepath.Join(root, "lib")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("lib symlink must survive")
	}
}

// A package replacing a directory symlink: entries after the replacement
// must follow the new target, not a cached resolution of the old one.
func TestPlaceSymlinkReplacementInvalidatesCache(t *testing.T) {
	root, stage := t.TempDir(), t.TempDir()
	os.MkdirAll(filepath.Join(root, "old"), 0o755)
	os.MkdirAll(filepath.Join(root, "new"), 0o755)
	os.Symlink("old", filepath.Join(root, "d"))
	write(t, filepath.Join(stage, "d/one"), "1")
	write(t, filepath.Join(stage, "e/two"), "2")
	x := &Extractor{Root: root}
	if err := x.Place(stage, Entry{"d/one", KFile}); err != nil { // cached: d -> old
		t.Fatal(err)
	}
	// a second package replaces "d" with a symlink to "new"
	stage2 := t.TempDir()
	os.MkdirAll(filepath.Join(stage2, "new"), 0o755)
	os.Symlink("new", filepath.Join(stage2, "d"))
	write(t, filepath.Join(stage2, "d/three"), "3")
	if err := x.Place(stage2, Entry{"d", KLink}); err != nil {
		t.Fatal(err)
	}
	if err := x.Place(stage2, Entry{"d/three", KFile}); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(root, "old/one")); got != "1" {
		t.Fatalf("old/one = %q", got)
	}
	if got := readFile(t, filepath.Join(root, "new/three")); got != "3" {
		t.Fatalf("new/three = %q (cache not invalidated)", got)
	}
}

// Symlinked directories inside the staging tree resolve like before.
func TestPlaceStagingSymlinkDir(t *testing.T) {
	root, stage := t.TempDir(), t.TempDir()
	write(t, filepath.Join(stage, "usr/share/doc/p/README"), "r")
	os.Symlink("usr/share", filepath.Join(stage, "share"))
	x := &Extractor{Root: root}
	for _, e := range []Entry{{"usr/share/doc/p/README", KFile}, {"share", KLink}} {
		if err := x.Place(stage, e); err != nil {
			t.Fatalf("%s: %v", e.Path, err)
		}
	}
	if got := readFile(t, filepath.Join(root, "usr/share/doc/p/README")); got != "r" {
		t.Fatal(got)
	}
	if tgt, _ := os.Readlink(filepath.Join(root, "share")); tgt != "usr/share" {
		t.Fatalf("share -> %q", tgt)
	}
}
