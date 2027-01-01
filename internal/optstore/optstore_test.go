package optstore

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

type calls struct{ ldconfig, caches, snaps int }

func newLayout(t *testing.T) (*Layout, *calls) {
	t.Helper()
	root := t.TempDir()
	c := &calls{}
	l := &Layout{
		Opt:       root + "/opt",
		Local:     root + "/usr/local",
		DB:        root + "/var/lib/optlink",
		CheckDirs: []string{root + "/etc"},
		System:    root, // never the real /usr/share/dbus-1 or /usr/lib/udev
		Hooks: Hooks{
			Ldconfig:      func() error { c.ldconfig++; return nil },
			RefreshCaches: func(string) { c.caches++ },
			Snapshot:      func(string) string { c.snaps++; return "" },
		},
	}
	return l, c
}

func write(t *testing.T, p, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o755); err != nil {
		t.Fatal(err)
	}
}

// version creates /opt/NAME/VER with the given files and makes it current.
func version(t *testing.T, l *Layout, name, ver string, files ...string) string {
	t.Helper()
	dir := filepath.Join(l.Opt, name, ver)
	for _, f := range files {
		write(t, filepath.Join(dir, f), f)
	}
	os.MkdirAll(dir, 0o755)
	if err := l.setCurrent(name, ver); err != nil {
		t.Fatal(err)
	}
	return dir
}

func targets(links []Link) []string {
	var out []string
	for _, k := range links {
		out = append(out, k.Target)
	}
	sort.Strings(out)
	return out
}

func TestPlanCoversTheLayout(t *testing.T) {
	l, _ := newLayout(t)
	dir := version(t, l, "foo", "1.0",
		"bin/foo", "bin/.hidden", "sbin/food",
		"lib/libfoo.so", "lib/libfoo.so.1", "lib/libfoo.so.1.2", "lib/libfoo.a",
		"lib/pkgconfig/foo.pc", "share/pkgconfig/foo-data.pc",
		"include/foo.h", "include/foo/bar.h",
		"share/man/man1/foo.1", "share/man/man8/food.8",
		"share/applications/foo.desktop", "share/bash-completion/completions/foo",
		"share/glib-2.0/schemas/org.foo.gschema.xml", "share/glib-2.0/schemas/gschemas.compiled",
		"share/icons/hicolor/48x48/apps/foo.png", "share/icons/hicolor/icon-theme.cache",
		"share/doc/foo/README", "lib/udev/rules.d/90-foo.rules",
		"share/polkit-1/actions/org.foo.policy", "share/polkit-1/rules.d/50-foo.rules",
		"share/gettext/its/foo.its", "share/gettext/its/foo.loc", "share/thumbnailers/foo.thumbnailer")
	write(t, filepath.Join(dir, "optlink.extra"), "# fixed paths\nlib/udev/rules.d/90-foo.rules /usr/lib/udev/rules.d/90-foo.rules\n")
	write(t, filepath.Join(dir, "optlink.skip"), "# taken\nsbin/food\n")

	root, links, skipped, err := l.Plan("foo")
	if err != nil {
		t.Fatal(err)
	}
	if root != filepath.Join(l.Opt, "foo/current") {
		t.Errorf("root = %s", root)
	}
	L := l.Local
	want := []string{
		L + "/bin/foo",
		L + "/include/foo.h", L + "/include/foo/bar.h",
		L + "/lib/libfoo.so", L + "/lib/libfoo.so.1", L + "/lib/libfoo.so.1.2",
		L + "/lib/pkgconfig/foo-data.pc", L + "/lib/pkgconfig/foo.pc",
		L + "/share/applications/foo.desktop",
		L + "/share/bash-completion/completions/foo",
		L + "/share/glib-2.0/schemas/org.foo.gschema.xml",
		L + "/share/icons/hicolor/48x48/apps/foo.png",
		L + "/share/man/man1/foo.1", L + "/share/man/man8/food.8",
		L + "/share/polkit-1/actions/org.foo.policy", L + "/share/polkit-1/rules.d/50-foo.rules",
		L + "/share/gettext/its/foo.its", L + "/share/gettext/its/foo.loc",
		L + "/share/thumbnailers/foo.thumbnailer",
		"/usr/lib/udev/rules.d/90-foo.rules",
	}
	sort.Strings(want)
	if got := targets(links); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("plan:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if len(skipped) != 1 || skipped[0] != "sbin/food" {
		t.Errorf("skipped = %v", skipped)
	}
}

