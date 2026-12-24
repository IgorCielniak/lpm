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

func TestTracking(t *testing.T) {
	c1, c2 := h[:40], strings.Repeat("f", 40)
	base := `version = "0.18.0-dev-` + c1[:8] + `"` + "\n" + `git = "/sources/x.git"` + "\n" + `commit = "` + c1 + `"` + "\n"
	r, err := Parse("x", base+`upstream = "https://example.org/x"`+"\n"+`track = "master"`+"\n"+`upgrade = "manual"`)
	if err != nil || !r.Tracked() || r.Upgrade != "manual" {
		t.Fatalf("%v %+v", err, r)
	}
	if r, _ := Parse("x", base); r.Tracked() {
		t.Error("untracked recipe reported as tracked")
	}
	for _, bad := range []string{
		base + `track = "master"`,                             // no upstream
		base + `upstream = "u"` + "\n" + `track = "-x"`,       // not a branch
		base + `upstream = "u"` + "\n" + `upgrade = "always"`, // unknown mode
		`version = "1"` + "\n" + `source = "u"` + "\n" + `sha256 = "` + h + `"` + "\n" + `upstream = "u"`,
	} {
		if _, err := Parse("x", bad); err == nil {
			t.Errorf("accepted:\n%s", bad)
		}
	}
	for _, c := range []struct{ old, want string }{
		{"0.18.0-dev-" + c1[:8], "0.18.0-dev-" + c2[:8]},
		{"1.2-" + c1[:7], "1.2-" + c2[:7]},
		{"162.0a1-20261119175147", "git-20261210-" + c2[:8]}, // tail is not the old commit
		{"1.0", "git-20261210-" + c2[:8]},
	} {
		if got := NextVersion(c.old, c1, c2, "20261210"); got != c.want {
			t.Errorf("NextVersion(%s) = %s, want %s", c.old, got, c.want)
		}
	}
}

func TestSetCommit(t *testing.T) {
	c1, c2 := h[:40], strings.Repeat("f", 40)
	root := t.TempDir()
	dir := filepath.Join(root, "x")
	os.MkdirAll(dir, 0o755)
	src := "# keep this comment\nversion = \"1-" + c1[:8] + "\"\ngit = \"/sources/x.git\"\ncommit = \"" + c1 + "\"\nnotes = \"\"\"\nversion = \"not this\"\n\"\"\"\n"
	os.WriteFile(filepath.Join(dir, "recipe.toml"), []byte(src), 0o644)
	r, err := Load(root, "x")
	if err != nil {
		t.Fatal(err)
	}
	// the notes contain a second version line: refuse rather than guess
	if err := r.SetCommit(c2, "1-"+c2[:8]); err == nil {
		t.Fatal("changed a file with two version lines")
	}
	src = strings.Replace(src, "version = \"not this\"\n", "", 1)
	os.WriteFile(filepath.Join(dir, "recipe.toml"), []byte(src), 0o644)
	if err := r.SetCommit(c2, "1-"+c2[:8]); err != nil {
		t.Fatal(err)
	}
	r2, err := Load(root, "x")
	if err != nil || r2.Commit != c2 || r2.Version != "1-"+c2[:8] {
		t.Fatalf("%v %+v", err, r2)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "recipe.toml"))
	if !strings.HasPrefix(string(b), "# keep this comment\n") {
		t.Error("comment lost")
	}
	if err := r2.RestorePrev(); err != nil {
		t.Fatal(err)
	}
	if r3, _ := Load(root, "x"); r3.Commit != c1 {
		t.Error("RestorePrev did not restore")
	}
	if err := r.SetCommit("abc", "2"); err == nil {
		t.Error("accepted a short commit")
	}
}

