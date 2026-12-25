package cli

import (
	"os"
	"path/filepath"
	"testing"
)

// TestFindEmulators: box64 and qemu-x86_64 are found in stores, the first
// store directory (the system's) winning; a recipe's /usr/local box64 before a
// package's /usr/bin one.
func TestFindEmulators(t *testing.T) {
	sys, user := t.TempDir(), t.TempDir()
	mk := func(p string) {
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("x"), 0o755)
	}
	mk(filepath.Join(user, "debian", "root", "usr/local/bin/box64"))
	mk(filepath.Join(sys, "debian", "root", "usr/bin/box64"))
	mk(filepath.Join(sys, "debian", "root", "usr/local/bin/box64"))
	mk(filepath.Join(user, "alpine", "root", "usr/bin/qemu-x86_64"))
	box, qemu := findEmulators([]string{sys, user})
	if box == nil || box.root != filepath.Join(sys, "debian", "root") || box.cmd != "box64" {
		t.Errorf("box64: %+v", box)
	}
	if qemu == nil || qemu.root != filepath.Join(user, "alpine", "root") || qemu.cmd != "qemu-x86_64" {
		t.Errorf("qemu: %+v", qemu)
	}
	if b, q := findEmulators([]string{t.TempDir()}); b != nil || q != nil {
		t.Errorf("empty stores: %+v %+v", b, q)
	}
	// choice: a non-ELF (not Go) goes to box64, falling back to qemu
	prog := filepath.Join(t.TempDir(), "p")
	os.WriteFile(prog, []byte("#!/bin/sh\n"), 0o755)
	if e := binfmtChoice(prog, box, qemu); e != box {
		t.Errorf("not Go: %+v", e)
	}
	if e := binfmtChoice(prog, nil, qemu); e != qemu {
		t.Errorf("no box64: %+v", e)
	}
}
