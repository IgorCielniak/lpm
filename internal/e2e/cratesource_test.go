package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestRecipeCrateSource: a recipe whose source is a crates.io package (.crate,
// a gzip-compressed tar) is unpacked like any tarball: the build steps find
// the crate's files (Cargo.toml) at the top of the tree.
func TestRecipeCrateSource(t *testing.T) {
	for _, tool := range []string{"tar", "cc", "make", "pkg-config"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("needs %s", tool)
		}
	}
	e := newEnv(t)
	osr := filepath.Join(e.Root, "os-release")
	os.WriteFile(osr, []byte("ID=lfs\nNAME=\"Linux From Scratch\"\n"), 0o644)
	sys := filepath.Join(e.Root, "sys")
	e.vars = append(e.vars, "LPM_OS_RELEASE="+osr, "LPM_NATIVE=lfs", "LPM_OPT_ROOT="+sys, "LPM_BUILD_ROOT="+filepath.Join(e.Root, "build"))

	src := filepath.Join(e.Root, "src", "tool-1.0.0")
	os.MkdirAll(filepath.Join(src, "src"), 0o755)
	os.WriteFile(filepath.Join(src, "Cargo.toml"), []byte("[package]\nname = \"tool\"\nversion = \"1.0.0\"\n"), 0o644)
	os.WriteFile(filepath.Join(src, "src", "main.rs"), []byte("fn main() {}\n"), 0o644)
	crate := filepath.Join(e.Root, "tool-1.0.0.crate")
	if out, err := e.exec("tar", "-C", filepath.Dir(src), "-czf", crate, "tool-1.0.0"); err != nil {
		t.Fatalf("tar: %v\n%s", err, out)
	}
	b, _ := os.ReadFile(crate)
	sum := sha256.Sum256(b)
	rdir := filepath.Join(e.Root, "etc", "recipes", "tool")
	os.MkdirAll(rdir, 0o755)
	os.WriteFile(filepath.Join(rdir, "recipe.toml"), []byte(`version = "1.0.0"
source = "https://static.crates.io/crates/tool/tool-1.0.0.crate"
sha256 = "`+hex.EncodeToString(sum[:])+`"
cache = "`+crate+`"
`), 0o644)
	// the steps fail unless the crate was unpacked with its files at the top
	os.WriteFile(filepath.Join(rdir, "build.toml"), []byte(`steps = """
test -f Cargo.toml
test -f src/main.rs
mkdir -p $DESTDIR$PREFIX/share/tool $DESTDIR$PREFIX/bin
cp Cargo.toml $DESTDIR$PREFIX/share/tool/
printf '#!/bin/sh\necho tool\n' > $DESTDIR$PREFIX/bin/tool
chmod 755 $DESTDIR$PREFIX/bin/tool
"""
`), 0o644)
	out := e.run("build", "--native", "recipe:tool", "-y")
	got, err := os.ReadFile(filepath.Join(sys, "opt", "tool", "1.0.0", "share", "tool", "Cargo.toml"))
	if err != nil || !strings.Contains(string(got), `name = "tool"`) {
		t.Fatalf("the .crate was not unpacked (%v):\n%s", err, out)
	}
}

// TestBuildEnvDataDirs: LFS builds see XDG_DATA_DIRS with /usr/local/share first,
// so tools find data other /opt packages link there (msgfmt and polkit's ITS rules).
func TestBuildEnvDataDirs(t *testing.T) {
	for _, tool := range []string{"tar", "cc", "make", "pkg-config"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("needs %s", tool)
		}
	}
	e := newEnv(t)
	osr := filepath.Join(e.Root, "os-release")
	os.WriteFile(osr, []byte("ID=lfs\nNAME=\"Linux From Scratch\"\n"), 0o644)
	sys := filepath.Join(e.Root, "sys")
	e.vars = append(e.vars, "LPM_OS_RELEASE="+osr, "LPM_NATIVE=lfs", "LPM_OPT_ROOT="+sys, "LPM_BUILD_ROOT="+filepath.Join(e.Root, "build"))
	src := filepath.Join(e.Root, "src", "env-1.0")
	os.MkdirAll(src, 0o755)
	os.WriteFile(filepath.Join(src, "README"), []byte("x\n"), 0o644)
	archive := filepath.Join(e.Root, "env-1.0.tar.gz")
	if out, err := e.exec("tar", "-C", filepath.Dir(src), "-czf", archive, "env-1.0"); err != nil {
		t.Fatalf("tar: %v\n%s", err, out)
	}
	b, _ := os.ReadFile(archive)
	sum := sha256.Sum256(b)
	rdir := filepath.Join(e.Root, "etc", "recipes", "env")
	os.MkdirAll(rdir, 0o755)
	os.WriteFile(filepath.Join(rdir, "recipe.toml"), []byte(`version = "1.0"
source = "https://example.org/env-1.0.tar.gz"
sha256 = "`+hex.EncodeToString(sum[:])+`"
cache = "`+archive+`"
`), 0o644)
	os.WriteFile(filepath.Join(rdir, "build.toml"), []byte(`steps = """
mkdir -p $DESTDIR$PREFIX/bin $DESTDIR$PREFIX/share/env
echo "$XDG_DATA_DIRS" > $DESTDIR$PREFIX/share/env/datadirs
echo "$PIP_IGNORE_INSTALLED" > $DESTDIR$PREFIX/share/env/pip
printf '#!/bin/sh\n' > $DESTDIR$PREFIX/bin/env-test
chmod 755 $DESTDIR$PREFIX/bin/env-test
"""
`), 0o644)
	out := e.run("build", "--native", "recipe:env", "-y")
	got, err := os.ReadFile(filepath.Join(sys, "opt", "env", "1.0", "share", "env", "datadirs"))
	if err != nil || !strings.HasPrefix(string(got), "/usr/local/share:/usr/share") {
		t.Fatalf("XDG_DATA_DIRS in the build: %q %v\n%s", got, err, out)
	}
	if pip, _ := os.ReadFile(filepath.Join(sys, "opt", "env", "1.0", "share", "env", "pip")); strings.TrimSpace(string(pip)) != "1" {
		t.Fatalf("PIP_IGNORE_INSTALLED in the build: %q", pip)
	}
}