// TestReleaseSource: archive recipes find their releases through upstream or
// their source URL; git recipes have none (they track a branch).
func TestReleaseSource(t *testing.T) {
	h := strings.Repeat("a", 64)
	arch := func(src, extra string) *Recipe {
		t.Helper()
		r, err := Parse("x", `version = "1"`+"\n"+`source = "`+src+`"`+"\n"+`sha256 = "`+h+`"`+"\n"+extra)
		if err != nil {
			t.Fatalf("%s %s: %v", src, extra, err)
		}
		return r
	}
	for _, c := range []struct{ src, extra, want string }{
		{"https://github.com/flameshot-org/flameshot/archive/refs/tags/v15.0.0.tar.gz", "", "github:flameshot-org/flameshot"},
		{"https://github.com/KDAB/KDSingleApplication/releases/download/v1.2.1/kdsingleapplication-1.2.1.tar.gz", "", "github:KDAB/KDSingleApplication"},
		{"https://gitlab.com/mattbas/Qt-Color-Widgets/-/archive/5d52e9/Qt-Color-Widgets-5d52e9.tar.bz2", "", "gitlab:mattbas/Qt-Color-Widgets"},
		{"https://codeberg.org/dnkl/foot/archive/1.20.0.tar.gz", "", "codeberg:dnkl/foot"},
		{"https://www.kernel.org/pub/linux/bluetooth/bluez-5.87.tar.xz", "", ""},
		{"https://www.kernel.org/pub/linux/bluetooth/bluez-5.87.tar.xz", `upstream = "blfs:bluez"`, "blfs:bluez"},
		{"https://github.com/a/b/archive/v1.tar.gz", `upstream = "github:c/d"`, "github:c/d"},
		{"https://archive.mozilla.org/pub/firefox/releases/162.0/linux-x86_64/en-US/firefox-162.0.tar.xz", `upstream = "mozilla:firefox"`, "mozilla:firefox"},
		{"https://example.org/x.tar.gz", `upstream = "mozilla:firefox-esr"`, "mozilla:firefox-esr"},
	} {
		if got := arch(c.src, c.extra).ReleaseSource(); got != c.want {
			t.Errorf("ReleaseSource(%s %s) = %q, want %q", c.src, c.extra, got, c.want)
		}
	}
	for _, bad := range []string{`upstream = "https://github.com/a/b"`, `upstream = "github:a"`, `upstream = "blfs:"`, `upstream = "mozilla:thunderbird"`, `track = "main"`,
		`checksums = "gentoo:mpv"`, "checksums = \"gentoo:media-video/mpv\"\nsignature = \"https://x/sig\"\nsigning_key = \"14F26682D0916CDD81E37B6D61B7B526D98F0353\""} {
		if _, err := Parse("x", `version = "1"`+"\n"+`source = "https://example.org/x.tar.gz"`+"\n"+`sha256 = "`+h+`"`+"\n"+bad); err == nil {
			t.Errorf("accepted archive recipe with %s", bad)
		}
	}
}

func TestReleaseVersion(t *testing.T) {
	for _, c := range []struct{ tag, project, want string }{
		{"v15.0.0", "flameshot", "15.0.0"},
		{"15.0.0", "flameshot", "15.0.0"},
		{"bluez-5.87", "bluez", "5.87"},
		{"KDSingleApplication_1.2.1", "kdsingleapplication", "1.2.1"},
		{"V2.0", "x", "2.0"},
		{"nightly", "x", ""},
		{"release-candidate", "x", ""},
	} {
		if got := ReleaseVersion(c.tag, c.project); got != c.want {
			t.Errorf("ReleaseVersion(%q, %q) = %q, want %q", c.tag, c.project, got, c.want)
		}
	}
}

func TestGentooChecksums(t *testing.T) {
	h := strings.Repeat("a", 64)
	r, err := Parse("x", `version = "1"`+"\n"+`source = "https://example.org/x-1.tar.gz"`+"\n"+`sha256 = "`+h+`"`+"\n"+`checksums = "gentoo:media-video/mpv"`)
	if err != nil || r.GentooAtom() != "media-video/mpv" {
		t.Fatalf("%v %q", err, r.GentooAtom())
	}
}

