package e2e

import (
	"os"
	"path/filepath"
	"testing"
)

// TestDoctorHooks: lpm doctor shows what the command packages add through
// cli.RegisterDoctorCheck: /opt on a Linux From Scratch host (lfscmd) and the
// running kernel's features (kernelcmd); /opt only on LFS.
func TestDoctorHooks(t *testing.T) {
	e := newEnv(t, "LPM_NATIVE=none") // not an LFS host, whatever runs the tests
	opt := filepath.Join(e.Root, "optroot")
	os.MkdirAll(filepath.Join(opt, "opt", "foo", "1.0", "bin"), 0o755)
	os.WriteFile(filepath.Join(opt, "opt", "foo", "1.0", "bin", "foo"), []byte("#!/bin/sh\n"), 0o755)
	e.run("opt", "switch", "foo", "1.0")
	out, _ := e.try("doctor")
	mustContain(t, out, "kernel ")
	mustLack(t, out, "/opt layout")

	osr := filepath.Join(e.Root, "os-release")
	os.WriteFile(osr, []byte("ID=lfs\nNAME=\"Linux From Scratch\"\nVERSION_ID=13.1\n"), 0o644)
	e.vars = append(e.vars, "LPM_OS_RELEASE="+osr, "LPM_NATIVE=lfs") // the later value wins
	out, _ = e.try("doctor")
	mustContain(t, out, "Linux From Scratch: no distribution package manager")
	mustContain(t, out, "/opt layout: 1 packages, 0 scripts, links consistent")
	mustContain(t, out, "kernel ")
}
