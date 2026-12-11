package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestRecipeTracksUpstream: a git recipe with upstream + track, built from a
// bare mirror on a faked LFS host into a private /opt. lpm upgrade reports a
// newer upstream commit; lpm upgrade --builds fetches it into the mirror,
// points the recipe at it and installs it as the new current version, keeping
// the old one. upgrade = "manual" recipes are built only when named, and a
// failed build puts the recipe back.
func TestRecipeTracksUpstream(t *testing.T) {
	for _, tool := range []string{"git", "cc", "make", "pkg-config"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("needs %s", tool)
		}
	}
	e := newEnv(t)
	osr := filepath.Join(e.Root, "os-release")
	os.WriteFile(osr, []byte("ID=lfs\nNAME=\"Linux From Scratch\"\n"), 0o644)
	sys := filepath.Join(e.Root, "sys")
	e.vars = append(e.vars, "LPM_OS_RELEASE="+osr, "LPM_NATIVE=lfs", "LPM_OPT_ROOT="+sys, "LPM_BUILD_ROOT="+filepath.Join(e.Root, "build"), "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.org", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.org")

	git := func(dir string, args ...string) string {
		t.Helper()
		out, err := e.exec("git", append([]string{"-C", dir}, args...)...)
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(out)
	}
	up := filepath.Join(e.Root, "upstream")
	os.MkdirAll(up, 0o755)
	git(up, "init", "-q", "-b", "master")
	commit := func(msg string, files ...string) string {
		t.Helper()
		os.WriteFile(filepath.Join(up, "msg"), []byte(msg+"\n"), 0o644)
		for _, f := range files {
			os.WriteFile(filepath.Join(up, f), []byte("x\n"), 0o644)
		}
		git(up, "add", "-A")
		git(up, "commit", "-q", "-m", msg)
		return git(up, "rev-parse", "HEAD")
	}
	c1 := commit("one")
	mirror := filepath.Join(e.Root, "sources", "tool.git")
	if out, err := e.exec("git", "clone", "-q", "--bare", up, mirror); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}

	rdir := filepath.Join(e.Root, "etc", "recipes", "tool")
	os.MkdirAll(rdir, 0o755)
	recipeFile := filepath.Join(rdir, "recipe.toml")
	writeRecipe := func(extra string) {
		os.WriteFile(recipeFile, []byte(`# test recipe
version = "1.0-`+c1[:8]+`"
git = "`+mirror+`"
commit = "`+c1+`"
upstream = "`+up+`"
track = "master"
`+extra), 0o644)
	}
	writeRecipe("")
	os.WriteFile(filepath.Join(rdir, "build.toml"), []byte(`steps = """
test ! -e broken
mkdir -p $DESTDIR$PREFIX/share/tool $DESTDIR$PREFIX/bin
cp msg $DESTDIR$PREFIX/share/tool/msg
printf '#!/bin/sh\ncat %s/share/tool/msg\n' "$PREFIX" > $DESTDIR$PREFIX/bin/tool
chmod 755 $DESTDIR$PREFIX/bin/tool
"""
`), 0o644)
	current := func() string {
		t.Helper()
		l, err := os.Readlink(filepath.Join(sys, "opt", "tool", "current"))
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	msg := func() string {
		b, _ := os.ReadFile(filepath.Join(sys, "opt", "tool", "current", "share", "tool", "msg"))
		return strings.TrimSpace(string(b))
	}
	recipeText := func() string { b, _ := os.ReadFile(recipeFile); return string(b) }

	e.run("build", "--native", "recipe:tool", "-y")
	if current() != "1.0-"+c1[:8] || msg() != "one" {
		t.Fatalf("first build: current %s, msg %q", current(), msg())
	}

	// nothing new upstream: nothing to report
	out := e.run("upgrade", "--no-native")
	mustLack(t, out, "follows master")

	// a new upstream commit is reported, nothing changes
	c2 := commit("two")
	out = e.run("upgrade", "--no-native")
	mustContain(t, out, "tool (/opt build from a recipe, follows master): "+c1[:8]+" → "+c2[:8])
	if current() != "1.0-"+c1[:8] || !strings.Contains(recipeText(), c1) {
		t.Fatal("a report changed something")
	}

	// --builds fetches, rewrites the recipe, builds, switches; the old version stays
	out = e.run("upgrade", "--no-native", "--builds", "-y")
	mustContain(t, out, "1 new commits")
	if current() != "1.0-"+c2[:8] || msg() != "two" {
		t.Fatalf("after upgrade: current %s, msg %q\n%s", current(), msg(), out)
	}
	if rt := recipeText(); !strings.Contains(rt, `commit = "`+c2+`"`) || !strings.Contains(rt, `version = "1.0-`+c2[:8]+`"`) || !strings.HasPrefix(rt, "# test recipe") {
		t.Fatalf("recipe after upgrade:\n%s", rt)
	}
	if _, err := os.Stat(filepath.Join(sys, "opt", "tool", "1.0-"+c1[:8])); err != nil {
		t.Fatal("the previous version is gone")
	}
	if git(mirror, "rev-parse", "refs/heads/master") != c2 {
		t.Fatal("the mirror was not updated")
	}

	// upgrade = "manual": reported by --builds, built only when named
	writeRecipe("upgrade = \"manual\"\n")
	if err := os.WriteFile(recipeFile, []byte(strings.NewReplacer(c1[:8]+`"`, c2[:8]+`"`, `"`+c1+`"`, `"`+c2+`"`).Replace(recipeText())), 0o644); err != nil {
		t.Fatal(err)
	}
	c3 := commit("three")
	out = e.run("upgrade", "--no-native", "--builds", "-y")
	mustContain(t, out, "rebuilt only when named")
	if current() != "1.0-"+c2[:8] {
		t.Fatal("a manual recipe was built without being named")
	}
	e.run("upgrade", "--no-native", "--builds", "-y", "tool")
	if current() != "1.0-"+c3[:8] || msg() != "three" {
		t.Fatalf("named manual upgrade: current %s", current())
	}

	// a failing build leaves the installed version and puts the recipe back
	commit("four", "broken")
	out, _ = e.try("upgrade", "--no-native", "--builds", "-y", "tool")
	if current() != "1.0-"+c3[:8] || !strings.Contains(recipeText(), `commit = "`+c3+`"`) {
		t.Fatalf("failed build: current %s\n%s\n%s", current(), recipeText(), out)
	}
	mustContain(t, out, "points at 1.0-"+c3[:8])
}

