package e2e

import (
	"os"
	"path/filepath"
	"testing"
)

// TestRemoveHostPackages: lpm remove reaches /opt through the host packages
// hook (hostcmd): opt:NAME anywhere, a bare name on Linux From Scratch only;
// an unknown opt: name is an error, and a package nothing built cannot be held.
func TestRemoveHostPackages(t *testing.T) {
	e := newEnv(t, "LPM_NATIVE=none")
	opt := filepath.Join(e.Root, "optroot", "opt")
	for _, n := range []string{"foo", "bar"} {
		os.MkdirAll(filepath.Join(opt, n, "1.0", "bin"), 0o755)
		os.WriteFile(filepath.Join(opt, n, "1.0", "bin", n), []byte("#!/bin/sh\n"), 0o755)
		e.run("opt", "switch", n, "1.0")
	}
	link := filepath.Join(e.Root, "optroot", "usr", "local", "bin", "foo")
	if _, err := os.Lstat(link); err != nil {
		t.Fatal(err)
	}
	if out, err := e.try("remove", "opt:nothing", "-y"); err == nil {
		t.Fatalf("removed opt:nothing:\n%s", out)
	} else {
		mustContain(t, out, "opt:nothing is not installed")
	}
	if out, err := e.try("hold", "opt:foo"); err == nil {
		t.Fatalf("held a package nothing built:\n%s", out)
	} else {
		mustContain(t, out, "was not built by lpm")
	}
	// not LFS: a bare name is not an /opt package
	e.try("remove", "bar", "-y")
	if _, err := os.Stat(filepath.Join(opt, "bar")); err != nil {
		t.Fatal("a bare name removed an /opt package on a host that is not LFS")
	}
	out := e.run("remove", "opt:foo", "-y")
	mustContain(t, out, filepath.Join(opt, "foo"))
	if _, err := os.Stat(filepath.Join(opt, "foo")); err == nil {
		t.Fatal("/opt/foo is still there")
	}
	if _, err := os.Lstat(link); err == nil {
		t.Fatal("its link is still there")
	}
	// LFS: bare names are /opt packages
	osr := filepath.Join(e.Root, "os-release")
	os.WriteFile(osr, []byte("ID=lfs\nNAME=\"Linux From Scratch\"\nVERSION_ID=13.1\n"), 0o644)
	e.vars = append(e.vars, "LPM_OS_RELEASE="+osr, "LPM_NATIVE=lfs")
	e.run("remove", "bar", "-y")
	if _, err := os.Stat(filepath.Join(opt, "bar")); err == nil {
		t.Fatal("/opt/bar is still there")
	}
}

// TestSourceHostsDispatch: on a host that is not LFS, recipe: and gentoo:
// build specs reach their source host (hostcmd registers them with cli):
// the errors are the recipe's and Gentoo's own, not an unknown forge.
func TestSourceHostsDispatch(t *testing.T) {
	e := newEnv(t, "LPM_NATIVE=none")
	out, _ := e.try("build", "recipe:nosuch")
	mustContain(t, out, "no recipe nosuch (looked in")
	out, _ = e.try("build", "gentoo:app-misc/nosuch", "--offline")
	mustContain(t, out, "no Gentoo repository yet and offline")
}
