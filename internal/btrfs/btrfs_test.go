package btrfs

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// These tests need a real btrfs: LPM_BTRFS_TEST_DIR is a writable directory on
// one (run them as a user and as root: deleting takes different paths).
func testDir(t *testing.T) string {
	t.Helper()
	base := os.Getenv("LPM_BTRFS_TEST_DIR")
	if base == "" {
		t.Skip("LPM_BTRFS_TEST_DIR not set")
	}
	if !IsBtrfs(base) {
		t.Fatalf("%s is not on btrfs", base)
	}
	dir, err := os.MkdirTemp(base, "t-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { RemoveAll(dir) })
	return dir
}

func TestNotBtrfs(t *testing.T) {
	dir := t.TempDir()
	if IsBtrfs(dir) {
		t.Skip("TMPDIR is on btrfs")
	}
	if IsSubvolume(dir) {
		t.Error("a tmpfs/ext4 directory is a subvolume")
	}
	if err := Create(filepath.Join(dir, "x")); err == nil {
		t.Error("Create on a non-btrfs filesystem succeeded")
	}
	if err := setName(make([]byte, 10), "a/b"); err == nil {
		t.Error("a name with a slash was accepted")
	}
}

func TestCreateSnapshotDelete(t *testing.T) {
	dir := testDir(t)
	sv := filepath.Join(dir, "sv")
	if err := Create(sv); err != nil {
		t.Fatal(err)
	}
	if !IsSubvolume(sv) {
		t.Fatal("created path is not a subvolume")
	}
	os.WriteFile(filepath.Join(sv, "file"), []byte("v1"), 0o644)
	os.MkdirAll(filepath.Join(sv, "a/b"), 0o755)
	if IsSubvolume(filepath.Join(sv, "a")) {
		t.Error("a plain directory is a subvolume")
	}

	snap := filepath.Join(dir, "snap")
	if err := Snapshot(sv, snap, true); err != nil {
		t.Fatal(err)
	}
	if ro, err := ReadOnly(snap); err != nil || !ro {
		t.Errorf("snapshot read-only = %v, %v", ro, err)
	}
	err := os.WriteFile(filepath.Join(snap, "file"), []byte("x"), 0o644)
	if !errors.Is(err, unix.EROFS) {
		t.Errorf("writing into a read-only snapshot: %v", err)
	}
	os.WriteFile(filepath.Join(sv, "file"), []byte("v2"), 0o644)
	if b, _ := os.ReadFile(filepath.Join(snap, "file")); string(b) != "v1" {
		t.Errorf("snapshot changed with its source: %q", b)
	}

	// writable snapshot of the read-only one, with a nested subvolume inside
	rw := filepath.Join(dir, "rw")
	if err := Snapshot(snap, rw, false); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rw, "file"), []byte("v3"), 0o644); err != nil {
		t.Errorf("writable snapshot: %v", err)
	}
	nested := filepath.Join(rw, "a/nested")
	if err := Create(nested); err != nil {
		t.Fatal(err)
	}
	if err := Snapshot(sv, filepath.Join(nested, "deeper"), true); err != nil {
		t.Fatal(err)
	}
	if n, _ := nestedSubvolumes(rw); len(n) != 2 {
		t.Errorf("nested = %v", n)
	}
	if err := Delete(rw); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(rw); !os.IsNotExist(err) {
		t.Errorf("rw still there: %v", err)
	}
	if err := Delete(snap); err != nil {
		t.Fatal(err)
	}
	if err := Delete(filepath.Join(sv, "a")); err == nil {
		t.Error("deleting a plain directory as a subvolume succeeded")
	}
}

func TestRemoveAllWithSnapshots(t *testing.T) {
	dir := testDir(t)
	tree := filepath.Join(dir, "tree")
	os.MkdirAll(filepath.Join(tree, "gens"), 0o755)
	root := filepath.Join(tree, "root")
	if err := Create(root); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(root, "f"), nil, 0o644)
	for _, g := range []string{"1", "2"} {
		if err := Snapshot(root, filepath.Join(tree, "gens", g), true); err != nil {
			t.Fatal(err)
		}
	}
	if err := RemoveAll(tree); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(tree); !os.IsNotExist(err) {
		t.Errorf("tree still there: %v", err)
	}
	if err := RemoveAll(tree); err != nil {
		t.Errorf("RemoveAll of a missing path: %v", err)
	}
}
