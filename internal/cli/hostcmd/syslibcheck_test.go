package hostcmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/IgorCielniak/lpm/internal/optstore"
)

func TestAffectedLibs(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "usr/lib"), 0o755)
	os.Symlink("usr/lib", filepath.Join(root, "lib"))
	for _, f := range []string{"libz.so.1.3.1", "libq.so.2.0"} {
		os.WriteFile(filepath.Join(root, "usr/lib", f), nil, 0o755)
	}
	os.Symlink("libz.so.1.3.1", filepath.Join(root, "usr/lib/libz.so.1"))
	os.Symlink("libz.so.1", filepath.Join(root, "usr/lib/libz.so"))     // a chain
	os.Symlink("libq.so.2.0", filepath.Join(root, "usr/lib/libq.so.2")) // not touched
	got := affectedLibs(root, map[string]bool{
		"/usr/lib/libz.so.1.3.1":     true, // replaced: the soname link and the dev link lead to it
		"/usr/bin/gzip":              true, // a program: nothing needs it by name
		"/usr/lib/python3/x/_m.so":   true, // not a loader directory
		"/usr/lib/pkgconfig/zlib.pc": true,
	}, []string{"/usr/lib", "/lib"})
	if len(got) != 3 || !got["libz.so.1.3.1"] || !got["libz.so.1"] || !got["libz.so"] {
		t.Errorf("affectedLibs = %v", got)
	}
}

func TestNewProblems(t *testing.T) {
	before := map[string][]string{"/usr/bin/a": nil, "/usr/lib/p.so": {"undefined symbol: PyFoo (/usr/lib/p.so)"}}
	after := map[string][]string{"/usr/bin/a": {"libz.so.1 => not found"}, "/usr/lib/p.so": {"undefined symbol: PyFoo (/usr/lib/p.so)"},
		"/usr/bin/new": {"symbol inflate version ZLIB_1.2 not defined in file libz.so.1 with link time reference (/usr/bin/new)"}}
	got := newProblems(before, after)
	if len(got) != 2 || len(got["/usr/bin/a"]) != 1 || len(got["/usr/bin/new"]) != 1 {
		t.Errorf("newProblems = %q", got)
	}
	if _, ok := got["/usr/lib/p.so"]; ok {
		t.Error("a problem that was there before counted (a plugin's symbols the program provides)")
	}
}

func TestPCProblems(t *testing.T) {
	root, stage := t.TempDir(), t.TempDir()
	for _, d := range []string{"usr/lib", "usr/include"} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	os.MkdirAll(filepath.Join(stage, "usr/include/foo"), 0o755)
	os.MkdirAll(filepath.Join(stage, "usr/lib/pkgconfig"), 0o755)
	os.WriteFile(filepath.Join(stage, "usr/lib/pkgconfig/good.pc"), []byte("prefix=/usr\nexec_prefix=${prefix}\nlibdir=${exec_prefix}/lib\nincludedir=${prefix}/include/foo\nName: good\n"), 0o644)
	os.MkdirAll(filepath.Join(root, "usr/share/x"), 0o755)
	os.WriteFile(filepath.Join(stage, "usr/lib/pkgconfig/bad.pc"), []byte("prefix=/usr\nlibdir=${prefix}/lib64\nincludedir=${prefix}/share/x\nName: bad\nDescription: x=y\n"), 0o644)
	c := libChange{stage: stage, newPC: []string{"/usr/lib/pkgconfig/good.pc", "/usr/lib/pkgconfig/bad.pc"}}
	got := pcProblems(root, c)
	if len(got) != 1 || !strings.Contains(got[0], "bad.pc: libdir=/usr/lib64 is not a directory") {
		t.Errorf("pcProblems = %q", got)
	}
	c.removed = []string{"/usr/share/x"}
	if got := pcProblems(root, c); len(got) != 2 {
		t.Errorf("a removed include directory still counts: %q", got)
	}
}

