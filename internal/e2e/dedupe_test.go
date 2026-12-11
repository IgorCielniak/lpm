package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// TestDedupe: identical files of two stores are shared; upgrading one store
// afterwards leaves the other store's file alone.
func TestDedupe(t *testing.T) {
	r := newAPKRepo(t, apkArch())
	r.Publish(helloPkg("1.0", "r0"), greetPkg("1.0-r0", "from greet 1"))
	e := setup(t, r)
	e.run("source", "add", "fix2", "--from", "fix")
	e.run("source", "set", "fix2", "runtime=direct")
	e.run("update", "fix", "fix2")
	e.run("install", "-y", "fix:hello")
	e.run("install", "-y", "--no-export", "fix2:hello")

	bin := func(src string) string {
		return filepath.Join(e.Root, "data", "stores", src, "root", "usr", "bin", "hello")
	}
	// device and inode: btrfs numbers inodes per subvolume (each store root is one)
	ino := func(p string) [2]uint64 {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		st := fi.Sys().(*syscall.Stat_t)
		return [2]uint64{uint64(st.Dev), st.Ino}
	}
	if ino(bin("fix")) == ino(bin("fix2")) {
		t.Fatal("already shared before dedupe")
	}
	mustContain(t, e.run("dedupe", "-n"), "could be shared")
	if ino(bin("fix")) == ino(bin("fix2")) {
		t.Fatal("dedupe -n changed something")
	}
	out := e.run("dedupe")
	mustContain(t, out, "shared 1 file")
	if strings.Contains(out, "1 reflinked") {
		// copy-on-write clones: separate files that keep their permissions
		t.Log("filesystem with reflinks")
		if ino(bin("fix")) == ino(bin("fix2")) {
			t.Error("reflinked files share an inode")
		}
		for _, src := range []string{"fix", "fix2"} {
			if fi, _ := os.Stat(bin(src)); fi.Mode().Perm() != 0o755 {
				t.Errorf("%s: mode %v after a reflink", src, fi.Mode().Perm())
			}
		}
	} else {
		mustContain(t, out, "1 hard-linked")
		if ino(bin("fix")) != ino(bin("fix2")) {
			t.Error("hard-linked files have different inodes")
		}
	}
	run := func(src string) string {
		out, err := e.exec(lpmBin, "run", src+":hello")
		if err != nil {
			t.Fatalf("run %s:hello: %v\n%s", src, err, out)
		}
		return out
	}
	mustContain(t, run("fix"), "hello 1.0")
	mustContain(t, run("fix2"), "hello 1.0")
	e.run("verify", "fix")
	e.run("verify", "fix2")
	mustContain(t, e.run("dedupe"), "no duplicate files")

	// an upgrade of one store replaces its file, the other keeps 1.0
	r.Publish(helloPkg("2.0", "r0"), greetPkg("2.0-r0", "from greet 2"))
	e.run("update", "fix")
	e.run("upgrade", "-y", "fix")
	mustContain(t, run("fix"), "hello 2.0")
	mustContain(t, run("fix2"), "hello 1.0")
	if ino(bin("fix")) == ino(bin("fix2")) {
		t.Fatal("the upgrade wrote into the shared file")
	}
}
