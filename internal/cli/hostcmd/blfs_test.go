package hostcmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCollectUpper(t *testing.T) {
	up := t.TempDir()
	prefix := "/opt/foo/1.0"
	staged := up + prefix
	w := func(rel, body string) {
		p := filepath.Join(up, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(body), 0o644)
	}
	w("opt/foo/1.0/bin/foo", "bin")
	w("opt/foo/1.0/share/doc/foo/README", "doc")
	w("usr/share/doc/foo/README", "other")             // the prefix has its own
	w("usr/share/foo/data", "data")                    // moved
	w("usr/share/icons/hicolor/icon-theme.cache", "c") // ignored
	w("etc/foo.conf", "conf")                          // left for installSystemFiles
	w("etc/ld.so.cache", "x")                          // ignored
	w("root/.bash_history", "x")                       // ignored
	os.MkdirAll(filepath.Join(up, "usr/bin"), 0o755)
	os.Symlink("foo", filepath.Join(up, "usr/bin/foo-alias"))
	os.Symlink("/usr/share/foo/data", filepath.Join(up, "usr/bin/data-link"))
	os.Symlink("/usr/bin/env", filepath.Join(up, "usr/bin/env-link"))
	rep, err := collectUpper(up, staged, prefix, "/var/tmp/lpm-build/blfs-foo")
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.moved) != 4 || len(rep.untouched) != 1 || !strings.Contains(rep.untouched[0], "share/doc/foo/README") {
		t.Errorf("%+v", rep)
	}
	if b, _ := os.ReadFile(filepath.Join(staged, "share/foo/data")); string(b) != "data" {
		t.Error("data not moved")
	}
	if l, _ := os.Readlink(filepath.Join(staged, "bin/data-link")); l != prefix+"/share/foo/data" {
		t.Errorf("data-link -> %s", l)
	}
	if l, _ := os.Readlink(filepath.Join(staged, "bin/env-link")); l != "/usr/bin/env" {
		t.Errorf("env-link -> %s", l)
	}
	if l, _ := os.Readlink(filepath.Join(staged, "bin/foo-alias")); l != "foo" {
		t.Errorf("foo-alias -> %s", l)
	}
	for _, gone := range []string{"usr", "root", "etc/ld.so.cache"} {
		if exists(filepath.Join(up, gone)) {
			t.Errorf("%s left in the upper layer", gone)
		}
	}
	if !exists(filepath.Join(up, "etc/foo.conf")) {
		t.Error("etc/foo.conf removed")
	}
	w("srv/www/index.html", "x")
	if _, err := collectUpper(up, staged, prefix, "/w"); err == nil || !strings.Contains(err.Error(), "/srv/www/index.html") {
		t.Errorf("stray: %v", err)
	}
}
