package store

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/IgorCielniak/lpm/internal/btrfs"
)

// btrfsFixture is a fixture whose LPM_ROOT is on the btrfs named by
// LPM_BTRFS_TEST_DIR (see package btrfs).
func btrfsFixture(t *testing.T) *fixture {
	base := os.Getenv("LPM_BTRFS_TEST_DIR")
	if base == "" {
		t.Skip("LPM_BTRFS_TEST_DIR not set")
	}
	t.Setenv("TMPDIR", base)
	t.Setenv("LPM_STORE_SUBVOLUMES", "")
	return newFixture(t)
}

func TestSubvolumeRollback(t *testing.T) {
	f := btrfsFixture(t)
	f.add("app", "1", "", map[string]string{"usr/bin/app": "app1", "etc/app.conf": "default1"}, "etc/app.conf")
	f.add("gone", "1", "", map[string]string{"etc/gone.conf": "g1"}, "etc/gone.conf")
	st := f.install("app")
	if !st.Subvolume() {
		t.Fatal("store root is not a subvolume")
	}
	// a file no package owns (as scripts write them)
	os.WriteFile(filepath.Join(st.Root, "var-state"), []byte("gen1"), 0o644)
	st = f.install("gone") // generation 2
	os.WriteFile(filepath.Join(st.Root, "var-state"), []byte("gen2"), 0o644)
	os.WriteFile(filepath.Join(st.Root, "etc/app.conf"), []byte("mine"), 0o644)
	os.WriteFile(filepath.Join(st.Root, "etc/gone.conf"), []byte("mine too"), 0o644)
	f.add("app", "2", "", map[string]string{"usr/bin/app": "app2", "etc/app.conf": "default2"}, "etc/app.conf")
	st = f.upgrade() // generation 3
	if got := st.SnapshotGenerations(); len(got) != 3 {
		t.Fatalf("snapshot generations %v", got)
	}

	// without the package cache only a snapshot can bring generation 1 back
	os.RemoveAll(f.env.Paths.PkgCacheDir())
	st = f.store()
	if !st.CanRestore(1) {
		t.Fatal("generation 1 cannot be restored")
	}
	plan, err := st.PlanRollback(1)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyCached(plan, ApplyOpts{NoScripts: true}); err != nil {
		t.Fatal(err)
	}
	st = f.store()
	if err := st.LoadDetails(); err != nil {
		t.Fatal(err)
	}
	app := st.State.Packages["app"]
	if app == nil || app.Pkg.Version != "1" || st.State.Packages["gone"] != nil || st.State.Generation != 4 {
		t.Fatalf("state after rollback: %v gen %d", st.Names(), st.State.Generation)
	}
	if len(app.Files) == 0 {
		t.Error("file lists not restored")
	}
	for path, want := range map[string]string{
		"usr/bin/app":  "app1",                                    // the tree of generation 1
		"etc/app.conf": "mine", "etc/app.conf.lpmnew": "default1", // the user's config wins
		"etc/gone.conf.lpmsave": "mine too",
	} {
		if v, _ := f.read(st, path); v != want {
			t.Errorf("%s = %q, want %q", path, v, want)
		}
	}
	if _, ok := f.read(st, "var-state"); ok {
		t.Error("a file written after generation 1 was taken is still there")
	}
	if _, ok := f.read(st, "etc/gone.conf"); ok {
		t.Error("a file of a package generation 1 lacks is still there")
	}
	if _, err := os.Lstat(st.Root + ".lpm-next"); !os.IsNotExist(err) {
		t.Errorf("the old tree was left behind: %v", err)
	}
	if !btrfs.IsSubvolume(st.genRoot(4)) {
		t.Error("the new generation has no snapshot")
	}

	// pruning and destroying delete snapshots, read-only as they are
	if err := st.RemoveGeneration(2); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(st.genRoot(2)); !os.IsNotExist(err) {
		t.Error("generation 2's snapshot is still there")
	}
	if err := st.Destroy(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(st.Dir); !os.IsNotExist(err) {
		t.Errorf("store still there: %v", err)
	}
}

func TestConvertToSubvolume(t *testing.T) {
	f := btrfsFixture(t)
	f.add("app", "1", "", map[string]string{"usr/bin/app": "app1"})
	t.Setenv("LPM_STORE_SUBVOLUMES", "0")
	st := f.install("app")
	if st.Subvolume() || st.CanRestore(1) {
		t.Fatal("LPM_STORE_SUBVOLUMES=0 made a subvolume")
	}
	os.Chmod(filepath.Join(st.Root, "usr"), 0o555) // packages ship read-only dirs
	t.Setenv("LPM_STORE_SUBVOLUMES", "")
	if err := st.ConvertToSubvolume(); err != nil {
		t.Fatal(err)
	}
	if !st.Subvolume() || !st.CanRestore(1) {
		t.Fatal("not converted")
	}
	if v, _ := f.read(st, "usr/bin/app"); v != "app1" {
		t.Errorf("content lost: %q", v)
	}
	if fi, _ := os.Stat(filepath.Join(st.Root, "usr")); fi.Mode().Perm() != 0o555 {
		t.Errorf("modes not kept: %v", fi.Mode())
	}
	os.Chmod(filepath.Join(st.Root, "usr"), 0o755)
}
