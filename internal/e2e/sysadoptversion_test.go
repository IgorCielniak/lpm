package e2e

import (
	"crypto/md5"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/IgorCielniak/lpm/internal/blfs"
)

// TestSysAdoptVersion: lpm sys adopt --from book takes the installed
// version from what the system shows (lpm sys versions): when it is not the
// book's, the recipe written from the book is pointed at it, downloaded and
// verified as lpm recipes bump does; when that cannot be verified the
// recipe is removed again and nothing is recorded. No evidence: --version
// is asked for.
func TestSysAdoptVersion(t *testing.T) {
	sha := func(b []byte) string { s := sha512.Sum512(b); return hex.EncodeToString(s[:]) }
	t10 := tgz(t, "tool-1.0", map[string]string{"v": "1.0\n"})
	t11 := tgz(t, "tool-1.1", map[string]string{"v": "1.1\n"})
	o10 := tgz(t, "other-1.0", map[string]string{"v": "1.0\n"})
	o11 := tgz(t, "other-1.1", map[string]string{"v": "1.1\n"})
	files := map[string][]byte{"/dl/tool-1.0.tar.gz": t10, "/dl/tool-1.1.tar.gz": t11, "/dl/other-1.0.tar.gz": o10, "/dl/other-1.1.tar.gz": o11}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search":
			fmt.Fprintf(w, `<a href="/packages/app-misc/%s">x</a>`, r.URL.Query().Get("q"))
		case "/gentoo/app-misc/tool/Manifest":
			fmt.Fprintf(w, "DIST tool-1.0.tar.gz %d SHA512 %s\nDIST tool-1.1.tar.gz %d SHA512 %s\n", len(t10), sha(t10), len(t11), sha(t11))
		case "/gentoo/app-misc/other/Manifest": // not the installed 1.1
			fmt.Fprintf(w, "DIST other-1.0.tar.gz %d SHA512 %s\n", len(o10), sha(o10))
		default:
			if b, ok := files[r.URL.Path]; ok {
				w.Write(b)
				return
			}
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	e := newEnv(t, "LPM_NATIVE=lfs", "LPM_GENTOO_SEARCH="+srv.URL+"/search", "LPM_GENTOO_REPO="+srv.URL+"/gentoo", "LPM_FEDORA_SRC="+srv.URL+"/none")
	root := t.TempDir()
	e.vars = append(e.vars, "LPM_SYS_ROOT="+root)
	for _, p := range []string{"/usr/bin/tool", "/usr/bin/other", "/usr/bin/plain", "/usr/share/doc/tool-1.1/README", "/usr/share/doc/other-1.1/README"} {
		os.MkdirAll(filepath.Join(root, filepath.Dir(p)), 0o755)
		os.WriteFile(filepath.Join(root, p), []byte(p), 0o755)
	}
	md := func(b []byte) string { m := md5.Sum(b); return hex.EncodeToString(m[:]) }
	steps := []blfs.Step{{Cmd: "./configure --prefix=/usr &&\nmake"}, {Cmd: "make install"}}
	book := &blfs.Book{Release: "13.1", Kind: "lfs", Parser: blfs.ParserVersion, Pkgs: map[string]*blfs.Package{
		"tool":  {ID: "tool", Name: "Tool", Version: "1.0", URL: srv.URL + "/dl/tool-1.0.tar.gz", MD5: md(t10), Programs: []string{"tool"}, Steps: steps},
		"other": {ID: "other", Name: "Other", Version: "1.0", URL: srv.URL + "/dl/other-1.0.tar.gz", MD5: md(o10), Programs: []string{"other"}, Steps: steps},
		"plain": {ID: "plain", Name: "Plain", Version: "2.0", URL: srv.URL + "/dl/plain-2.0.tar.gz", Programs: []string{"plain"}, Steps: steps},
	}}
	for _, b := range []*blfs.Book{book, {Release: "1", Kind: "blfs", Parser: blfs.ParserVersion, Pkgs: map[string]*blfs.Package{}}} {
		os.MkdirAll(filepath.Join(e.Root, "cache", b.Kind), 0o755)
		if err := b.Save(filepath.Join(e.Root, "cache", b.Kind, "index.gob.gz")); err != nil {
			t.Fatal(err)
		}
	}
	os.MkdirAll(filepath.Join(root, "var/lib"), 0o755)

	v := e.run("sys", "versions")
	mustContain(t, v, "1.1")
	mustContain(t, v, "/usr/share/doc/tool-1.1")
	mustContain(t, v, "no evidence")

	out := e.dryCheck("sys adopt", []string{e.Root, root}, "sys", "adopt", "--from", "book", "tool")
	mustContain(t, out, "point it at 1.1")

	out, err := e.try("sys", "adopt", "--from", "book", "tool", "other", "plain")
	if err == nil {
		t.Errorf("the batch with failures succeeded:\n%s", out)
	}
	mustContain(t, out, "the book has 1.0, this system 1.1")
	mustContain(t, out, "the recipe was removed again")
	mustContain(t, out, "give it with --version")
	rec, err := os.ReadFile(filepath.Join(e.Root, "etc", "recipes", "tool", "recipe.toml"))
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, string(rec), `version = "1.1"`)
	mustContain(t, string(rec), "tool-1.1.tar.gz")
	mustContain(t, e.run("sys", "info", "tool"), "1.1")
	if _, err := os.Stat(filepath.Join(e.Root, "etc", "recipes", "other")); err == nil {
		t.Error("the recipe that could not be pointed at the installed version was kept")
	}
	if _, err := e.try("sys", "info", "other"); err == nil {
		t.Error("other was recorded")
	}
}
