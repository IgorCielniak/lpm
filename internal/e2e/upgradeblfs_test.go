package e2e

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/IgorCielniak/lpm/internal/blfs"
)

// TestUpgradeBlfsOrigin: lpm upgrade reports an /opt build from BLFS when
// the book has a newer version; not when the build is newer than the book
// (built from upstream: going to the book's would be a downgrade).
func TestUpgradeBlfsOrigin(t *testing.T) {
	e := newEnv(t, "LPM_NATIVE=lfs")
	opt := filepath.Join(e.Root, "optroot", "opt")
	for n, v := range map[string]string{"old": "1.0", "ahead": "4.24.2"} {
		os.MkdirAll(filepath.Join(opt, n, v, "bin"), 0o755)
		os.WriteFile(filepath.Join(opt, n, v, "bin", n), []byte("#!/bin/sh\n"), 0o755)
		os.WriteFile(filepath.Join(opt, n, v, "BUILD-INFO"), []byte("origin   blfs:"+n+"\nref      "+v+"\n"), 0o644)
		e.run("opt", "switch", n, v)
	}
	book := &blfs.Book{Release: "13.1", Kind: "blfs", Parser: blfs.ParserVersion, Pkgs: map[string]*blfs.Package{
		"old":   {ID: "old", Version: "1.2"},
		"ahead": {ID: "ahead", Version: "4.22.4"},
	}}
	os.MkdirAll(filepath.Join(e.Root, "cache", "blfs"), 0o755)
	book.Save(filepath.Join(e.Root, "cache", "blfs", "index.gob.gz"))
	out := e.run("upgrade", "--no-native", "--offline")
	mustContain(t, out, "old (/opt build from BLFS): 1.0 → 1.2")
	mustLack(t, out, "ahead (/opt build")
}
