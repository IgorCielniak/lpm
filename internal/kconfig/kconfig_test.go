package kconfig

import (
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

const sample = `#
# Automatically generated file; DO NOT EDIT.
CONFIG_NAMESPACES=y
CONFIG_USER_NS=y
CONFIG_FUSE_FS=m
CONFIG_LOCALVERSION="-luks"
# CONFIG_OVERLAY_FS is not set
`

func TestLoadPlainAndGzip(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "config")
	os.WriteFile(plain, []byte(sample), 0o644)
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	w.Write([]byte(sample))
	w.Close()
	zipped := filepath.Join(dir, "config.gz")
	os.WriteFile(zipped, gz.Bytes(), 0o644)
	for _, p := range []string{plain, zipped} {
		c, err := Load(p)
		if err != nil {
			t.Fatal(err)
		}
		if c.Syms["USER_NS"] != "y" || c.Syms["LOCALVERSION"] != "-luks" || c.Syms["OVERLAY_FS"] != "" {
			t.Errorf("%s: %v", p, c.Syms)
		}
	}
	os.WriteFile(plain, []byte("hello\n"), 0o644)
	if _, err := Load(plain); err == nil {
		t.Error("a file without options loaded")
	}
}

func TestCheck(t *testing.T) {
	c, _ := Parse("x", []byte(sample))
	for spec, want := range map[string]bool{
		"USER_NS": true, "CONFIG_USER_NS": true, "FUSE_FS": false, "FUSE_FS=m": true,
		"OVERLAY_FS=m": false, "PID_NS": false,
	} {
		r, ok := ParseReq(spec)
		if !ok {
			t.Fatalf("ParseReq(%q)", spec)
		}
		if got, _ := c.Met(r); got != want {
			t.Errorf("%s: met = %v", spec, got)
		}
	}
	if _, ok := ParseReq("lower_case"); ok {
		t.Error("lower case accepted")
	}
	f, _ := Lookup("appimage")
	if res := c.Check(f.Reqs); len(res) != 1 || !res[0].OK {
		t.Errorf("appimage: %+v", res)
	}
	f, _ = Lookup("sandbox")
	bad := 0
	for _, r := range c.Check(f.Reqs) {
		if !r.OK {
			bad++
		}
	}
	if bad != 4 { // PID_NS NET_NS IPC_NS UTS_NS
		t.Errorf("sandbox: %d missing", bad)
	}
}

func TestSysctlProblems(t *testing.T) {
	proc := t.TempDir()
	os.MkdirAll(filepath.Join(proc, "user"), 0o755)
	os.WriteFile(filepath.Join(proc, "user/max_user_namespaces"), []byte("0\n"), 0o644)
	f, _ := Lookup("sandbox")
	if p := SysctlProblems(f, proc); len(p) != 1 {
		t.Errorf("problems: %v", p)
	}
	os.WriteFile(filepath.Join(proc, "user/max_user_namespaces"), []byte("63000\n"), 0o644)
	if p := SysctlProblems(f, proc); len(p) != 0 {
		t.Errorf("problems: %v", p)
	}
}
