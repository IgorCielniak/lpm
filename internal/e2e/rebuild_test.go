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

// TestRebuildSameVersion: on LFS an installed version is not built again
// unless --rebuild is given; then the new tree replaces the old one. For the
// current version the links follow (a file the new build adds is linked, a
// link to a file it no longer has is removed); a version that is not current
// is replaced without touching current. No temporary directories stay behind.
func TestRebuildSameVersion(t *testing.T) {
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

	// a source archive (its contents do not matter, the steps write the files)
	srcDir := filepath.Join(e.Root, "src", "tool-1")
	os.MkdirAll(srcDir, 0o755)
	os.WriteFile(filepath.Join(srcDir, "README"), []byte("tool\n"), 0o644)
	archive := filepath.Join(e.Root, "tool-1.tar.gz")
	if out, err := e.exec("tar", "-C", filepath.Dir(srcDir), "-czf", archive, "tool-1"); err != nil {
		t.Fatalf("tar: %v\n%s", err, out)
	}
	b, _ := os.ReadFile(archive)
	sum := sha256.Sum256(b)

	rdir := filepath.Join(e.Root, "etc", "recipes", "tool")
	os.MkdirAll(rdir, 0o755)
	writeRecipe := func(version string) {
		os.WriteFile(filepath.Join(rdir, "recipe.toml"), []byte(`version = "`+version+`"
source = "https://example.org/tool-1.tar.gz"
sha256 = "`+hex.EncodeToString(sum[:])+`"
cache = "`+archive+`"
`), 0o644)
	}
	// steps: bin/tool prints msg; bin/EXTRA is an additional program
	writeSteps := func(msg, extra string) {
		os.WriteFile(filepath.Join(rdir, "build.toml"), []byte(`steps = """
mkdir -p $DESTDIR$PREFIX/bin
printf '#!/bin/sh\necho `+msg+`\n' > $DESTDIR$PREFIX/bin/tool
printf '#!/bin/sh\necho extra\n' > $DESTDIR$PREFIX/bin/`+extra+`
chmod 755 $DESTDIR$PREFIX/bin/*
"""
`), 0o644)
	}
	opt := filepath.Join(sys, "opt", "tool")
	bin := filepath.Join(sys, "usr", "local", "bin")
	toolSays := func() string {
		t.Helper()
		out, err := e.exec(filepath.Join(bin, "tool"))
		if err != nil {
			t.Fatalf("running tool: %v\n%s", err, out)
		}
		return strings.TrimSpace(out)
	}
	exists := func(p string) bool { _, err := os.Lstat(p); return err == nil }
	current := func() string { l, _ := os.Readlink(filepath.Join(opt, "current")); return l }
	noLeftovers := func() {
		t.Helper()
		ents, _ := os.ReadDir(opt)
		for _, en := range ents {
			if strings.Contains(en.Name(), ".lpm-") {
				t.Fatalf("leftover %s in %s", en.Name(), opt)
			}
		}
	}

	writeRecipe("1.0")
	writeSteps("one", "oldtool")
	e.run("build", "--native", "recipe:tool", "-y")
	if toolSays() != "one" || !exists(filepath.Join(bin, "oldtool")) {
		t.Fatalf("first build: tool says %q, oldtool linked: %v", toolSays(), exists(filepath.Join(bin, "oldtool")))
	}

	// same version again: refused, pointing at --rebuild
	writeSteps("two", "newtool")
	out, err := e.try("build", "--native", "recipe:tool", "-y")
	if err == nil {
		t.Fatalf("building an installed version again succeeded:\n%s", out)
	}
	mustContain(t, out, "--rebuild")
	if toolSays() != "one" {
		t.Fatalf("refused build changed the install: tool says %q", toolSays())
	}

	// --rebuild of the current version: new tree, links follow
	out = e.run("build", "--native", "recipe:tool", "-y", "--rebuild")
	if toolSays() != "two" {
		t.Fatalf("after --rebuild tool says %q:\n%s", toolSays(), out)
	}
	if !exists(filepath.Join(bin, "newtool")) || exists(filepath.Join(bin, "oldtool")) {
		t.Fatalf("after --rebuild: newtool linked %v, oldtool still linked %v:\n%s",
			exists(filepath.Join(bin, "newtool")), exists(filepath.Join(bin, "oldtool")), out)
	}
	mustContain(t, out, "removed 1 link(s)")
	if current() != "1.0" {
		t.Fatalf("current is %q", current())
	}
	noLeftovers()
	if out := e.run("opt", "check"); !strings.Contains(out, "consistent") {
		t.Fatalf("opt check after --rebuild:\n%s", out)
	}

	// a version that is not current: replaced, current stays
	writeRecipe("2.0")
	writeSteps("three", "newtool")
	e.run("build", "--native", "recipe:tool", "-y")
	if current() != "2.0" || toolSays() != "three" {
		t.Fatalf("2.0: current %q, tool says %q", current(), toolSays())
	}
	writeRecipe("1.0")
	writeSteps("four", "newtool")
	out = e.run("build", "--native", "recipe:tool", "-y", "--rebuild")
	mustContain(t, out, "not the current version")
	if current() != "2.0" || toolSays() != "three" {
		t.Fatalf("rebuild of 1.0 changed current: %q, tool says %q", current(), toolSays())
	}
	b, _ = os.ReadFile(filepath.Join(opt, "1.0", "bin", "tool"))
	if !strings.Contains(string(b), "four") {
		t.Fatalf("1.0 was not replaced: %s", b)
	}
	noLeftovers()
}