// TestSetReleaseVerified: SetRelease records how the release was checked in
// verified = "…": added after sha256, replaced next time (quotes escaped), and
// dropped when there is nothing to record; the old recipe stays as .prev.
// TestSwapDocVersion: a release change moves the versioned doc directories
// of the build steps (the books' --docdir) and nothing else; RestorePrev
// puts both files back, and a later change that leaves build.toml alone
// does not restore an old one.
func TestSwapDocVersion(t *testing.T) {
	steps := "./configure --docdir=/usr/share/doc/pcre2-10.47 \\\n  --x\ncp -r ../html/* $DESTDIR$PREFIX/share/doc/pcre2-10.47/html\n" +
		"patch -p1 < pcre2-10.47-fix.patch\nls /usr/share/doc/pcre2-10.47.1 /usr/share/doc/other-10.47x\n"
	got := SwapDocVersion(steps, "10.47", "10.49")
	for _, want := range []string{"--docdir=/usr/share/doc/pcre2-10.49 ", "$PREFIX/share/doc/pcre2-10.49/html", "pcre2-10.47-fix.patch", "/usr/share/doc/pcre2-10.47.1 ", "other-10.47x"} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
	root := t.TempDir()
	dir := filepath.Join(root, "x")
	os.MkdirAll(dir, 0o755)
	rec := "version = \"10.47\"\nsource = \"https://x/pcre2-10.47.tar.bz2\"\nsha256 = \"" + h + "\"\n"
	os.WriteFile(filepath.Join(dir, "recipe.toml"), []byte(rec), 0o644)
	os.WriteFile(filepath.Join(dir, "build.toml"), []byte(steps), 0o644)
	r, err := Load(root, "x")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.SetRelease("10.49", "https://x/pcre2-10.49.tar.bz2", h, "", ""); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "build.toml"))
	if string(b) != got {
		t.Fatalf("build.toml after SetRelease:\n%s", b)
	}
	if err := r.RestorePrev(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "build.toml")); string(b) != steps {
		t.Errorf("RestorePrev left build.toml:\n%s", b)
	}
	// moved again, then a change without doc directories (other steps): the
	// old build.toml.prev must not come back
	r, _ = Load(root, "x")
	r.SetRelease("10.49", "https://x/pcre2-10.49.tar.bz2", h, "", "")
	os.WriteFile(filepath.Join(dir, "build.toml"), []byte("make\n"), 0o644)
	r, _ = Load(root, "x")
	if err := r.SetRelease("10.50", "https://x/pcre2-10.50.tar.bz2", h, "", ""); err != nil {
		t.Fatal(err)
	}
	r.RestorePrev()
	if b, _ := os.ReadFile(filepath.Join(dir, "build.toml")); string(b) != "make\n" {
		t.Errorf("RestorePrev brought back an old build.toml:\n%s", b)
	}
}

func TestSetReleaseVerified(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "recipe.toml")
	os.WriteFile(p, []byte("version = \"1.0\"\nsource = \"https://example.org/foo-1.0.tar.gz\"\nsha256 = \""+h+"\"\nnotes = \"x\"\n"), 0o644)
	load := func() *Recipe {
		t.Helper()
		b, _ := os.ReadFile(p)
		r, err := Parse("foo", string(b))
		if err != nil {
			t.Fatalf("%v\n%s", err, b)
		}
		r.Dir = dir
		return r
	}
	r := load()
	if err := r.SetRelease("1.1", "https://example.org/foo-1.1.tar.gz", h, "", "SHA512 in Gentoo's Manifest (2026-12-12)"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	if !strings.Contains(string(b), "sha256 = \""+h+"\"\nverified = \"SHA512 in Gentoo's Manifest (2026-12-12)\"\nnotes") {
		t.Fatalf("added:\n%s", b)
	}
	r = load()
	if err := r.SetRelease("1.2", "https://example.org/foo-1.2.tar.gz", h, "", `signed "sums" \ ok`); err != nil {
		t.Fatal(err)
	}
	if r = load(); r.Verified != `signed "sums" \ ok` || r.Version != "1.2" {
		t.Fatalf("replaced: %q %q", r.Verified, r.Version)
	}
	if err := r.SetRelease("1.3", "https://example.org/foo-1.3.tar.gz", h, "", ""); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(p)
	if strings.Contains(string(b), "verified") || !strings.Contains(string(b), "sha256 = \""+h+"\"\nnotes") {
		t.Fatalf("dropped:\n%s", b)
	}
	if prev, _ := os.ReadFile(p + ".prev"); !strings.Contains(string(prev), "1.2") {
		t.Fatalf("prev:\n%s", prev)
	}
}

func TestSourceVersion(t *testing.T) {
	for _, c := range []struct{ ver, url, rel, local string }{
		{"1.6.12-bt", "https://example.org/pipewire/-/archive/1.6.12/pipewire-1.6.12.tar.bz2", "1.6.12", "-bt"},
		{"2.0-a-b", "https://example.org/x-2.0.tar.gz", "2.0", "-a-b"},
		{"1.29.1", "https://example.org/pycairo-1.29.1.tar.gz", "1.29.1", ""},
		{"3.0-deb16", "https://example.org/zip30.tar.gz", "3.0-deb16", ""}, // not in the URL at all
		{"7-x", "https://example.org/7/tool.tar.gz", "7-x", ""},            // no dot: not a release
	} {
		r := &Recipe{Version: c.ver}
		r.Archive.URL = c.url
		rel, local := r.SourceVersion()
		if rel != c.rel || local != c.local {
			t.Errorf("%s in %s: got %q %q, want %q %q", c.ver, c.url, rel, local, c.rel, c.local)
		}
	}
}