func TestLibConsumers(t *testing.T) {
	needs := func(f, lib string) bool {
		out, _ := exec.Command("readelf", "-d", f).Output()
		return strings.Contains(string(out), "["+lib+"]")
	}
	if !needs("/usr/bin/grep", "libc.so.6") {
		t.Skip("no readelf or no dynamically linked grep")
	}
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "usr/bin"), 0o755)
	os.MkdirAll(filepath.Join(root, "opt/x/1/bin"), 0o755)
	cp := func(from, to string) {
		b, err := os.ReadFile(from)
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(root, to), b, 0o755)
	}
	cp("/usr/bin/grep", "usr/bin/grep")
	cp("/usr/bin/grep", "opt/x/1/bin/grep2")
	cp("/usr/bin/grep", "usr/bin/skipped")
	os.WriteFile(filepath.Join(root, "usr/bin/script"), []byte("#!/bin/sh\n"), 0o755)
	got := libConsumers(root, map[string]bool{"libc.so.6": true}, map[string]bool{"/usr/bin/skipped": true})
	if !slices.Equal(got, []string{"/opt/x/1/bin/grep2", "/usr/bin/grep"}) {
		t.Errorf("libConsumers = %q", got)
	}
	if got := libConsumers(root, map[string]bool{"libnothing.so.9": true}, nil); len(got) != 0 {
		t.Errorf("consumers of a library nothing needs: %q", got)
	}
}

// TestLibCheckOverlay runs the loader over this system as a change would
// leave it, in a private mount namespace (root only: sudo go test -c, run
// the binary with -test.run TestLibCheckOverlay). Nothing on the system
// changes: removing the library grep needs, or replacing it with one
// without its symbols, must be reported for grep; the same files again
// must not.
func TestLibCheckOverlay(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root (mount namespace, overlay)")
	}
	lib, err := filepath.EvalSymlinks("/usr/lib/libpcre2-8.so.0")
	if err != nil {
		t.Skip("no libpcre2-8 in /usr/lib")
	}
	names := affectedLibs("/", map[string]bool{lib: true}, optstore.LoaderDirs(""))
	users := libConsumers("/", names, nil)
	if !slices.Contains(users, "/usr/bin/grep") {
		t.Skip("grep does not use libpcre2-8 here")
	}
	before, err := runLdd(users, nil)
	if err != nil {
		t.Fatal(err)
	}
	// removed
	gone := libChange{removed: []string{lib, "/usr/lib/libpcre2-8.so.0"}}
	after, err := runLdd(users, &gone)
	if err != nil {
		t.Fatal(err)
	}
	if p := newProblems(before, after)["/usr/bin/grep"]; len(p) == 0 || !strings.Contains(p[0], "libpcre2-8.so.0 => not found") {
		t.Errorf("removing %s: grep's problems %q", lib, p)
	}
	// replaced by a library of the same soname without the symbols; the stage
	// on the file system of / (as lpm's builds in /var/tmp): not a layer itself
	stage, err := os.MkdirTemp("/var/tmp", "lpm-libcheck-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(stage)
	os.MkdirAll(filepath.Join(stage, filepath.Dir(lib)), 0o755)
	src := filepath.Join(t.TempDir(), "e.c")
	os.WriteFile(src, []byte("int lpm_check_nothing(void) { return 0; }\n"), 0o644)
	if out, err := exec.Command("cc", "-shared", "-fPIC", "-Wl,-soname,libpcre2-8.so.0", "-o", filepath.Join(stage, lib), src).CombinedOutput(); err != nil {
		t.Skipf("cc: %v %s", err, out)
	}
	empty := libChange{stage: stage}
	after, err = runLdd(users, &empty)
	if err != nil {
		t.Fatal(err)
	}
	if p := newProblems(before, after)["/usr/bin/grep"]; len(p) == 0 || !strings.Contains(strings.Join(p, "\n"), "undefined symbol: pcre2_") {
		t.Errorf("an empty %s: grep's problems %q", lib, p)
	}
	// the same library again: nothing new
	b, _ := os.ReadFile(lib)
	os.WriteFile(filepath.Join(stage, lib), b, 0o755)
	after, err = runLdd(users, &empty)
	if err != nil {
		t.Fatal(err)
	}
	if p := newProblems(before, after); len(p) != 0 {
		t.Errorf("the same library: %q", p)
	}
	if _, err := os.Stat(lib); err != nil {
		t.Fatal("the system's library is gone")
	}
}
