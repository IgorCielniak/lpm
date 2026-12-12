package cli

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/IgorCielniak/lpm/internal/build"
	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/forge"
	"github.com/IgorCielniak/lpm/internal/native"
	"github.com/IgorCielniak/lpm/internal/pkg"
	"github.com/IgorCielniak/lpm/internal/store"
)

func TestMatchHostSource(t *testing.T) {
	src := func(name, flavor, suite string, on bool) *config.Source {
		return &config.Source{Name: name, Backend: "deb", Flavor: flavor, Suite: suite, Enabled: on}
	}
	srcs := []*config.Source{
		src("debian", "debian", "trixie", true),
		src("ubuntu-old", "ubuntu", "noble", true),
		src("ubuntu", "ubuntu", "resolute", false),
		src("ubuntu-upd", "ubuntu", "resolute-updates", true),
		src("alpine", "alpine", "latest-stable", true),
	}
	ubuntu := native.OSRelease{ID: "ubuntu", VersionID: "26.04", Codename: "resolute"}
	if s := matchHostSource(srcs, ubuntu); s == nil || s.Name != "ubuntu-upd" {
		t.Errorf("ubuntu 26.04: got %v, want the enabled resolute pocket", s)
	}
	// only a disabled match: returned, so the caller can say how to enable it
	if s := matchHostSource(srcs[:3], ubuntu); s == nil || s.Name != "ubuntu" || s.Enabled {
		t.Errorf("disabled match: got %v", s)
	}
	if s := matchHostSource(srcs, native.OSRelease{ID: "debian", Codename: "trixie", VersionID: "13"}); s == nil || s.Name != "debian" {
		t.Errorf("debian: got %v", s)
	}
	// a different release of the same distribution never matches
	if s := matchHostSource(srcs, native.OSRelease{ID: "ubuntu", Codename: "plucky", VersionID: "25.04"}); s != nil {
		t.Errorf("plucky matched %s", s.Name)
	}
	if s := matchHostSource(srcs, native.OSRelease{}); s != nil {
		t.Errorf("empty os-release matched %s", s.Name)
	}
	// suite given as VERSION_ID; prefix must stop at a dash ("26.0" ≠ "26.04")
	v := []*config.Source{src("x", "fedoraish", "26.04", true)}
	if matchHostSource(v, native.OSRelease{ID: "fedoraish", VersionID: "26.04"}) == nil {
		t.Error("VERSION_ID suite did not match")
	}
	if matchHostSource(v, native.OSRelease{ID: "fedoraish", VersionID: "26.0"}) != nil {
		t.Error("26.0 matched suite 26.04")
	}
}

func TestOSReleaseCodename(t *testing.T) {
	p := filepath.Join(t.TempDir(), "os-release")
	os.WriteFile(p, []byte("ID=ubuntu\nVERSION_ID=\"26.04\"\nUBUNTU_CODENAME=resolute\n"), 0o644)
	if r := native.ReadOSReleaseFile(p); r.Codename != "resolute" || r.ID != "ubuntu" {
		t.Errorf("%+v", r)
	}
	os.WriteFile(p, []byte("ID=debian\nVERSION_CODENAME=trixie\nUBUNTU_CODENAME=nope\n"), 0o644)
	if r := native.ReadOSReleaseFile(p); r.Codename != "trixie" {
		t.Errorf("VERSION_CODENAME should win: %+v", r)
	}
}

func TestNativePackageName(t *testing.T) {
	r, _ := forge.Parse("codeberg:fairyglade/ly")
	if n, err := NativePackageName(r, &build.Override{}); err != nil || n != "ly" {
		t.Errorf("got %q %v", n, err)
	}
	r, _ = forge.Parse("github:someone/My_Tool")
	if n, _ := NativePackageName(r, nil); n != "my-tool" {
		t.Errorf("got %q", n)
	}
	if n, _ := NativePackageName(r, &build.Override{Package: "mytool"}); n != "mytool" {
		t.Errorf("override package: got %q", n)
	}
	if _, err := NativePackageName(r, &build.Override{Package: "Bad Name"}); err == nil {
		t.Error("accepted an invalid override package name")
	}
}

func TestForgeHomepage(t *testing.T) {
	r, _ := forge.Parse("codeberg:fairyglade/ly")
	if h := forgeHomepage(r); h != "https://codeberg.org/fairyglade/ly" {
		t.Errorf("%q", h)
	}
	if h := forgeHomepage(&forge.Ref{Host: "dir", URL: "/x"}); h != "" {
		t.Errorf("dir homepage %q", h)
	}
}