func TestSetDepends(t *testing.T) {
	d := t.TempDir()
	base := "# a comment\nversion = \"1\"\nsource = \"https://x/y-1.tar.gz\"\nsha256 = \"" + strings.Repeat("a", 64) + "\"\nnotes = \"n\"\n"
	os.WriteFile(filepath.Join(d, "recipe.toml"), []byte(base), 0o644)
	r := &Recipe{Name: "y", Dir: d}
	if err := r.SetDepends([]string{"b", "a", "b"}); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(d, "recipe.toml"))
	want := strings.Replace(base, "\nnotes", "\ndepends = [\"a\", \"b\"]\nnotes", 1)
	if string(got) != want {
		t.Errorf("added:\n%s\nwant:\n%s", got, want)
	}
	if err := r.SetDepends([]string{"c"}); err != nil {
		t.Fatal(err)
	}
	got, _ = os.ReadFile(filepath.Join(d, "recipe.toml"))
	if !strings.Contains(string(got), "depends = [\"c\"]\n") || strings.Count(string(got), "depends") != 1 || !strings.HasPrefix(string(got), "# a comment\n") {
		t.Errorf("replaced:\n%s", got)
	}
	if err := r.SetDepends([]string{"Bad Name"}); err == nil {
		t.Error("accepted a bad name")
	}
	os.WriteFile(filepath.Join(d, "recipe.toml"), []byte(base+"depends = [\n  \"a\",\n]\n"), 0o644)
	if err := r.SetDepends([]string{"b"}); err == nil {
		t.Error("rewrote a depends over several lines")
	}
}

func TestListSkipsHidden(t *testing.T) {
	d := t.TempDir()
	os.MkdirAll(filepath.Join(d, ".git", "objects"), 0o755)
	os.MkdirAll(filepath.Join(d, "tool"), 0o755)
	os.WriteFile(filepath.Join(d, "tool", "recipe.toml"), []byte("version = \"1\"\nsource = \"https://x/tool-1.tar.gz\"\nsha256 = \""+strings.Repeat("a", 64)+"\"\n"), 0o644)
	os.WriteFile(filepath.Join(d, "tool", "build.toml"), []byte(""), 0o644)
	recs, errs := List(d)
	if len(errs) != 0 || len(recs) != 1 || recs[0].Name != "tool" {
		t.Errorf("list: %v %v", recs, errs)
	}
}

func TestSwapVersion(t *testing.T) {
	for _, c := range [][4]string{
		{"https://download.qt.io/official_releases/qt/6.12/6.12.1/submodules/qtbase-everywhere-src-6.12.1.tar.xz", "6.12.1", "6.12.2",
			"https://download.qt.io/official_releases/qt/6.12/6.12.2/submodules/qtbase-everywhere-src-6.12.2.tar.xz"},
		{"https://download.qt.io/official_releases/qt/6.12/6.12.1/submodules/qtbase-everywhere-src-6.12.1.tar.xz", "6.12.1", "6.13.0",
			"https://download.qt.io/official_releases/qt/6.13/6.13.0/submodules/qtbase-everywhere-src-6.13.0.tar.xz"},
		{"https://download.gnome.org/sources/glib/2.90/glib-2.90.1.tar.xz", "2.90.1", "2.92.0",
			"https://download.gnome.org/sources/glib/2.92/glib-2.92.0.tar.xz"},
		{"https://x/v1.0/tool-1.0.tar.gz", "1.0", "1.1", "https://x/v1.1/tool-1.1.tar.gz"},
		{"https://x/2.4/tool-2.4.1.tar.gz", "2.4.1", "2.4.2", "https://x/2.4/tool-2.4.2.tar.gz"},
	} {
		if got := SwapVersion(c[0], c[1], c[2]); got != c[3] {
			t.Errorf("%s %s→%s:\n got %s\nwant %s", c[0], c[1], c[2], got, c[3])
		}
	}
}

