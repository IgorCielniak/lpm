package sysnap

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/IgorCielniak/lpm/internal/btrfs"
)

func TestDetect(t *testing.T) {
	t.Setenv("LPM_NOSNAP", "")
	plain := t.TempDir()
	if m := Detect(Options{Mode: "off", Root: plain}); m.Kind != None || !strings.Contains(m.Reason, "off") {
		t.Errorf("off: %+v", m)
	}
	if !btrfs.IsBtrfs(plain) {
		if m := Detect(Options{Root: plain}); m.Kind != None || !strings.Contains(m.Reason, "not a btrfs") {
			t.Errorf("not btrfs: %+v", m)
		}
	}
	if m := Detect(Options{}); m.Kind == None && m.Before("x") != "" {
		t.Error("Before without a backend said something")
	}
}

func TestCleanReason(t *testing.T) {
	for in, want := range map[string]string{"native-install": "native-install", "opt link gtk4": "opt_link_gtk4",
		"../x": "x", "a/b c": "a_b_c", "": ""} {
		if got := CleanReason(in); got != want {
			t.Errorf("CleanReason(%q) = %q, want %q", in, got, want)
		}
	}
}

// native snapshots on a real btrfs (LPM_BTRFS_TEST_DIR, see package btrfs)
func TestNative(t *testing.T) {
	base := os.Getenv("LPM_BTRFS_TEST_DIR")
	if base == "" {
		t.Skip("LPM_BTRFS_TEST_DIR not set")
	}
	t.Setenv("LPM_NOSNAP", "")
	dir, err := os.MkdirTemp(base, "sysnap-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { btrfs.RemoveAll(dir) })
	root := filepath.Join(dir, "root")
	if err := btrfs.Create(root); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(root, "etc-file"), []byte("v1"), 0o644)
	m := Detect(Options{Root: root, SnapTool: "/nonexistent", Keep: 2})
	if m.Kind != Native && m.Kind != Snapper {
		t.Fatalf("kind %q: %s", m.Kind, m.Reason)
	}
	m.Kind = Native
	clock := time.Date(2026, 12, 11, 10, 0, 0, 0, time.Local)
	m.now = func() time.Time { clock = clock.Add(time.Minute); return clock }
	// a foreign snapshot in the same directory is never touched
	for _, r := range []string{"native-install", "opt-link-gtk4", "native-remove"} {
		if _, err := m.createNative(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := btrfs.Snapshot(root, filepath.Join(m.Dir, "root-2026-01-01_000000-manual"), true); err != nil {
		t.Fatal(err)
	}
	list, err := m.List()
	if err != nil || len(list) != 3 || list[0].Reason != "native-install" || list[0].Time.Minute() != 1 {
		t.Fatalf("list: %+v %v", list, err)
	}
	if b, _ := os.ReadFile(filepath.Join(list[0].Path, "etc-file")); string(b) != "v1" {
		t.Errorf("snapshot content %q", b)
	}
	gone, err := m.Prune(m.Keep)
	if err != nil || len(gone) != 1 || gone[0] != list[0].Name {
		t.Errorf("prune: %v %v", gone, err)
	}
	if err := m.Delete("root-2026-01-01_000000-manual"); err == nil {
		t.Error("deleted a snapshot lpm did not make")
	}
	if err := m.Delete("lpm-2026-12-11_100300-native-remove"); err != nil {
		t.Error(err)
	}
	list, _ = m.List()
	if len(list) != 1 || list[0].Reason != "opt-link-gtk4" {
		t.Errorf("after delete: %+v", list)
	}
	if !btrfs.IsSubvolume(filepath.Join(m.Dir, "root-2026-01-01_000000-manual")) {
		t.Error("the foreign snapshot is gone")
	}
	// Before: once per run
	if os.Geteuid() == 0 {
		resetOnce()
		if msg := m.Before("first"); !strings.HasPrefix(msg, "snapshot ") {
			t.Errorf("Before: %q", msg)
		}
		if msg := m.Before("second"); msg != "" {
			t.Errorf("second Before: %q", msg)
		}
	}
}
