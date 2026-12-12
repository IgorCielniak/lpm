package cli

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/IgorCielniak/lpm/internal/db"
)

// TestRunningBuilds: held build, BLFS and kernel locks count (this process's
// own included); free lock files and opt- locks do not. The CPUs are shared
// among them, rounded up.
func TestRunningBuilds(t *testing.T) {
	data := t.TempDir()
	os.MkdirAll(filepath.Join(data, "locks"), 0o755)
	os.MkdirAll(filepath.Join(data, "kernel"), 0o755)
	for _, f := range []string{"locks/build-recipe-old.lock", "locks/opt-foo.lock"} {
		os.WriteFile(filepath.Join(data, f), nil, 0o600)
	}
	if n := runningBuilds(data); n != 0 {
		t.Fatalf("idle: %d", n)
	}
	var held []*db.Lock
	for _, f := range []string{"locks/build-recipe-a.lock", "locks/blfs-b.lock", "kernel/lock", "locks/opt-foo.lock"} {
		l, err := db.TryAcquire(filepath.Join(data, f), "test")
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, l)
	}
	if n := runningBuilds(data); n != 3 {
		t.Fatalf("3 builds (and an opt lock): %d", n)
	}
	held[0].Release()
	if n := runningBuilds(data); n != 2 {
		t.Fatalf("after one finished: %d", n)
	}
	for _, c := range []struct{ n, running, want int }{{4, 0, 4}, {4, 1, 4}, {4, 2, 2}, {4, 3, 2}, {4, 8, 1}, {16, 3, 6}} {
		if got := jobsShare(c.n, c.running); got != c.want {
			t.Errorf("jobsShare(%d, %d) = %d, want %d", c.n, c.running, got, c.want)
		}
	}
}

// TestGrubCanWrite: GRUB cannot write grubenv on btrfs or a device-mapper
// device; on this machine's root (when it is one of those) lpm kernel try refuses.
func TestGrubCanWrite(t *testing.T) {
	var st syscall.Statfs_t
	if err := syscall.Statfs("/", &st); err != nil {
		t.Skip(err)
	}
	src := mountSource("/")
	plain := st.Type != 0x9123683E && !strings.HasPrefix(src, "/dev/mapper/") && !strings.HasPrefix(src, "/dev/dm-")
	if err := grubCanWrite("/"); (err == nil) != plain {
		t.Errorf("/ (%s, type %x): %v", src, st.Type, err)
	}
}
