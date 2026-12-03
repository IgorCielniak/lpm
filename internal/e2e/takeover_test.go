package e2e

import (
	"os"
	"path/filepath"
	"testing"
)

func sharePkg(name, version, body string, withFile bool) apkPkg {
	files := []file{{Name: "usr/"}, {Name: "usr/share/"}, {Name: "usr/share/" + name + "/"},
		{Name: "usr/share/" + name + "/own", Body: []byte(name)}}
	if withFile {
		files = append(files, file{Name: "usr/share/common.conf", Body: []byte(body)})
	}
	return apkPkg{Name: name, Version: version, Files: files}
}

// TestTakeoverGiveBack: when a package that took over another package's
// file lets it go (removed, or upgraded to a version without it), the
// previous owner gets its own version of the file back.
func TestTakeoverGiveBack(t *testing.T) {
	r := newAPKRepo(t, apkArch())
	r.Publish(sharePkg("first", "1.0-r0", "from first", true), sharePkg("second", "1.0-r0", "from second", true))
	e := setup(t, r)
	e.run("update", "fix")
	conf := filepath.Join(e.Root, "data", "stores", "fix", "root", "usr", "share", "common.conf")
	read := func() string { b, _ := os.ReadFile(conf); return string(b) }

	e.run("install", "-y", "fix:first")
	e.run("install", "-y", "fix:second")
	if got := read(); got != "from second" {
		t.Fatalf("after the takeover: %q", got)
	}
	mustContain(t, e.run("owns", conf), "second")

	// removal gives the file back
	e.run("remove", "-y", "fix:second")
	if got := read(); got != "from first" {
		t.Fatalf("after removing the new owner: %q", got)
	}
	mustContain(t, e.run("owns", conf), "first")
	e.run("verify", "fix")

	// so does an upgrade that stops shipping it
	e.run("install", "-y", "fix:second")
	r.Publish(sharePkg("second", "2.0-r0", "", false))
	e.run("update", "fix")
	e.run("upgrade", "-y", "fix")
	if got := read(); got != "from first" {
		t.Fatalf("after upgrading the new owner: %q", got)
	}
	mustContain(t, e.run("owns", conf), "first")

	// and removing the original owner removes the file for good
	e.run("remove", "-y", "fix:first")
	if _, err := os.Stat(conf); err == nil {
		t.Fatal("common.conf survived removing its last owner")
	}
}
