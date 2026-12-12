package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// TestRecipeBump: lpm recipes bump moves an archive recipe to a new release
// only after the download matches a checksum list whose OpenPGP signature was
// made by the recipe's signing_key (sqv here is a stand-in that accepts a
// signature file reading GOOD and prints the fingerprint). A bad signature, a
// tampered download or a recipe without any check (unless --unverified)
// change nothing and leave no download behind.
func TestRecipeBump(t *testing.T) {
	const fpr = "14F26682D0916CDD81E37B6D61B7B526D98F0353"
	var mu sync.Mutex
	files := map[string][]byte{} // path -> content
	sigOK := map[string]bool{}   // version -> signature good
	put := func(p string, b []byte) { mu.Lock(); files[p] = b; mu.Unlock() }
	hexsum := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	release := func(v string, good bool, tamper bool) {
		tar := []byte("tool " + v + " tarball")
		listed := tar
		if tamper {
			listed = []byte("something else")
		}
		put("/pub/tool/"+v+"/linux/en/tool-"+v+".tar.gz", tar)
		// a Mozilla-like list: the same file name for another language comes first
		put("/pub/tool/"+v+"/SHA256SUMS", []byte(fmt.Sprintf("%s  linux/de/tool-%s.tar.gz\n%s  linux/en/tool-%s.tar.gz\n",
			hexsum([]byte("german")), v, hexsum(listed), v)))
		mu.Lock()
		sigOK[v] = good
		mu.Unlock()
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/vks/v1/by-fingerprint/"+fpr:
			w.Write([]byte("KEY " + fpr))
		case r.URL.Path == "/product-details.json":
			w.Write([]byte(`{"LATEST_FIREFOX_VERSION": "1.4"}`))
		case strings.HasSuffix(r.URL.Path, "/SHA256SUMS.asc"):
			v := strings.Split(r.URL.Path, "/")[3]
			if sigOK[v] {
				w.Write([]byte("GOOD"))
			} else {
				w.Write([]byte("BAD"))
			}
		default:
			if b, ok := files[r.URL.Path]; ok {
				w.Write(b)
				return
			}
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	e := newEnv(t, "LPM_KEYSERVER="+srv.URL, "LPM_MOZILLA_PRODUCT_DETAILS="+srv.URL+"/product-details.json")
	// the stand-in sqv: --keyring KEY SIG FILE
	sqv := "#!/bin/sh\n[ \"$1\" = --keyring ] && grep -q '^KEY " + fpr + "$' \"$2\" && [ \"$(cat \"$3\")\" = GOOD ] && [ -f \"$4\" ] || { echo bad signature >&2; exit 1; }\necho " + fpr + "\n"
	os.MkdirAll(filepath.Join(e.Root, "bin"), 0o755)
	os.WriteFile(filepath.Join(e.Root, "bin", "sqv"), []byte(sqv), 0o755)

	sources := filepath.Join(e.Root, "sources")
	os.MkdirAll(sources, 0o755)
	release("1.0", true, false)
	os.WriteFile(filepath.Join(sources, "tool-1.0.tar.gz"), files["/pub/tool/1.0/linux/en/tool-1.0.tar.gz"], 0o644)
	rdir := filepath.Join(e.Root, "etc", "recipes", "tool")
	os.MkdirAll(rdir, 0o755)
	recipeFile := filepath.Join(rdir, "recipe.toml")
	os.WriteFile(recipeFile, []byte(`# my notes stay
version = "1.0"
source = "`+srv.URL+`/pub/tool/1.0/linux/en/tool-1.0.tar.gz"
sha256 = "`+hexsum(files["/pub/tool/1.0/linux/en/tool-1.0.tar.gz"])+`"
cache = "`+filepath.Join(sources, "tool-1.0.tar.gz")+`"
upstream = "mozilla:firefox"
checksums = "`+srv.URL+`/pub/tool/{version}/SHA256SUMS"
signature = "`+srv.URL+`/pub/tool/{version}/SHA256SUMS.asc"
signing_key = "14F2 6682 D091 6CDD 81E3  7B6D 61B7 B526 D98F 0353"
`), 0o644)
	os.WriteFile(filepath.Join(rdir, "build.toml"), []byte("steps = \"\"\"\ntrue --docdir=/usr/share/doc/tool-1.0 tool-1.0.patch\n\"\"\"\n"), 0o644)
	read := func() string { b, _ := os.ReadFile(recipeFile); return string(b) }

	// a good release: verified, recipe rewritten, notes kept, .prev saved
	release("1.1", true, false)
	out := e.run("recipes", "bump", "tool", "1.1")
	mustContain(t, out, "OpenPGP signature by "+fpr)
	mustContain(t, out, "sha256 in the signed checksum list")
	r := read()
	for _, want := range []string{`version = "1.1"`, "/pub/tool/1.1/linux/en/tool-1.1.tar.gz", hexsum([]byte("tool 1.1 tarball")), "tool-1.1.tar.gz\"", "# my notes stay"} {
		if !strings.Contains(r, want) {
			t.Fatalf("recipe after bump lacks %q:\n%s", want, r)
		}
	}
	if _, err := os.Stat(filepath.Join(sources, "tool-1.1.tar.gz")); err != nil {
		t.Fatal("the new release was not saved in the cache directory")
	}
	if b, _ := os.ReadFile(recipeFile + ".prev"); !strings.Contains(string(b), `version = "1.0"`) {
		t.Fatal("no recipe.toml.prev with the old version")
	}
	// the versioned doc directory of the steps moves with it, nothing else
	if b, _ := os.ReadFile(filepath.Join(rdir, "build.toml")); !strings.Contains(string(b), "--docdir=/usr/share/doc/tool-1.1 tool-1.0.patch") {
		t.Fatalf("build.toml after the bump:\n%s", b)
	}
	mustContain(t, e.run("recipes", "check", "tool"), "tool")

	// a bad signature and a tampered download: refused, nothing changes
	release("1.2", false, false)
	release("1.3", true, true)
	for _, v := range []string{"1.2", "1.3"} {
		out, err := e.try("recipes", "bump", "tool", v)
		if err == nil {
			t.Fatalf("bump to %s (bad signature/checksum) succeeded:\n%s", v, out)
		}
		if !strings.Contains(read(), `version = "1.1"`) {
			t.Fatalf("a refused bump to %s changed the recipe", v)
		}
		if _, err := os.Stat(filepath.Join(sources, "tool-"+v+".tar.gz")); err == nil {
			t.Fatalf("the refused download of %s was kept", v)
		}
	}

	// a file that was already in the cache directory (the user's) stays
	// when the bump to it is refused
	mine := filepath.Join(sources, "tool-1.2.tar.gz")
	os.WriteFile(mine, files["/pub/tool/1.2/linux/en/tool-1.2.tar.gz"], 0o644)
	out, err := e.try("recipes", "bump", "tool", "1.2")
	if err == nil {
		t.Fatalf("bump to 1.2 (bad signature) succeeded:\n%s", out)
	}
	mustContain(t, out, "the file was already there and stays")
	if _, err := os.Stat(mine); err != nil {
		t.Fatal("a refused bump deleted a file it had not downloaded")
	}
	os.Remove(mine)

	// no VERSION: the release lpm upgrade would report (upstream)
	release("1.4", true, false)
	out = e.run("recipes", "bump", "tool")
	mustContain(t, out, "released 1.4")
	if !strings.Contains(read(), `version = "1.4"`) {
		t.Fatalf("bump without VERSION did not take 1.4:\n%s", out)
	}

	// a recipe without any check: refused unless --unverified
	os.WriteFile(recipeFile, []byte(strings.Join(strings.Split(read(), "\n")[:6], "\n")+"\n"), 0o644)
	release("1.5", true, false)
	out, err = e.try("recipes", "bump", "tool", "1.5")
	if err == nil || !strings.Contains(out, "--unverified") {
		t.Fatalf("an unverifiable bump was not refused:\n%s", out)
	}
	e.run("recipes", "bump", "tool", "1.5", "--unverified")
	if !strings.Contains(read(), `version = "1.5"`) {
		t.Fatal("--unverified bump did not take")
	}
}
