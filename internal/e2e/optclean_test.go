package e2e

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestOptClean: lpm opt clean removes old versions, keeping the current one and
// the newest N others; -n only lists them; scripts are left alone.
func TestOptClean(t *testing.T) {
	e := newEnv(t)
	sys := filepath.Join(e.Root, "sys")
	e.vars = append(e.vars, "LPM_OPT_ROOT="+sys)
	opt := filepath.Join(sys, "opt")
	for i, v := range []string{"1.0", "2.0", "3.0", "4.0"} {
		d := filepath.Join(opt, "foo", v, "bin")
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, "foo"), []byte("#!/bin/sh\n"), 0o755)
		ts := time.Now().Add(time.Duration(i-10) * time.Hour)
		os.Chtimes(filepath.Join(opt, "foo", v), ts, ts)
	}
	os.Symlink("4.0", filepath.Join(opt, "foo", "current"))
	os.MkdirAll(filepath.Join(opt, "scripts", "tool", "bin"), 0o755)
	os.WriteFile(filepath.Join(opt, "scripts", "tool", "bin", "tool"), []byte("#!/bin/sh\n"), 0o755)

	out := e.run("opt", "clean", "-n")
	mustContain(t, out, "foo 1.0")
	mustContain(t, out, "foo 2.0")
	mustLack(t, out, "foo 3.0")
	mustContain(t, out, "would remove 2 old version(s)")
	if _, err := os.Stat(filepath.Join(opt, "foo", "1.0")); err != nil {
		t.Fatal("-n removed something")
	}
	e.run("opt", "clean", "-y")
	for v, want := range map[string]bool{"1.0": false, "2.0": false, "3.0": true, "4.0": true} {
		if _, err := os.Stat(filepath.Join(opt, "foo", v)); (err == nil) != want {
			t.Errorf("foo %s present: %v, want %v", v, err == nil, want)
		}
	}
	e.run("opt", "clean", "--keep", "0", "-y", "foo")
	if _, err := os.Stat(filepath.Join(opt, "foo", "3.0")); err == nil {
		t.Error("--keep 0 kept 3.0")
	}
	if _, err := os.Stat(filepath.Join(opt, "foo", "4.0")); err != nil {
		t.Error("the current version was removed")
	}
	if _, err := os.Stat(filepath.Join(opt, "scripts", "tool")); err != nil {
		t.Error("a script was removed")
	}
}
