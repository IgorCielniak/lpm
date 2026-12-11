package sysnap

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func put(t *testing.T, p, data string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReadPackagesAndDiff(t *testing.T) {
	old, cur := t.TempDir(), t.TempDir()
	put(t, filepath.Join(old, "var/lib/dpkg/status"), "Package: a\nStatus: install ok installed\nVersion: 1\n\nPackage: b\nStatus: deinstall ok config-files\nVersion: 1\n\nPackage: c\nStatus: install ok installed\nVersion: 1\nDescription: x\n continued\n")
	put(t, filepath.Join(cur, "var/lib/dpkg/status"), "Package: a\nStatus: install ok installed\nVersion: 2\n\nPackage: d\nStatus: install ok installed\nVersion: 1\n")
	put(t, filepath.Join(cur, "lib/apk/db/installed"), "C:x\nP:musl\nV:1.2.5-r0\n\nP:jq\nV:1.8\n")
	put(t, filepath.Join(cur, "var/lib/pacman/local/zsh-5.9-1/desc"), "%NAME%\nzsh\n\n%VERSION%\n5.9-1\n")
	put(t, filepath.Join(cur, "var/db/xbps/pkgdb-0.38.plist"), "<dict><key>pkgver</key>\n<string>xbps-0.60_1</string></dict>")
	for _, r := range []string{old, cur} {
		os.MkdirAll(filepath.Join(r, "opt/foo/1.0"), 0o755)
		os.MkdirAll(filepath.Join(r, "opt/foo/2.0"), 0o755)
	}
	os.Symlink("1.0", filepath.Join(old, "opt/foo/current"))
	os.Symlink("2.0", filepath.Join(cur, "opt/foo/current"))
	os.MkdirAll(filepath.Join(cur, "opt/scripts/snap"), 0o755)

	o, c := ReadPackages(old), ReadPackages(cur)
	if c["apk"]["jq"] != "1.8" || c["pacman"]["zsh"] != "5.9-1" || c["xbps"]["xbps"] != "0.60_1" || o["dpkg"]["b"] != "" {
		t.Fatalf("read: %v / %v", o, c)
	}
	got := map[string]Change{}
	for _, ch := range DiffPackages(o, c) {
		got[ch.DB+" "+ch.Name] = ch
	}
	for k, want := range map[string]Change{
		"dpkg a": {"dpkg", "a", "1", "2"}, "dpkg c": {"dpkg", "c", "1", ""}, "dpkg d": {"dpkg", "d", "", "1"},
		"/opt foo": {"/opt", "foo", "1.0", "2.0"}, "/opt scripts/snap": {"/opt", "scripts/snap", "", "script"},
		"apk jq": {"apk", "jq", "", "1.8"},
	} {
		if got[k] != want {
			t.Errorf("%s: %+v, want %+v", k, got[k], want)
		}
	}
	if len(got) != 9 { // + apk musl, pacman zsh, xbps xbps
		t.Errorf("%d changes: %v", len(got), got)
	}
}

func TestDiffFilesAndResolve(t *testing.T) {
	old, cur := t.TempDir(), t.TempDir()
	stamp := time.Now().Add(-time.Hour)
	for _, r := range []string{old, cur} {
		put(t, filepath.Join(r, "etc/same"), "x")
		put(t, filepath.Join(r, "etc/changed"), "x")
		os.Chtimes(filepath.Join(r, "etc/same"), stamp, stamp)
	}
	put(t, filepath.Join(cur, "etc/changed"), "longer")
	put(t, filepath.Join(old, "etc/gone"), "")
	put(t, filepath.Join(cur, "etc/new"), "")
	os.Symlink("a", filepath.Join(old, "etc/link"))
	os.Symlink("b", filepath.Join(cur, "etc/link"))
	os.Chmod(filepath.Join(cur, "etc/same"), 0o600)
	fc, err := DiffFiles(old, cur, "/etc")
	if err != nil {
		t.Fatal(err)
	}
	want := []FileChange{{'M', "/etc/changed", "content"}, {'D', "/etc/gone", ""}, {'M', "/etc/link", "link target"},
		{'A', "/etc/new", ""}, {'M', "/etc/same", "mode"}}
	if len(fc) != len(want) {
		t.Fatalf("%v", fc)
	}
	for i := range want {
		if fc[i] != want[i] {
			t.Errorf("%d: %+v, want %+v", i, fc[i], want[i])
		}
	}

	// snapshots of every tool are found by name
	root := t.TempDir()
	m := &Manager{Root: root, Dir: filepath.Join(root, ".lpm-snapshots")}
	os.MkdirAll(filepath.Join(root, ".lpm-snapshots/lpm-x"), 0o755)
	os.MkdirAll(filepath.Join(root, ".snapshots/root-y"), 0o755)
	put(t, filepath.Join(root, ".snapshots/7/info.xml"), "")
	os.MkdirAll(filepath.Join(root, ".snapshots/7/snapshot"), 0o755)
	for name, want := range map[string]string{"lpm-x": ".lpm-snapshots/lpm-x", "root-y": ".snapshots/root-y", "7": ".snapshots/7/snapshot"} {
		if p, err := m.Resolve(name); err != nil || p != filepath.Join(root, want) {
			t.Errorf("Resolve(%s) = %s, %v", name, p, err)
		}
	}
	for _, bad := range []string{"../etc", "nope", ""} {
		if _, err := m.Resolve(bad); err == nil {
			t.Errorf("Resolve(%q) succeeded", bad)
		}
	}
}
