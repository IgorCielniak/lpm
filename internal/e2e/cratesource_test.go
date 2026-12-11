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
