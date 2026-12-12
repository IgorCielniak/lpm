package e2e

import (
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestBumpMultiArchive: a release of several archives (qtbase with qtsvg as
// an extra archive, in .../6.12/6.12.1/ directories) moves together to a new
// minor release when the extra archive has its own checksums: each is
// verified against its own Gentoo Manifest, the major.minor directory moves
// too; without checksums for the extra archive the bump is refused.
func TestBumpMultiArchive(t *testing.T) {
	files := map[string][]byte{}
	for _, m := range []string{"qtbase", "qtsvg"} {
		for _, v := range []string{"6.12.1", "6.13.0"} {
			files[m+"-everywhere-src-"+v+".tar.xz"] = tgz(t, m+"-"+v, map[string]string{"v": v + "\n"})
		}
	}
	dist := func(module string) string {
		var b strings.Builder
		for name, c := range files {
			if strings.HasPrefix(name, module+"-") {
				s := sha512.Sum512(c)
				fmt.Fprintf(&b, "DIST %s %d BLAKE2B 00 SHA512 %s\n", name, len(c), hex.EncodeToString(s[:]))
			}
		}
		return b.String()
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/gentoo/dev-qt/qtbase/Manifest":
			w.Write([]byte(dist("qtbase")))
		case r.URL.Path == "/gentoo/dev-qt/qtsvg/Manifest":
			w.Write([]byte(dist("qtsvg")))
		case strings.HasPrefix(r.URL.Path, "/qt/"):
			if b, ok := files[filepath.Base(r.URL.Path)]; ok {
				w.Write(b)
				return
			}
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	e := newEnv(t, "LPM_GENTOO_REPO="+srv.URL+"/gentoo")
	h := func(n string) string { s := sha256.Sum256(files[n]); return hex.EncodeToString(s[:]) }
	dir := filepath.Join(e.Root, "etc", "recipes", "qt6")
	os.MkdirAll(dir, 0o755)
	recipe := func(extraChecksums string) string {
		x := fmt.Sprintf(`"%s/qt/6.12/6.12.1/submodules/qtsvg-everywhere-src-6.12.1.tar.xz", "%s", "%s"`, srv.URL, h("qtsvg-everywhere-src-6.12.1.tar.xz"), filepath.Join(e.Root, "src", "qtsvg-everywhere-src-6.12.1.tar.xz"))
		if extraChecksums != "" {
			x += `, "` + extraChecksums + `"`
		}
		return fmt.Sprintf(`version = "6.12.1"
source = "%s/qt/6.12/6.12.1/submodules/qtbase-everywhere-src-6.12.1.tar.xz"
sha256 = "%s"
checksums = "gentoo:dev-qt/qtbase"

[extra]
qtsvg = [%s]
`, srv.URL, h("qtbase-everywhere-src-6.12.1.tar.xz"), x)
	}
	os.WriteFile(filepath.Join(dir, "recipe.toml"), []byte(recipe("")), 0o644)
	os.WriteFile(filepath.Join(dir, "build.toml"), []byte("steps = \"true\"\n"), 0o644)
	if out, err := e.try("recipes", "bump", "qt6", "6.13.0"); err == nil || !strings.Contains(out, "give it its checksums as a 4th element") {
		t.Fatalf("bumped an extra archive without checksums:\n%s", out)
	}
	os.WriteFile(filepath.Join(dir, "recipe.toml"), []byte(recipe("gentoo:dev-qt/qtsvg")), 0o644)
	out := e.run("recipes", "bump", "qt6", "6.13.0")
	mustContain(t, out, "SHA512 in Gentoo's Manifest for dev-qt/qtbase")
	mustContain(t, out, "qtsvg: SHA512 in Gentoo's Manifest for dev-qt/qtsvg")
	b, _ := os.ReadFile(filepath.Join(dir, "recipe.toml"))
	got := string(b)
	mustContain(t, got, `version = "6.13.0"`)
	mustContain(t, got, srv.URL+"/qt/6.13/6.13.0/submodules/qtbase-everywhere-src-6.13.0.tar.xz")
	mustContain(t, got, srv.URL+"/qt/6.13/6.13.0/submodules/qtsvg-everywhere-src-6.13.0.tar.xz")
	mustContain(t, got, h("qtsvg-everywhere-src-6.13.0.tar.xz"))
	mustContain(t, got, `"gentoo:dev-qt/qtsvg"]`)
	mustLack(t, got, "6.12.1")
	mustContain(t, e.run("recipes", "check", "qt6"), "qt6 6.13.0")
}
