package build

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUserOverridePath(t *testing.T) {
	for key, want := range map[string]string{
		"github:owner/repo":                 "builds/github/owner/repo.toml",
		"codeberg:a/b.c":                    "builds/codeberg/a/b.c.toml",
		"git:https://example.org/x/y.git":   "builds/git/example.org/x/y.toml",
		"git:https://u@example.org/y":       "builds/git/example.org/y.toml",
		"git:git@example.org:team/tool.git": "builds/git/example.org/team/tool.toml",
		"git:https://h/../../etc/passwd":    "builds/git/h/etc/passwd.toml",
		"dir:/home/me/src/proj/":            "builds/dir/proj.toml",
	} {
		if got := UserOverridePath("/cfg", key); got != "/cfg/"+want {
			t.Errorf("%s: %s, want /cfg/%s", key, got, want)
		}
	}
}

func TestOverride(t *testing.T) {
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	os.MkdirAll(filepath.Join(tree, "sub"), 0o755)
	os.WriteFile(filepath.Join(tree, "sub", "meson.build"), []byte("project('x')\ndependency('zlib')\n"), 0o644)
	os.WriteFile(filepath.Join(tree, "sub", "CMakeLists.txt"), []byte("project(x)\n"), 0o644)
	os.WriteFile(filepath.Join(tree, TreeOverrideFile), []byte(`
subdir = "sub"
deps = ["from-tree"]
pre = "echo tree-pre"
[env]
A = "tree"
B = "tree"
`), 0o644)
	user := filepath.Join(dir, "user.toml")
	os.WriteFile(user, []byte(`
system = "cmake"  # not meson, which comes first
tools = ["perl"]
pkgconfig = ["x11"]
post = '''
install -m644 extra "$DESTDIR$PREFIX/share/extra"
'''
[distro-deps]
deb = ["libfoo-dev"]
alpine = ["foo-dev"]
[env]
B = "user"
`), 0o644)
	o, err := LoadOverride(filepath.Join(tree, TreeOverrideFile), user, filepath.Join(dir, "missing.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Files) != 2 {
		t.Errorf("files: %v", o.Files)
	}
	p, err := o.Plan(tree)
	if err != nil {
		t.Fatal(err)
	}
	if p.System != "cmake" || !strings.HasPrefix(p.Steps, "echo tree-pre\ncmake -S .") ||
		!strings.HasSuffix(p.Steps, "\ninstall -m644 extra \"$DESTDIR$PREFIX/share/extra\"\n") {
		t.Errorf("plan: %s\n%s", p.System, p.Steps)
	}
	if !strings.Contains(strings.Join(p.Tools, " "), "perl") || strings.Join(p.PkgConfig, " ") != "x11 zlib" {
		t.Errorf("tools %v pkgconfig %v", p.Tools, p.PkgConfig)
	}
	if got := strings.Join(o.DepsFor("apk", "alpine"), " "); got != "foo-dev from-tree" {
		t.Errorf("apk deps: %s", got)
	}
	if got := strings.Join(o.DepsFor("deb", "debian"), " "); got != "from-tree libfoo-dev" {
		t.Errorf("deb deps: %s", got)
	}
	if got := strings.Join(o.Environ(), " "); got != "A=tree B=user" {
		t.Errorf("env: %s", got)
	}

	// custom steps for a tree nothing detects
	bare := filepath.Join(dir, "bare")
	os.MkdirAll(bare, 0o755)
	if _, err := (&Override{}).Plan(bare); err == nil {
		t.Error("a bare tree was detected")
	}
	p, err = (&Override{Steps: "./build.sh"}).Plan(bare)
	if err != nil || p.System != "custom" || p.Steps != "./build.sh" {
		t.Errorf("custom: %+v %v", p, err)
	}

	for _, bad := range []string{`subdir = "../x"`, `subdir = "/etc"`, `nope = 1`, `deps = "x"`, "[env]\n\"A B\" = \"x\"", "[other]\nx = 1", `system = 1`} {
		if err := (&Override{DistroDeps: map[string][]string{}, Env: map[string]string{}}).merge(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if _, err := DetectAs(tree, "scons"); err == nil {
		t.Error("an unknown system was accepted")
	}
}