// TestRecipeLib64Refused: libraries staged into lib64 would never be linked
// into /usr/local/lib, so the build stops before installing anything.
func TestRecipeLib64Refused(t *testing.T) {
	for _, tool := range []string{"cc", "make", "pkg-config"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("needs %s", tool)
		}
	}
	e := newEnv(t)
	sys := filepath.Join(e.Root, "sys")
	e.vars = append(e.vars, "LPM_NATIVE=lfs", "LPM_OPT_ROOT="+sys, "LPM_BUILD_ROOT="+filepath.Join(e.Root, "build"))
	src := filepath.Join(e.Root, "sources", "lib.tar.gz")
	os.MkdirAll(filepath.Join(e.Root, "tree", "lib-1"), 0o755)
	os.WriteFile(filepath.Join(e.Root, "tree", "lib-1", "README"), []byte("x\n"), 0o644)
	// a build file of a toolchain that is not installed: explicit steps
	// without a system must not require it
	os.WriteFile(filepath.Join(e.Root, "tree", "lib-1", "build.zig"), []byte("// not used\n"), 0o644)
	os.MkdirAll(filepath.Dir(src), 0o755)
	if out, err := e.exec("tar", "-czf", src, "-C", filepath.Join(e.Root, "tree"), "lib-1"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	sum, _ := e.exec("sha256sum", src)
	rdir := filepath.Join(e.Root, "etc", "recipes", "lib")
	os.MkdirAll(rdir, 0o755)
	os.WriteFile(filepath.Join(rdir, "recipe.toml"), []byte(`version = "1"
source = "https://example.org/lib.tar.gz"
sha256 = "`+strings.Fields(sum)[0]+`"
cache = "`+src+`"
`), 0o644)
	os.WriteFile(filepath.Join(rdir, "build.toml"), []byte(`steps = """
mkdir -p $DESTDIR$PREFIX/lib64
echo x > $DESTDIR$PREFIX/lib64/libx.so.1
"""
`), 0o644)
	out, err := e.try("build", "--native", "recipe:lib", "-y")
	if err == nil {
		t.Fatalf("a lib64 install was accepted:\n%s", out)
	}
	mustLack(t, out, "missing build tools")
	mustContain(t, out, "optlink does not link")
	if _, err := os.Stat(filepath.Join(sys, "opt", "lib")); err == nil {
		t.Fatal("something was installed into /opt")
	}
}