// TestElfNeeds copies a dynamically linked host program into a tree and
// checks that its libraries are found, minus one the tree ships itself.
func TestElfNeeds(t *testing.T) {
	var prog string
	for _, p := range []string{"/bin/ls", "/usr/bin/ls", "/bin/sh"} {
		if b, err := os.ReadFile(p); err == nil && len(b) > 4 && string(b[1:4]) == "ELF" {
			prog = p
			break
		}
	}
	if prog == "" {
		t.Skip("no dynamically linked ELF program to copy")
	}
	dir := t.TempDir()
	b, _ := os.ReadFile(prog)
	os.MkdirAll(filepath.Join(dir, "usr/bin"), 0o755)
	os.WriteFile(filepath.Join(dir, "usr/bin/prog"), b, 0o755)
	os.WriteFile(filepath.Join(dir, "usr/bin/script"), []byte("#!/bin/sh\n"), 0o755)
	needed, err := elfNeeds(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(needed) == 0 {
		t.Skip(prog + " is statically linked")
	}
	if !slices.Contains(needed, "libc.so.6") && !slices.Contains(needed, "libc.musl-x86_64.so.1") {
		t.Logf("needs %v (no libc?)", needed)
	}
	// ship the first library in the tree: it is no longer needed from outside
	own := needed[0]
	os.MkdirAll(filepath.Join(dir, "usr/lib"), 0o755)
	os.WriteFile(filepath.Join(dir, "usr/lib", own), []byte("x"), 0o644)
	again, _ := elfNeeds(dir)
	if slices.Contains(again, own) {
		t.Errorf("%s is shipped by the tree but still needed: %v", own, again)
	}
}

// TestNativeDepends maps the libraries a built program links against to the
// build store's packages (the host's package names).
func TestNativeDepends(t *testing.T) {
	var prog string
	for _, p := range []string{"/bin/ls", "/usr/bin/ls"} {
		if b, err := os.ReadFile(p); err == nil && len(b) > 4 && string(b[1:4]) == "ELF" {
			prog = p
			break
		}
	}
	if prog == "" {
		t.Skip("no ls to copy")
	}
	stage := t.TempDir()
	b, _ := os.ReadFile(prog)
	os.MkdirAll(filepath.Join(stage, "usr/bin"), 0o755)
	os.WriteFile(filepath.Join(stage, "usr/bin/prog"), b, 0o755)
	needed, _ := elfNeeds(stage)
	if !slices.Contains(needed, "libc.so.6") {
		t.Skipf("%s does not link glibc (%v)", prog, needed)
	}
	inst := func(name string, files ...string) *store.Installed {
		return &store.Installed{Pkg: &pkg.Package{Name: name}, Files: files}
	}
	st := &store.Store{Dir: t.TempDir(), State: &store.State{Packages: map[string]*store.Installed{
		"libc6":     inst("libc6", "usr/lib/x86_64-linux-gnu/libc.so.6", "usr/share/doc/libc6/copyright"),
		"libc6-dev": inst("libc6-dev", "usr/include/stdio.h"),
		"decoy":     inst("decoy", "usr/share/decoy/libc.so.6.txt"),
	}}}
	deps, unresolved, err := nativeDepends(st, stage, []string{"xauth", " "})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(deps, "libc6") || !slices.Contains(deps, "xauth") || slices.Contains(deps, "decoy") || slices.Contains(deps, "") {
		t.Errorf("deps %v", deps)
	}
	if slices.Contains(unresolved, "libc.so.6") {
		t.Errorf("libc.so.6 unresolved: %v", unresolved)
	}
	for _, so := range needed {
		if so != "libc.so.6" && !slices.Contains(unresolved, so) {
			t.Errorf("%s should be unresolved: %v", so, unresolved)
		}
	}
}

// TestReadableCopy: a package under a private directory is handed to apt as
// a world-readable copy that cleanup removes; a readable one is used as is.
func TestReadableCopy(t *testing.T) {
	base, err := os.MkdirTemp("/tmp", "lpm-test-")
	if err != nil {
		t.Skip("no /tmp")
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	os.Chmod(base, 0o755)
	t.Setenv("TMPDIR", base)
	if !worldReadable(base) {
		t.Skip("the temporary directory is not reachable by other users here")
	}
	priv := filepath.Join(base, "home")
	os.MkdirAll(priv, 0o750)
	deb := filepath.Join(priv, "x_1_amd64.deb")
	os.WriteFile(deb, []byte("pkg"), 0o600)
	if worldReadable(deb) {
		t.Fatal("a 0600 file under a 0750 directory counted as world-readable")
	}
	p, cleanup, err := readableCopy(deb)
	if err != nil {
		t.Fatal(err)
	}
	if p == deb || !worldReadable(p) || filepath.Base(p) != "x_1_amd64.deb" {
		t.Fatalf("copy %s (readable %v)", p, worldReadable(p))
	}
	if b, _ := os.ReadFile(p); string(b) != "pkg" {
		t.Errorf("copy holds %q", b)
	}
	cleanup()
	if _, err := os.Stat(filepath.Dir(p)); !os.IsNotExist(err) {
		t.Errorf("cleanup left %s", filepath.Dir(p))
	}

	pub := filepath.Join(base, "pub")
	os.MkdirAll(pub, 0o755)
	deb2 := filepath.Join(pub, "y.deb")
	os.WriteFile(deb2, []byte("pkg"), 0o644)
	if p, cleanup, _ := readableCopy(deb2); p != deb2 {
		t.Errorf("readable package copied to %s", p)
	} else {
		cleanup()
	}
	if _, err := os.Stat(deb2); err != nil {
		t.Error("cleanup removed the original package")
	}
}
