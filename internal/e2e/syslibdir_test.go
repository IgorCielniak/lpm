package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSysLibdir: a system package's libraries go to /usr/lib. Steps that
// leave the directory to meson or CMake are refused before the build; a
// build that installs into /usr/lib64 anyway is refused after it; an
// install that an older copy in /usr/lib64 (searched first) would hide is
// refused before anything changes, and goes ahead once it is gone.
func TestSysLibdir(t *testing.T) {
	s := newSysEnv(t)
	s.release("tool", "1.0")
	s.recipe("tool", "1.0")
	bt := filepath.Join(s.rdirs, "tool", "build.toml")
	good, _ := os.ReadFile(bt)

	os.WriteFile(bt, []byte("steps = \"\"\"\nmeson setup build \\\\\n  --prefix=/usr\nninja -C build install\n\"\"\"\n"), 0o644)
	out, err := s.try("sys", "install", "tool", "-y")
	if err == nil {
		t.Fatalf("meson without --libdir was built:\n%s", out)
	}
	mustContain(t, out, "leave the library directory to the build tool")
	mustContain(t, out, "meson setup build --prefix=/usr")
	mustLack(t, out, "Build tool")

	os.WriteFile(bt, []byte("steps = \"\"\"\nmkdir -p $DESTDIR/usr/lib64 $DESTDIR/usr/bin\necho x > $DESTDIR/usr/lib64/libtool.so.1\necho x > $DESTDIR/usr/bin/tool\n\"\"\"\n"), 0o644)
	out, err = s.try("sys", "install", "tool", "-y")
	if err == nil {
		t.Fatalf("a build into /usr/lib64 was installed:\n%s", out)
	}
	mustContain(t, out, "the build installed into /usr/lib64")
	if s.file("usr/bin/tool") != "<missing>" {
		t.Fatal("installed anyway")
	}

	os.WriteFile(bt, good, 0o644)
	old := filepath.Join(s.root, "usr/lib64/libtool.so.1")
	os.MkdirAll(filepath.Dir(old), 0o755)
	os.WriteFile(old, []byte("old\n"), 0o755)
	before := sysTree(t, s.root)
	out, err = s.try("sys", "install", "tool", "-y")
	if err == nil {
		t.Fatalf("installed under an older copy in /usr/lib64:\n%s", out)
	}
	mustContain(t, out, "/usr/lib/libtool.so.1 (hidden by /usr/lib64/libtool.so.1, owned by no package)")
	if d := treeDiff(before, sysTree(t, s.root)); len(d) > 0 {
		t.Fatalf("the refused install changed the system: %v", d)
	}
	os.Remove(old)
	mustContain(t, s.run("sys", "install", "tool", "-y"), "tool 1.0: 3 added")

	// a runtime directory the install makes (sudo's /run/sudo) is left out
	os.WriteFile(bt, []byte(strings.Replace(string(good), "\"\"\"\n", "\"\"\"\nmkdir -p $DESTDIR/run/tool\n", 1)), 0o644)
	out = s.run("sys", "install", "tool", "--rebuild", "-y")
	mustContain(t, out, "left out /run (made at run time)")
	mustLack(t, s.run("sys", "files", "tool"), "/run")
}