// TestSystemdFilesLeftOut: on a system that does not run systemd, a build's
// systemd units and tmpfiles/sysusers snippets outside its prefix are left out
// (with a note) instead of stopping the install; with systemd they are strays.
func TestSystemdFilesLeftOut(t *testing.T) {
	for _, tool := range []string{"tar", "cc", "make", "pkg-config"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("needs %s", tool)
		}
	}
	e := newEnv(t)
	osr := filepath.Join(e.Root, "os-release")
	os.WriteFile(osr, []byte("ID=lfs\nNAME=\"Linux From Scratch\"\n"), 0o644)
	sys := filepath.Join(e.Root, "sys")
	e.vars = append(e.vars, "LPM_OS_RELEASE="+osr, "LPM_NATIVE=lfs", "LPM_OPT_ROOT="+sys, "LPM_BUILD_ROOT="+filepath.Join(e.Root, "build"))
	src := filepath.Join(e.Root, "src", "svc-1.0")
	os.MkdirAll(src, 0o755)
	os.WriteFile(filepath.Join(src, "README"), []byte("x\n"), 0o644)
	archive := filepath.Join(e.Root, "svc-1.0.tar.gz")
	if out, err := e.exec("tar", "-C", filepath.Dir(src), "-czf", archive, "svc-1.0"); err != nil {
		t.Fatalf("tar: %v\n%s", err, out)
	}
	b, _ := os.ReadFile(archive)
	sum := sha256.Sum256(b)
	rdir := filepath.Join(e.Root, "etc", "recipes", "svc")
	os.MkdirAll(rdir, 0o755)
	os.WriteFile(filepath.Join(rdir, "recipe.toml"), []byte(`version = "1.0"
source = "https://example.org/svc-1.0.tar.gz"
sha256 = "`+hex.EncodeToString(sum[:])+`"
cache = "`+archive+`"
`), 0o644)
	os.WriteFile(filepath.Join(rdir, "build.toml"), []byte(`steps = """
mkdir -p $DESTDIR$PREFIX/bin $DESTDIR/usr/lib/systemd/system $DESTDIR/usr/lib/tmpfiles.d
printf '#!/bin/sh\n' > $DESTDIR$PREFIX/bin/svc
chmod 755 $DESTDIR$PREFIX/bin/svc
echo unit > $DESTDIR/usr/lib/systemd/system/svc.service
echo d > $DESTDIR/usr/lib/tmpfiles.d/svc.conf
"""
`), 0o644)
	with := append(append([]string{}, e.vars...), "LPM_HOST_SYSTEMD=1")
	e.vars, with = with, e.vars
	out, err := e.try("build", "--native", "recipe:svc", "-y")
	e.vars, with = with, e.vars
	if err == nil || !strings.Contains(out, "outside") {
		t.Fatalf("with systemd the unit was not a stray:\n%s", out)
	}
	e.vars = append(e.vars, "LPM_HOST_SYSTEMD=0")
	out = e.run("build", "--native", "recipe:svc", "-y")
	mustContain(t, out, "left out 2 systemd-only file(s)")
	if _, err := os.Stat(filepath.Join(sys, "opt", "svc", "1.0", "bin", "svc")); err != nil {
		t.Fatalf("not installed: %v\n%s", err, out)
	}
}
