package hostcmd

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// TestUniqueDirsMerged: with /usr/lib64 a symlink to lib (lpm sys
// merge-lib64), the book index lists each .pc file once, under /usr/lib.
func TestUniqueDirsMerged(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "usr/lib/pkgconfig"), 0o755)
	os.MkdirAll(filepath.Join(root, "usr/share/pkgconfig"), 0o755)
	os.Symlink("lib", filepath.Join(root, "usr/lib64"))
	os.WriteFile(filepath.Join(root, "usr/lib/pkgconfig/foo.pc"), []byte("Name: foo\nLibs: -L/usr/lib -lfoo\n"), 0o644)
	if got := uniqueDirs(root, []string{"/usr/lib", "/usr/lib64", "/usr/share/pkgconfig"}); !slices.Equal(got, []string{"/usr/lib", "/usr/share/pkgconfig"}) {
		t.Errorf("uniqueDirs = %q", got)
	}
	x := newSysIndex(root)
	if got := x.pc["libfoo"]; !slices.Equal(got, []string{"/usr/lib/pkgconfig/foo.pc"}) {
		t.Errorf("the index lists foo.pc as %q", got)
	}
}