// TestPlanLib64: a build that installs into lib64 (meson's default libdir on
// this LFS) gets its libraries and pkg-config files linked like lib's;
// static archives and other lib64 files stay unlinked.
func TestPlanLib64(t *testing.T) {
	l, _ := newLayout(t)
	version(t, l, "glu", "9.0.3", "lib64/libGLU.so", "lib64/libGLU.so.1", "lib64/libGLU.so.1.3.1",
		"lib64/libGLU.a", "lib64/pkgconfig/glu.pc", "lib64/cmake/glu.cmake", "include/GL/glu.h")
	_, links, _, err := l.Plan("glu")
	if err != nil {
		t.Fatal(err)
	}
	L := l.Local
	want := []string{L + "/include/GL/glu.h", L + "/lib/libGLU.so", L + "/lib/libGLU.so.1", L + "/lib/libGLU.so.1.3.1",
		L + "/lib/pkgconfig/glu.pc"}
	if got := targets(links); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("plan:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestExtraIsValidated(t *testing.T) {
	for _, line := range []string{
		"lib/x /relative/ok/but/missing-source",
		"/abs/rel /usr/x",
		"lib/../x /usr/x",
		"lib/x relative/target",
	} {
		l, _ := newLayout(t)
		dir := version(t, l, "foo", "1.0", "bin/foo")
		write(t, filepath.Join(dir, "optlink.extra"), line+"\n")
		if _, _, _, err := l.Plan("foo"); err == nil {
			t.Errorf("%q: no error", line)
		}
	}
}

func TestLinkRecordsAndIsIdempotent(t *testing.T) {
	l, c := newLayout(t)
	version(t, l, "foo", "1.0", "bin/foo", "lib/libfoo.so.1")
	res, err := l.Link("foo")
	if err != nil {
		t.Fatal(err)
	}
	if res.Made != 2 || res.Total != 2 {
		t.Errorf("made %d total %d", res.Made, res.Total)
	}
	dest, err := os.Readlink(filepath.Join(l.Local, "bin/foo"))
	if err != nil || dest != filepath.Join(l.Opt, "foo/current/bin/foo") {
		t.Errorf("link -> %q, %v", dest, err)
	}
	rec, _ := l.Recorded("foo")
	if len(rec) != 2 {
		t.Errorf("recorded %v", rec)
	}
	if c.ldconfig != 1 || c.snaps != 1 {
		t.Errorf("hooks: %+v", c)
	}
	res, err = l.Link("foo")
	if err != nil || res.Made != 0 || res.Total != 2 {
		t.Errorf("second link: %+v %v", res, err)
	}
}

func TestLinkConflictChangesNothing(t *testing.T) {
	l, c := newLayout(t)
	version(t, l, "foo", "1.0", "bin/foo", "bin/bar")
	write(t, filepath.Join(l.Local, "bin/bar"), "someone else's")
	_, err := l.Link("foo")
	var ce *ConflictError
	if !errors.As(err, &ce) || len(ce.Conflicts) != 1 || ce.Conflicts[0].Is != "regular file" {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(l.Local, "bin/foo")); err == nil {
		t.Error("bin/foo was linked despite the conflict")
	}
	if _, err := l.Recorded("foo"); err == nil {
		t.Error("a record was written")
	}
	if c.snaps != 0 {
		t.Error("snapshot taken for a refused change")
	}
	// another package's link is a conflict too
	os.Remove(filepath.Join(l.Local, "bin/bar"))
	os.Symlink("/opt/other/current/bin/bar", filepath.Join(l.Local, "bin/bar"))
	if _, err := l.Link("foo"); !errors.As(err, &ce) {
		t.Errorf("foreign link: %v", err)
	}
}

func TestUnlinkRemovesOnlyOwnLinks(t *testing.T) {
	l, _ := newLayout(t)
	version(t, l, "foo", "1.0", "bin/foo", "bin/bar")
	if _, err := l.Link("foo"); err != nil {
		t.Fatal(err)
	}
	// bin/bar was replaced by something else since
	bar := filepath.Join(l.Local, "bin/bar")
	os.Remove(bar)
	write(t, bar, "replaced")
	res, err := l.Unlink("foo")
	if err != nil || res.Removed != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := os.Stat(bar); err != nil {
		t.Error("unlink removed a file that is not ours")
	}
	if _, err := l.Recorded("foo"); err == nil {
		t.Error("record kept")
	}
	if _, err := l.Unlink("foo"); err == nil {
		t.Error("second unlink: no error")
	}
}

func TestSwitchLinksNewFiles(t *testing.T) {
	l, _ := newLayout(t)
	version(t, l, "foo", "1.0", "bin/foo")
	if _, err := l.Link("foo"); err != nil {
		t.Fatal(err)
	}
	version(t, l, "foo", "2.0", "bin/foo", "bin/foo-new")
	l.setCurrent("foo", "1.0")
	res, err := l.Switch("foo", "2.0")
	if err != nil || res.Made != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if cur, _ := os.Readlink(filepath.Join(l.Opt, "foo/current")); cur != "2.0" {
		t.Errorf("current -> %s", cur)
	}
	if _, err := os.Stat(filepath.Join(l.Local, "bin/foo-new")); err != nil {
		t.Error(err)
	}
	for _, v := range []string{"3.0", "current", "../x", ""} {
		if _, err := l.Switch("foo", v); err == nil {
			t.Errorf("switch to %q: no error", v)
		}
	}
	// back to 1.0: its link to bin/foo-new (only 2.0 has it) is removed, nothing dangles
	res, err = l.Switch("foo", "1.0")
	if err != nil || res.Removed != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := os.Lstat(filepath.Join(l.Local, "bin/foo-new")); err == nil {
		t.Error("bin/foo-new still linked after switching to 1.0")
	}
	if probs, _ := l.Check(); len(probs) != 0 {
		t.Errorf("problems: %v", probs)
	}
	// and forward again: linked again
	if _, err := l.Switch("foo", "2.0"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(l.Local, "bin/foo-new")); err != nil {
		t.Error(err)
	}
}

func TestScriptsListOwnerCheck(t *testing.T) {
	l, _ := newLayout(t)
	write(t, filepath.Join(l.Opt, "scripts/snap/bin/snap"), "#!/bin/sh")
	version(t, l, "foo", "1.0", "bin/foo")
	version(t, l, "foo", "0.9", "bin/foo")
	l.setCurrent("foo", "1.0")
	os.MkdirAll(filepath.Join(l.Opt, "firefox"), 0o755) // not a layout package

	if _, err := l.Link("snap"); err != nil {
		t.Fatal(err)
	}
	dest, _ := os.Readlink(filepath.Join(l.Local, "bin/snap"))
	if dest != filepath.Join(l.Opt, "scripts/snap/bin/snap") {
		t.Errorf("script link -> %s", dest)
	}
	probs, _ := l.Check()
	if len(probs) != 1 || probs[0].Kind != "not-linked" || probs[0].Path != "foo" {
		t.Errorf("problems: %v", probs)
	}

	pkgs, err := l.List()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range pkgs {
		got = append(got, p.Name+":"+p.Current+":"+strings.Join(p.Versions, ","))
	}
	if strings.Join(got, " ") != "firefox:: foo:1.0:0.9,1.0 snap::" {
		t.Errorf("list: %v", got)
	}

	name, script, err := l.Owner(filepath.Join(l.Local, "bin/snap"))
	if err != nil || name != "snap" || !script {
		t.Errorf("owner: %s %v %v", name, script, err)
	}
	if _, err := l.Link("foo"); err != nil {
		t.Fatal(err)
	}
	name, script, err = l.Owner(filepath.Join(l.Local, "bin/foo"))
	if err != nil || name != "foo" || script {
		t.Errorf("owner: %s %v %v", name, script, err)
	}
	if probs, _ := l.Check(); len(probs) != 0 {
		t.Errorf("problems after linking: %v", probs)
	}
	os.Remove(filepath.Join(l.Local, "bin/foo"))
	if probs, _ := l.Check(); len(probs) != 1 || probs[0].Kind != "missing-link" {
		t.Errorf("problems: %v", probs)
	}
}

func TestValidName(t *testing.T) {
	for n, ok := range map[string]bool{"gtk4": true, "libsigc++3": true, "json-glib": true,
		"scripts": false, "": false, "../x": false, ".hidden": false, "a b": false} {
		if ValidName(n) != ok {
			t.Errorf("ValidName(%q) != %v", n, ok)
		}
	}
}

func TestInstallAndRollbackOnConflict(t *testing.T) {
	l, c := newLayout(t)
	stage := t.TempDir()
	write(t, filepath.Join(stage, "bin/foo"), "v1")
	res, err := l.Install("foo", "1.0", stage, false)
	if err != nil || res.Made != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if b, _ := os.ReadFile(filepath.Join(l.Local, "bin/foo")); string(b) != "v1" {
		t.Errorf("bin/foo = %q", b)
	}
	if _, err := l.Install("foo", "1.0", stage, false); err == nil {
		t.Error("installing an existing version: no error")
	}
	for _, v := range []string{"", "current", "a/b", "-x"} {
		if _, err := l.Install("foo", v, stage, false); err == nil {
			t.Errorf("version %q accepted", v)
		}
	}
	// 2.0 adds bin/bar, which someone else owns: nothing changes
	write(t, filepath.Join(stage, "bin/bar"), "v2")
	write(t, filepath.Join(l.Local, "bin/bar"), "not ours")
	if _, err := l.Install("foo", "2.0", stage, false); err == nil {
		t.Fatal("conflict not reported")
	}
	if cur, _ := os.Readlink(filepath.Join(l.Opt, "foo/current")); cur != "1.0" {
		t.Errorf("current -> %s after a failed install", cur)
	}
	if _, err := os.Stat(filepath.Join(l.Opt, "foo/2.0")); err == nil {
		t.Error("2.0 left behind")
	}
	// a first install that fails leaves no trace
	write(t, filepath.Join(l.Local, "bin/baz"), "not ours")
	st2 := t.TempDir()
	write(t, filepath.Join(st2, "bin/baz"), "x")
	if _, err := l.Install("baz", "1", st2, false); err == nil {
		t.Fatal("conflict not reported")
	}
	if _, err := os.Lstat(filepath.Join(l.Opt, "baz")); err == nil {
		t.Error("/opt/baz left behind")
	}
	if c.snaps == 0 {
		t.Error("no snapshot taken")
	}
}

func TestRemove(t *testing.T) {
	l, c := newLayout(t)
	version(t, l, "foo", "1.0", "bin/foo")
	version(t, l, "foo", "2.0", "bin/foo")
	if _, err := l.Link("foo"); err != nil { // current is 2.0 (the last one made)
		t.Fatal(err)
	}
	cur, _ := os.Readlink(filepath.Join(l.Opt, "foo/current"))
	old := map[string]string{"1.0": "2.0", "2.0": "1.0"}[cur]
	if _, err := l.Remove("foo", cur); err == nil {
		t.Error("removed the current version")
	}
	for _, v := range []string{"3.0", "current", "../x"} {
		if _, err := l.Remove("foo", v); err == nil {
			t.Errorf("remove version %q: no error", v)
		}
	}
	if _, err := l.Remove("foo", old); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(l.Opt, "foo", old)); !os.IsNotExist(err) {
		t.Errorf("old version still there: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(l.Local, "bin/foo")); err != nil {
		t.Errorf("removing an old version touched the links: %v", err)
	}
	before := c.snaps
	res, err := l.Remove("foo", "")
	if err != nil || res.Removed != 1 || c.snaps != before+1 {
		t.Fatalf("%+v %v snapshots %d", res, err, c.snaps)
	}
	for _, p := range []string{filepath.Join(l.Opt, "foo"), filepath.Join(l.Local, "bin/foo"), l.recordPath("foo")} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("%s still there", p)
		}
	}
	if _, err := l.Remove("foo", ""); err == nil {
		t.Error("removing a missing package: no error")
	}
}