func TestExtraChecksums(t *testing.T) {
	base := "version = \"1.0\"\nsource = \"https://x/a-1.0.tar.gz\"\nsha256 = \"" + strings.Repeat("a", 64) + "\"\n\n[extra]\n"
	r, err := Parse("a", base+"b = [\"https://x/b-1.0.tar.gz\", \""+strings.Repeat("b", 64)+"\", \"/sources/b-1.0.tar.gz\", \"gentoo:dev-qt/qtsvg\"]\n")
	if err != nil || len(r.Extra) != 1 || r.Extra[0].Checksums != "gentoo:dev-qt/qtsvg" {
		t.Fatalf("parse: %v %+v", err, r)
	}
	if _, err := Parse("a", base+"b = [\"https://x/b-1.0.tar.gz\", \""+strings.Repeat("b", 64)+"\", \"/c\", \"nonsense:x\"]\n"); err == nil {
		t.Error("an unknown checksums kind in an extra archive")
	}
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "recipe.toml"), []byte(base+"b = [\"https://x/b-1.0.tar.gz\", \""+strings.Repeat("b", 64)+"\", \"/sources/b-1.0.tar.gz\", \"gentoo:dev-qt/qtsvg\"]\n"), 0o644)
	r, _ = Parse("a", base+"b = [\"https://x/b-1.0.tar.gz\", \""+strings.Repeat("b", 64)+"\", \"/sources/b-1.0.tar.gz\", \"gentoo:dev-qt/qtsvg\"]\n")
	r.Dir = d
	err = r.SetReleaseExtras("1.1", "https://x/a-1.1.tar.gz", strings.Repeat("c", 64), "", "v",
		[]Archive{{Name: "b", URL: "https://x/b-1.1.tar.gz", SHA256: strings.Repeat("d", 64), Cache: "/sources/b-1.1.tar.gz", Checksums: "gentoo:dev-qt/qtsvg"}})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(d, "recipe.toml"))
	if !strings.Contains(string(got), `b = ["https://x/b-1.1.tar.gz", "`+strings.Repeat("d", 64)+`", "/sources/b-1.1.tar.gz", "gentoo:dev-qt/qtsvg"]`) {
		t.Errorf("extra line:\n%s", got)
	}
}

func TestSourceVersionDirectory(t *testing.T) {
	for _, c := range []struct{ ver, url, rel, local string }{
		{"2.1.346-2", "https://downloads.claude.ai/claude-code-releases/2.1.346/linux-x64/claude", "2.1.346", "-2"},
		{"1.6-x", "https://example.org/v1.6.0/tool.tar.gz", "1.6-x", ""}, // 1.6 is no whole directory there
	} {
		r := &Recipe{Version: c.ver}
		r.Archive.URL = c.url
		if rel, local := r.SourceVersion(); rel != c.rel || local != c.local {
			t.Errorf("%s in %s: %q %q, want %q %q", c.ver, c.url, rel, local, c.rel, c.local)
		}
	}
}

func TestReleaseURL(t *testing.T) {
	for _, c := range [][3]string{
		{"https://download.gnome.org/sources/gtk/{series}/gtk-{version}.sha256sum", "4.26.1", "https://download.gnome.org/sources/gtk/4.26/gtk-4.26.1.sha256sum"},
		{"https://x.org/SHA256SUMS-{version}", "2.0", "https://x.org/SHA256SUMS-2.0"},
		{"https://x.org/{series}/sums", "7", "https://x.org/{series}/sums"}, // no major.minor: left for the fetch to fail
	} {
		if got := ReleaseURL(c[0], c[1]); got != c[2] {
			t.Errorf("ReleaseURL(%q, %q) = %q, want %q", c[0], c[1], got, c[2])
		}
	}
}

func TestArchChecksums(t *testing.T) {
	base := `version = "1.8.12"` + "\n" + `source = "https://x/libX11-1.8.12.tar.xz"` + "\n" + `sha256 = "` + h + `"` + "\n"
	r, err := Parse("libx11", base+`checksums = "arch:libx11"`)
	if err != nil {
		t.Fatal(err)
	}
	if k, id := r.DistroChecksums(); k != "arch" || id != "libx11" {
		t.Errorf("DistroChecksums = %q %q", k, id)
	}
	if _, err := Parse("libx11", base+`checksums = "arch:libX11"`); err == nil {
		t.Error("accepted an Arch name with capitals")
	}
}

