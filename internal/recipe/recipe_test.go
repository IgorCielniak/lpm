package recipe

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const h = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestParse(t *testing.T) {
	r, err := Parse("dmenu", `version = "5.4"
source = "https://dl.suckless.org/tools/dmenu-5.4.tar.gz"
sha256 = "`+h+`"
cache = "/sources/dmenu-5.4.tar.gz"
patches = ["local.patch", "/sources/x.patch"]
files = ["config.h", "sub/conf.mk"]
notes = """line one
line two"""

[extra]
headers = ["https://x/h.tar.gz", "`+h+`"]
`)
	if err != nil {
		t.Fatal(err)
	}
	if r.Version != "5.4" || r.Archive.Cache != "/sources/dmenu-5.4.tar.gz" || len(r.Patches) != 2 || len(r.Files) != 2 ||
		len(r.Extra) != 1 || r.Extra[0].Name != "headers" || !strings.Contains(r.Notes, "line two") {
		t.Errorf("%+v", r)
	}
	r.Dir = "/etc/lpm/recipes/dmenu"
	if r.PatchPath("local.patch") != "/etc/lpm/recipes/dmenu/local.patch" || r.PatchPath("/sources/x.patch") != "/sources/x.patch" {
		t.Error("patch paths")
	}
	for _, bad := range []string{
		`source = "u"` + "\n" + `sha256 = "` + h + `"`,                  // no version
		`version = "1"` + "\n" + `source = "u"` + "\n" + `sha256 = "x"`, // bad hash
		`version = "1"`, // no source
		`version = "1"` + "\n" + `git = "u"` + "\n" + `commit = "abc"`, // short commit
		`version = "1"` + "\n" + `git = "u"` + "\n" + `commit = "` + h[:40] + `"` + "\n" + `cache = "/x"`,
		`version = "1"` + "\n" + `source = "u"` + "\n" + `sha256 = "` + h + `"` + "\n" + `files = ["../etc/passwd"]`,
		`version = "1"` + "\n" + `source = "u"` + "\n" + `sha256 = "` + h + `"` + "\n" + `bogus = "x"`,
	} {
		if _, err := Parse("x", bad); err == nil {
			t.Errorf("accepted:\n%s", bad)
		}
	}
	if r, err := Parse("htop", `version = "3.6.0-dev"`+"\n"+`git = "https://github.com/htop-dev/htop.git"`+"\n"+`commit = "`+h[:40]+`"`); err != nil || r.Commit != h[:40] {
		t.Errorf("git recipe: %v", err)
	}
}

func TestCheck(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "foo")
	os.MkdirAll(filepath.Join(dir, "files"), 0o755)
	arc := filepath.Join(root, "foo.tar.gz")
	os.WriteFile(arc, []byte("archive"), 0o644)
	sum := "3c1b31dba2e4ad8bd1a3e8bcb4c1d5f2ce7b1b2a08e9cea5ac4e8b0a6c9e6d43" // not the real hash
	os.WriteFile(filepath.Join(dir, "recipe.toml"), []byte(`version = "1"
cache = "`+arc+`"
sha256 = "`+sum+`"
patches = ["fix.patch"]
files = ["config.h"]
`), 0o644)
	r, err := Load(root, "foo")
	if err != nil {
		t.Fatal(err)
	}
	probs := strings.Join(r.Check(), "\n")
	for _, want := range []string{"fix.patch: missing", "config.h: missing", "build.toml: missing", "sha256"} {
		if !strings.Contains(probs, want) {
			t.Errorf("check lacks %q:\n%s", want, probs)
		}
	}
	if err := VerifySHA256(arc, "a47c2af4bd71a8b3a4a6ec2f3e6c3b3b3b72a7c5e6b0f1a7d6c4e3f2a1b0c9d8"); err == nil {
		t.Error("wrong hash verified")
	}
	if rs, errs := List(root); len(rs) != 1 || len(errs) != 0 {
		t.Errorf("list %v %v", rs, errs)
	}
	if _, err := Load(root, "../etc"); err == nil {
		t.Error("loaded ../etc")
	}
}