// TestSharedHeaderDirs: two packages put headers into include/X11; an old
// whole-directory link is split into per-file links (owner's record updated);
// optlink.skip can name a directory; unlinking prunes emptied header dirs.
func TestSharedHeaderDirs(t *testing.T) {
	l, _ := newLayout(t)
	inc := l.Local + "/include"
	version(t, l, "xss", "1", "include/X11/extensions/scrnsaver.h", "lib/libXss.so.1")
	version(t, l, "xp", "1", "include/X11/extensions/Xpresent.h", "lib/libXpresent.so.1")

	// xss linked the old way: include/X11 is one link to its directory
	os.MkdirAll(inc, 0o755)
	old := filepath.Join(l.Opt, "xss", "current", "include", "X11")
	if err := os.Symlink(old, inc+"/X11"); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(l.Local+"/lib", 0o755)
	os.Symlink(filepath.Join(l.Opt, "xss", "current", "lib", "libXss.so.1"), l.Local+"/lib/libXss.so.1")
	if err := l.writeRecord("xss", map[string]bool{inc + "/X11": true, l.Local + "/lib/libXss.so.1": true}); err != nil {
		t.Fatal(err)
	}

	if _, err := l.Link("xp"); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(inc + "/X11"); err != nil || !fi.IsDir() {
		t.Fatalf("include/X11 is still a link: %v", err)
	}
	for _, h := range []string{"scrnsaver.h", "Xpresent.h"} {
		if _, err := os.Stat(inc + "/X11/extensions/" + h); err != nil {
			t.Errorf("%s not reachable: %v", h, err)
		}
	}
	rec, _ := l.Recorded("xss")
	if contains(rec, inc+"/X11") || !contains(rec, inc+"/X11/extensions/scrnsaver.h") {
		t.Errorf("xss record not updated: %v", rec)
	}
	if probs, _ := l.Check(); len(probs) != 0 {
		t.Errorf("check: %v", probs)
	}
	// relinking xss (now planned per file) is a no-op
	if res, err := l.Link("xss"); err != nil || res.Made != 0 {
		t.Errorf("relink xss: %v %+v", err, res)
	}

	// unlinking xp keeps xss's header and the directory
	if _, err := l.Unlink("xp"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(inc + "/X11/extensions/Xpresent.h"); err == nil {
		t.Error("Xpresent.h link left behind")
	}
	if _, err := os.Stat(inc + "/X11/extensions/scrnsaver.h"); err != nil {
		t.Error("xss header lost")
	}
	// unlinking xss empties and prunes include/X11, but not include itself
	if _, err := l.Unlink("xss"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(inc + "/X11"); err == nil {
		t.Error("empty include/X11 not pruned")
	}
	if !isDir(inc) {
		t.Error("include itself was removed")
	}

	// optlink.skip naming a directory skips the files below it
	write(t, filepath.Join(l.Opt, "xp", "1", "optlink.skip"), "include/X11\n")
	_, links, skipped, err := l.Plan("xp")
	if err != nil || len(skipped) != 1 || skipped[0] != "include/X11/extensions/Xpresent.h" {
		t.Errorf("skip by directory: %v %v", skipped, err)
	}
	for _, k := range links {
		if strings.Contains(k.Rel, "include/") {
			t.Errorf("skipped header planned: %s", k.Rel)
		}
	}
}

// TestExchange: both ways of swapping two directories (renameat2 where the
// filesystem has it, three renames elsewhere) swap the contents and leave
// nothing behind.
func TestExchange(t *testing.T) {
	for name, swap := range map[string]func(a, b string) error{"exchange": exchange, "exchangeByRename": exchangeByRename} {
		dir := t.TempDir()
		a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
		os.MkdirAll(a, 0o755)
		os.MkdirAll(b, 0o755)
		os.WriteFile(filepath.Join(a, "f"), []byte("A"), 0o644)
		os.WriteFile(filepath.Join(b, "f"), []byte("B"), 0o644)
		if err := swap(a, b); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		ga, _ := os.ReadFile(filepath.Join(a, "f"))
		gb, _ := os.ReadFile(filepath.Join(b, "f"))
		if string(ga) != "B" || string(gb) != "A" {
			t.Fatalf("%s: a has %q, b has %q", name, ga, gb)
		}
		if ents, _ := os.ReadDir(dir); len(ents) != 2 {
			t.Fatalf("%s: left %d entries in %s", name, len(ents), dir)
		}
	}
}

// TestInstallPrunesOldLinks: installing a new version (an upgrade) removes the
// links of files only the old version had, such as an old library's full name
// (libmpv.so.2.5.0 after mpv 0.42 brought libmpv.so.2.6.0); Check stays clean.
func TestInstallPrunesOldLinks(t *testing.T) {
	l, _ := newLayout(t)
	s1 := t.TempDir()
	write(t, filepath.Join(s1, "lib/libfoo.so.2.5.0"), "v1")
	write(t, filepath.Join(s1, "bin/foo"), "v1")
	if _, err := l.Install("foo", "1.0", s1, false); err != nil {
		t.Fatal(err)
	}
	s2 := t.TempDir()
	write(t, filepath.Join(s2, "lib/libfoo.so.2.6.0"), "v2")
	write(t, filepath.Join(s2, "bin/foo"), "v2")
	res, err := l.Install("foo", "2.0", s2, false)
	if err != nil || res.Removed != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := os.Lstat(filepath.Join(l.Local, "lib/libfoo.so.2.5.0")); err == nil {
		t.Error("the old library's link is still there")
	}
	if probs, _ := l.Check(); len(probs) != 0 {
		t.Errorf("problems: %v", probs)
	}
	// a recorded link something else removed meanwhile (ldconfig does that to
	// dangling library links) leaves the record on the next switch
	s3 := t.TempDir()
	write(t, filepath.Join(s3, "lib/libfoo.so.2.7.0"), "v3")
	write(t, filepath.Join(s3, "bin/foo"), "v3")
	if _, err := l.Install("foo", "3.0", s3, false); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(l.Local, "lib/libfoo.so.2.7.0"))
	if _, err := l.Switch("foo", "2.0"); err != nil {
		t.Fatal(err)
	}
	if probs, _ := l.Check(); len(probs) != 0 {
		t.Errorf("problems after a link vanished: %v", probs)
	}
}

// TestSystemIntegration: a package's D-Bus services and policies, udev rules,
// gdk-pixbuf loaders and GIO modules are linked into the system directories
// that exist (no optlink.extra needed; an extra line for the same target is
// merged), and the system is told when links there change.
func TestSystemIntegration(t *testing.T) {
	l, _ := newLayout(t)
	root := l.System
	var told [][]string
	l.Hooks.System = func(changed []string) { told = append(told, changed) }
	l.PixbufLoaders = filepath.Join(root, "usr/lib64/gdk-pixbuf-2.0/2.10.0/loaders")
	l.GIOModules = filepath.Join(root, "usr/lib64/gio/modules")
	for _, d := range []string{"usr/share/dbus-1/services", "usr/share/dbus-1/system.d", "usr/lib/udev/rules.d",
		"usr/lib64/gdk-pixbuf-2.0/2.10.0/loaders", "usr/lib64/gio/modules"} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	dir := version(t, l, "foo", "1.0", "bin/foo",
		"share/dbus-1/services/org.foo.service", "share/dbus-1/system.d/org.foo.conf",
		"lib/udev/rules.d/90-foo.rules", "lib/udev/hwdb.d/90-foo.hwdb",
		"lib/gdk-pixbuf-2.0/2.10.0/loaders/libpixbufloader_foo.so", "lib/gio/modules/libgiofoo.so")
	write(t, filepath.Join(dir, "optlink.extra"), "share/dbus-1/services/org.foo.service "+root+"/usr/share/dbus-1/services/org.foo.service\n")
	res, err := l.Link("foo")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"usr/share/dbus-1/services/org.foo.service", "usr/share/dbus-1/system.d/org.foo.conf",
		"usr/lib/udev/rules.d/90-foo.rules", "usr/lib64/gdk-pixbuf-2.0/2.10.0/loaders/libpixbufloader_foo.so",
		"usr/lib64/gio/modules/libgiofoo.so",
	}
	for _, w := range want {
		if _, err := os.Stat(filepath.Join(root, w)); err != nil {
			t.Errorf("%s not linked: %v", w, err)
		}
	}
	// no hwdb.d directory on this system: not linked
	if _, err := os.Lstat(filepath.Join(root, "usr/lib/udev/hwdb.d/90-foo.hwdb")); err == nil {
		t.Error("linked into a hwdb.d that did not exist")
	}
	if res.Total != 6 { // bin/foo + 5 (the extra line merged)
		t.Errorf("total %d", res.Total)
	}
	if len(told) != 1 || len(told[0]) != 6 {
		t.Fatalf("system told %v", told)
	}
	if _, err := l.Unlink("foo"); err != nil {
		t.Fatal(err)
	}
	if len(told) != 2 || len(told[1]) != 6 {
		t.Fatalf("unlink: system told %v", told)
	}
	for _, w := range want {
		if _, err := os.Lstat(filepath.Join(root, w)); err == nil {
			t.Errorf("%s still linked after unlink", w)
		}
	}
}