func TestKernelOrgChecksumsParse(t *testing.T) {
	base := `version = "7.1.8"` + "\n" + `source = "https://x/linux-7.1.8.tar.xz"` + "\n" + `sha256 = "` + h + `"` + "\n"
	if _, err := Parse("linux-api-headers", base+`checksums = "kernel.org:linux"`); err != nil {
		t.Error(err)
	}
	if _, err := Parse("linux-api-headers", base+`checksums = "kernel.org:other"`); err == nil {
		t.Error("accepted kernel.org:other")
	}
}

func TestArchSources(t *testing.T) {
	h := func(c string) string { return strings.Repeat(c, 64) }
	base := "version = \"2.1.357\"\nsource = \"https://x/2.1.357/linux-x64/claude\"\nsha256 = \"" + h("a") + "\"\n" +
		"checksums = \"https://x/2.1.357/manifest.json\"\n\n[arch]  # other machines\n" +
		"aarch64 = [\"https://x/2.1.357/linux-arm64/claude\", \"" + h("b") + "\"]\n"
	r, err := Parse("claude-code", base)
	if err != nil || len(r.Arches) != 1 {
		t.Fatalf("parse: %v %+v", err, r)
	}
	if a := r.ForArch("aarch64"); a.URL != "https://x/2.1.357/linux-arm64/claude" || a.SHA256 != h("b") || a.Name != "claude-code" {
		t.Errorf("aarch64: %+v", a)
	}
	if a := r.ForArch("x86_64"); a.URL != r.Archive.URL || a.SHA256 != h("a") {
		t.Errorf("x86_64 (the default source): %+v", a)
	}
	t.Setenv("LPM_ARCH", "arm64")
	if a := r.HostArchive(); a.SHA256 != h("b") {
		t.Errorf("host arm64: %+v", a)
	}
	for _, bad := range []string{
		"[arch]\narm64 = [\"https://x/c\", \"" + h("c") + "\"]\n", // Debian's name, not lpm's
		"[arch]\nsparc = [\"https://x/c\", \"" + h("c") + "\"]\n", // unknown
		"[arch]\naarch64 = [\"https://x/c\", \"nothex\"]\n",       // no sha256
		"[arch]\naarch64 = [\"https://x/c\"]\n",                   // too short
		"[arch]\naarch64 = [\"\", \"" + h("c") + "\"]\n",          // no source
	} {
		src := strings.SplitN(base, "[arch]", 2)[0] + bad
		if _, err := Parse("claude-code", src); err == nil {
			t.Errorf("accepted:\n%s", bad)
		}
	}
	git := "version = \"1\"\ngit = \"https://x/a.git\"\ncommit = \"" + strings.Repeat("d", 40) + "\"\n[arch]\naarch64 = [\"https://x/c\", \"" + h("c") + "\"]\n"
	if _, err := Parse("a", git); err == nil {
		t.Error("[arch] in a git recipe")
	}

	// a bump moves every architecture's source; only lines of [arch] change
	d := t.TempDir()
	src := base + "\n[extra]\naarch64 = [\"https://x/2.1.357/other\", \"" + h("e") + "\"]\n"
	os.WriteFile(filepath.Join(d, "recipe.toml"), []byte(src), 0o644)
	r, err = Parse("claude-code", src)
	if err != nil {
		t.Fatal(err)
	}
	r.Dir = d
	err = r.SetReleaseAll("2.1.360", "https://x/2.1.360/linux-x64/claude", h("1"), "", "signed",
		nil, []Archive{{Name: "aarch64", URL: "https://x/2.1.360/linux-arm64/claude", SHA256: h("2")}})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(d, "recipe.toml"))
	for _, want := range []string{
		"[arch]  # other machines\naarch64 = [\"https://x/2.1.360/linux-arm64/claude\", \"" + h("2") + "\"]\n",
		"[extra]\naarch64 = [\"https://x/2.1.357/other\", \"" + h("e") + "\"]\n",
		"source = \"https://x/2.1.360/linux-x64/claude\"",
	} {
		if !strings.Contains(string(got), want) {
			t.Errorf("want %q in:\n%s", want, got)
		}
	}
	if a := r.ForArch("aarch64"); a.SHA256 != h("2") {
		t.Errorf("the recipe in memory: %+v", a)
	}
	// a recipe with no such line in [arch] is not changed
	if err := r.SetReleaseAll("2.1.361", "https://x/2.1.361/linux-x64/claude", h("3"), "", "signed",
		nil, []Archive{{Name: "riscv64", URL: "https://x/r", SHA256: h("4")}}); err == nil {
		t.Error("moved an [arch] entry that is not there")
	}
}
