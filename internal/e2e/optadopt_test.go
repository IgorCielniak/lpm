package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestOptAdopt: lpm opt adopt records an /opt build made before lpm
// recorded builds, without building it: a BUILD-INFO in its current
// version with its recipe as the origin and the installed version as the
// ref, so lpm opt builds lists it and lpm upgrade offers a newer recipe
// version. Not without a recipe or --origin, not a script package, not
// twice; -n writes nothing; nothing else in /opt changes.
func TestOptAdopt(t *testing.T) {
	e := newEnv(t)
	sys := filepath.Join(e.Root, "sys")
	e.vars = append(e.vars, "LPM_OPT_ROOT="+sys)
	opt := filepath.Join(sys, "opt")
	for _, p := range []string{"foo/1.0", "foo/2.0", "bar/3.0", "baz/1.1"} {
		d := filepath.Join(opt, p, "bin")
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, filepath.Base(filepath.Dir(filepath.Dir(d)))), []byte("#!/bin/sh\n"), 0o755)
	}
	os.Symlink("2.0", filepath.Join(opt, "foo", "current"))
	os.Symlink("3.0", filepath.Join(opt, "bar", "current"))
	os.Symlink("1.1", filepath.Join(opt, "baz", "current"))
	os.MkdirAll(filepath.Join(opt, "scripts", "tool", "bin"), 0o755)
	rdir := filepath.Join(e.Root, "etc", "recipes")
	for name, ver := range map[string]string{"foo": "2.0", "bar": "3.1"} {
		os.MkdirAll(filepath.Join(rdir, name), 0o755)
		os.WriteFile(filepath.Join(rdir, name, "recipe.toml"), []byte(`version = "`+ver+`"
source = "https://x/`+name+`-`+ver+`.tar.xz"
sha256 = "`+strings.Repeat("0", 64)+`"
verified = "test"
`), 0o644)
	}
	before := treeOf(t, opt)

	out, err := e.try("opt", "adopt", "-n", "foo", "bar", "baz", "tool")
	if err == nil {
		t.Errorf("a batch with failures succeeded:\n%s", out)
	}
	mustContain(t, out, "would record it with origin recipe:foo")
	mustContain(t, out, "the recipe builds 3.1: lpm upgrade offers it")
	mustContain(t, out, "no recipe baz")
	mustContain(t, out, "tool")
	if treeOf(t, opt) != before {
		t.Fatal("-n changed /opt")
	}

	e.run("opt", "adopt", "foo", "bar")
	info, err := os.ReadFile(filepath.Join(opt, "foo", "2.0", "BUILD-INFO"))
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, string(info), "origin   recipe:foo\nref      2.0\n")
	mustContain(t, string(info), "not rebuilt")
	if _, err := os.Stat(filepath.Join(opt, "foo", "1.0", "BUILD-INFO")); err == nil {
		t.Error("an old version got a record")
	}
	builds := e.run("opt", "builds")
	mustContain(t, builds, "recipe:bar")
	mustContain(t, builds, "not recorded")
	mustContain(t, e.run("opt", "adopt", "foo"), "recorded already (origin recipe:foo)")

	// another origin, checked
	if out, err := e.try("opt", "adopt", "baz", "--origin", "nonsense"); err == nil {
		t.Errorf("an origin lpm cannot use was recorded:\n%s", out)
	}
	e.run("opt", "adopt", "baz", "--origin", "github:someone/baz")
	mustContain(t, e.run("opt", "builds"), "github:someone/baz")
	if _, err := e.try("opt", "adopt", "foo", "bar", "--origin", "github:a/b"); err == nil {
		t.Error("--origin was taken for two packages")
	}
}