// TestOldVersions: all versions but the current one and the keep most recently
// installed others.
func TestOldVersions(t *testing.T) {
	l, _ := newLayout(t)
	for i, v := range []string{"1.0", "2.0", "1.5", "3.0"} {
		version(t, l, "foo", v, "bin/foo")
		ts := time.Now().Add(time.Duration(i-10) * time.Hour)
		os.Chtimes(filepath.Join(l.Opt, "foo", v), ts, ts)
	}
	l.setCurrent("foo", "2.0") // not the newest
	for keep, want := range map[int]string{0: "1.0 1.5 3.0", 1: "1.0 1.5", 2: "1.0", 3: ""} {
		got, err := l.OldVersions("foo", keep)
		if err != nil || strings.Join(got, " ") != want {
			t.Errorf("keep %d: %v %v, want %q", keep, got, err, want)
		}
	}
}

// TestMissingLibs: a program of one package needs a library of another (linked
// into /usr/local/lib); unlinking that package leaves the program without it,
// which the library check and Check report. A program that brings its own
// library in its package (Firefox) is fine without an rpath.
func TestMissingLibs(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("needs cc")
	}
	l, _ := newLayout(t)
	// lpm's links, then the system's own directories (Debian's libc is in /usr/lib/x86_64-linux-gnu)
	l.LibDirs = append([]string{l.Local + "/lib"}, LoaderDirs("")...)
	tmp := t.TempDir()
	cc := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("cc", args...).CombinedOutput(); err != nil {
			t.Fatalf("cc %v: %v\n%s", args, err, out)
		}
	}
	os.WriteFile(filepath.Join(tmp, "foo.c"), []byte("int foo(void){return 1;}\n"), 0o644)
	os.WriteFile(filepath.Join(tmp, "main.c"), []byte("int foo(void);\nint main(void){return foo();}\n"), 0o644)
	cc("-shared", "-fPIC", "-Wl,-soname,libfoo.so.1", "-o", filepath.Join(tmp, "libfoo.so.1"), filepath.Join(tmp, "foo.c"))
	cc("-o", filepath.Join(tmp, "prog"), filepath.Join(tmp, "main.c"), filepath.Join(tmp, "libfoo.so.1"))
	copyTo := func(src, dst string) {
		b, _ := os.ReadFile(src)
		os.MkdirAll(filepath.Dir(dst), 0o755)
		os.WriteFile(dst, b, 0o755)
	}
	// libfoo in package lib, prog in package app, and a bundled app with its own copy
	da := version(t, l, "lib", "1.0")
	copyTo(filepath.Join(tmp, "libfoo.so.1"), filepath.Join(da, "lib/libfoo.so.1"))
	db := version(t, l, "app", "1.0")
	copyTo(filepath.Join(tmp, "prog"), filepath.Join(db, "bin/prog"))
	dc := version(t, l, "bundled", "1.0")
	copyTo(filepath.Join(tmp, "prog"), filepath.Join(dc, "bin/bundled"))
	copyTo(filepath.Join(tmp, "libfoo.so.1"), filepath.Join(dc, "lib/bundled/libfoo.so.1"))
	for _, n := range []string{"lib", "app"} {
		if _, err := l.Link(n); err != nil {
			t.Fatal(err)
		}
	}
	l.setCurrent("bundled", "1.0")
	if ms, err := l.MissingLibs(); err != nil || len(ms) != 0 {
		t.Fatalf("missing before: %v %v", ms, err)
	}
	if _, err := l.Unlink("lib"); err != nil {
		t.Fatal(err)
	}
	ms, err := l.MissingLibs()
	if err != nil || len(ms) != 1 || ms[0].Package != "app" || ms[0].Lib != "libfoo.so.1" {
		t.Fatalf("missing after unlink: %+v %v", ms, err)
	}
	probs, _ := l.Check()
	found := false
	for _, p := range probs {
		if p.Kind == "missing-lib" && strings.HasSuffix(p.Path, "bin/prog") {
			found = true
		}
	}
	if !found {
		t.Errorf("Check: %v", probs)
	}
}
