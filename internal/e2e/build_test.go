package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestBuildOverride builds a project no detection recognises, through its
// .lpm-build.toml and the user's override file, in a store whose only
// package is a static busybox.
func TestBuildOverride(t *testing.T) {
	r := busyboxRepo(t)
	e := setup(t, r)
	e.run("update", "fix")

	proj := filepath.Join(t.TempDir(), "proj")
	os.MkdirAll(filepath.Join(proj, "src"), 0o755)
	os.WriteFile(filepath.Join(proj, "src", "greeting"), []byte("hi from proj\n"), 0o644)
	os.WriteFile(filepath.Join(proj, ".lpm-build.toml"), []byte(`
subdir = "src"
[distro-deps]
alpine = ["busybox"]
[env]
WHO = "tree"
`), 0o644)
	user := filepath.Join(e.Root, "etc", "builds", "dir", "proj.toml")
	// no build system and no steps yet: the error names the user's file
	out, err := e.try("build", proj, "--in", "fix", "-n")
	if err == nil {
		t.Fatal("built a tree without a build system or steps")
	}
	mustContain(t, out, user)
	if err := os.MkdirAll(filepath.Dir(user), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(user, []byte(`
steps = """
mkdir -p "$DESTDIR$PREFIX/bin" "$DESTDIR$PREFIX/share/proj"
printf '#!/bin/sh\necho "built by %s"\n' "$WHO" > "$DESTDIR$PREFIX/bin/proj"
chmod 755 "$DESTDIR$PREFIX/bin/proj"
"""
post = 'cp greeting "$DESTDIR$PREFIX/share/proj/"'
[env]
WHO = "user"
`), 0o644)
	out = e.run("build", proj, "--in", "fix", "-y")
	mustContain(t, out, "override")
	mustContain(t, out, "custom")
	mustContain(t, e.run("list", "fix", "--all"), "busybox") // from [distro-deps]
	root := filepath.Join(e.Root, "data", "stores", "fix", "root")
	got, err := os.ReadFile(filepath.Join(root, "usr/local/bin/proj"))
	if err != nil {
		t.Fatalf("not installed: %v\n%s", err, out)
	}
	mustContain(t, string(got), "built by user")
	if g, _ := os.ReadFile(filepath.Join(root, "usr/local/share/proj/greeting")); string(g) != "hi from proj\n" {
		t.Errorf("post step: %q", g)
	}
}

// busyboxRepo is a fixture repository whose only package is a static busybox
// (enough of a toolchain for shell build steps); it skips the test without a
// sandbox or a static busybox.
func busyboxRepo(t *testing.T) *apkRepo {
	t.Helper()
	sandbox := exec.Command("bwrap", "--ro-bind", "/", "/", "true").Run() == nil
	if _, err := exec.LookPath("proot"); err == nil {
		sandbox = true
	}
	if !sandbox {
		t.Skip("builds need a working bubblewrap or proot")
	}
	bb, err := exec.LookPath("busybox")
	if err != nil {
		t.Skip("needs a static busybox for the build store")
	}
	if out, err := exec.Command("file", "-L", bb).Output(); err != nil || !strings.Contains(string(out), "statically linked") {
		t.Skip("busybox is not static")
	}
	body, err := os.ReadFile(bb)
	if err != nil {
		t.Fatal(err)
	}
	files := []file{{Name: "bin/"}, {Name: "bin/busybox", Body: body, Mode: 0o755}}
	for _, app := range []string{"sh", "mkdir", "cat", "chmod", "cp", "echo", "printf"} {
		files = append(files, file{Name: "bin/" + app, Link: "busybox"})
	}
	r := newAPKRepo(t, apkArch())
	r.Publish(apkPkg{Name: "busybox", Version: "1.0-r0", Files: files})
	return r
}

// TestBuildOverrideTemplate: --override creates the user's file from a
// template that parses as an empty override; without a terminal it prints
// the path instead of opening an editor.
func TestBuildOverrideTemplate(t *testing.T) {
	e := newEnv(t)
	out := e.run("build", "github:someone/tool", "--override")
	want := filepath.Join(e.Root, "etc", "builds", "github", "someone", "tool.toml")
	mustContain(t, out, want)
	body, err := os.ReadFile(want)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, string(body), "# lpm build override for github:someone/tool")
	// all commented out: a dry-run build reads it without complaint
	os.WriteFile(want, append(body, []byte("tools = [\"perl\"]\n")...), 0o644)
	again := e.run("build", "github:someone/tool", "--override")
	mustLack(t, again, "created") // kept, not overwritten
	if b, _ := os.ReadFile(want); !strings.HasSuffix(string(b), "tools = [\"perl\"]\n") {
		t.Error("the existing file was replaced")
	}
}
