package e2e

import (
	"os"
	"path/filepath"
	"testing"
)

// TestSysMergeLib64: lpm sys merge-lib64 shows the plan, stops on a file
// both directories have differently, merges with --keep-usr-lib (lib64 a
// symlink, the manifests follow) and lpm sys undo goes back.
func TestSysMergeLib64(t *testing.T) {
	e := newEnv(t)
	root := t.TempDir()
	e.vars = append(e.vars, "LPM_SYS_ROOT="+root)
	w := func(p, c string) {
		os.MkdirAll(filepath.Join(root, filepath.Dir(p)), 0o755)
		os.WriteFile(filepath.Join(root, p), []byte(c), 0o755)
	}
	w("/usr/lib/libz.so.1", "z")
	w("/usr/lib/pkgconfig/k.pc", "libdir=/usr/lib")
	w("/usr/lib64/libglib-2.0.so.0", "glib")
	w("/usr/lib64/libz.so.1", "z")
	w("/usr/lib64/pkgconfig/k.pc", "libdir=/usr/lib64")
	w("/usr/lib64/pkgconfig/glib-2.0.pc", "g")
	os.MkdirAll(filepath.Join(root, "var/lib"), 0o755)
	out, err := e.try("sys", "merge-lib64", "-n")
	if err == nil {
		t.Fatalf("a merge with a differing file went ahead:\n%s", out)
	}
	mustContain(t, out, "2 paths move, 1 path both have alike")
	mustContain(t, out, "pkgconfig/k.pc")
	mustContain(t, out, "--keep-usr-lib")
	out = e.run("sys", "merge-lib64", "--keep-usr-lib", "-y")
	mustContain(t, out, "merged: /usr/lib64 is a symlink to lib")
	if l, err := os.Readlink(filepath.Join(root, "usr/lib64")); err != nil || l != "lib" {
		t.Fatalf("/usr/lib64: %q %v", l, err)
	}
	if b, err := os.ReadFile(filepath.Join(root, "usr/lib/pkgconfig/k.pc")); err != nil || string(b) != "libdir=/usr/lib" {
		t.Errorf("k.pc: %q %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(root, "usr/lib/libglib-2.0.so.0")); err != nil || string(b) != "glib" {
		t.Errorf("moved library: %q %v", b, err)
	}
	mustContain(t, e.run("sys", "history"), "merge")
	e.run("sys", "undo", "-y")
	if fi, err := os.Lstat(filepath.Join(root, "usr/lib64")); err != nil || !fi.IsDir() {
		t.Fatal("/usr/lib64 is not a directory again")
	}
	for p, want := range map[string]string{"usr/lib64/libglib-2.0.so.0": "glib", "usr/lib64/libz.so.1": "z", "usr/lib64/pkgconfig/k.pc": "libdir=/usr/lib64"} {
		if b, err := os.ReadFile(filepath.Join(root, p)); err != nil || string(b) != want {
			t.Errorf("%s after undo: %q %v", p, b, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "usr/lib/libglib-2.0.so.0")); err == nil {
		t.Error("the moved library is still in /usr/lib after undo")
	}
}
