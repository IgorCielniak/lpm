package e2e

import (
	"crypto/sha512"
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

// TestRecipesNewAndAudit: lpm recipes new downloads an archive, finds it by
// hash in Gentoo (only packages with the recipe's name; the search is fuzzy)
// and writes a verified recipe with checksums and a release source; a file no
// distribution lists is refused without --unverified. lpm recipes audit finds
// the lines a recipe lacks and --apply adds them.
func TestRecipesNewAndAudit(t *testing.T) {
	var mu sync.Mutex
	files := map[string][]byte{}
	manifests := map[string]string{}
	fedora := map[string]string{}
	sha := func(b []byte) string { s := sha512.Sum512(b); return hex.EncodeToString(s[:]) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		p := r.URL.Path
		switch {
		case p == "/search":
			// fuzzy, like packages.gentoo.org: similar names too
			fmt.Fprintf(w, `<a href="/packages/app-misc/toolkit">toolkit</a> <a href="/packages/app-misc/tool">tool</a> <a href="/packages/dev-util/tool">tool</a>`)
		case strings.HasPrefix(p, "/gentoo/") && strings.HasSuffix(p, "/Manifest"):
			w.Write([]byte(manifests[strings.TrimSuffix(strings.TrimPrefix(p, "/gentoo/"), "/Manifest")]))
		case strings.HasPrefix(p, "/fedora/"):
			pkg := strings.Split(strings.TrimPrefix(p, "/fedora/"), "/")[0]
			if s, ok := fedora[pkg]; ok {
				w.Write([]byte(s))
				return
			}
			http.NotFound(w, r)
		default:
			if b, ok := files[p]; ok {
				w.Write(b)
				return
			}
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	e := newEnv(t, "LPM_GENTOO_REPO="+srv.URL+"/gentoo", "LPM_FEDORA_SRC="+srv.URL+"/fedora", "LPM_GENTOO_SEARCH="+srv.URL+"/search")
	tool := tgz(t, "tool-2.3", map[string]string{"x": "1\n"})
	other := tgz(t, "other-1.0", map[string]string{"y": "1\n"})
	mu.Lock()
	files["/dl/tool-2.3.tar.xz"] = tool
	files["/dl/other-1.0.tar.gz"] = other
	manifests["app-misc/toolkit"] = fmt.Sprintf("DIST tool-2.3.tar.xz %d SHA512 %s\n", len(tool), sha(tool)) // wrong package, not asked
	manifests["dev-util/tool"] = fmt.Sprintf("DIST tool-2.3.tar.xz %d SHA512 %s\n", len(tool), sha(tool))
	fedora["tool"] = fmt.Sprintf("SHA512 (tool-2.3.tar.xz) = %s\n", sha(tool))
	mu.Unlock()

	out := e.run("recipes", "new", "tool", srv.URL+"/dl/tool-2.3.tar.xz")
	rf := filepath.Join(e.Root, "etc", "recipes", "tool", "recipe.toml")
	b, err := os.ReadFile(rf)
	if err != nil {
		t.Fatalf("no recipe written:\n%s", out)
	}
	rec := string(b)
	for _, want := range []string{`version = "2.3"`, `checksums = "gentoo:dev-util/tool"`, `upstream = "gentoo:dev-util/tool"`,
		`verified = "SHA512 in Gentoo's Manifest for dev-util/tool (as tool-2.3.tar.xz) (`, `source = "` + srv.URL + `/dl/tool-2.3.tar.xz"`} {
		mustContain(t, rec, want)
	}
	mustLack(t, rec, "toolkit")
	mustContain(t, out, "fedora:tool: SHA512 in Fedora's sources for tool")
	mustContain(t, e.run("recipes", "check", "tool"), "tool 2.3")
	if _, err := e.try("recipes", "new", "tool", srv.URL+"/dl/tool-2.3.tar.xz"); err == nil {
		t.Error("overwrote an existing recipe")
	}

	// nobody lists other-1.0: refused, nothing written; --unverified writes it
	out, err = e.try("recipes", "new", "other", srv.URL+"/dl/other-1.0.tar.gz")
	if err == nil || !strings.Contains(out, "--unverified") {
		t.Fatalf("unverified file accepted:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(e.Root, "etc", "recipes", "other")); err == nil {
		t.Fatal("a recipe was written for an unverified file")
	}
	e.run("recipes", "new", "other", srv.URL+"/dl/other-1.0.tar.gz", "--unverified")

	// audit: other lacks everything; once Fedora lists it, --apply adds checksums
	// a recipe named differently from its source file is found by the file's name
	out = e.run("recipes", "new", "tool-gir", srv.URL+"/dl/tool-2.3.tar.xz")
	mustContain(t, out, `checksums = "gentoo:dev-util/tool"`)

	out, err = e.try("recipes", "audit")
	if err == nil {
		t.Fatalf("audit found nothing:\n%s", out)
	}
	mustContain(t, out, "other 1.0: no checksums or signature")
	mustContain(t, out, "no distribution lists this file")
	// Fedora lists another release of it only: an unconfirmed suggestion, not applied
	mu.Lock()
	fedora["other"] = fmt.Sprintf("SHA512 (other-1.1.tar.gz) = %s\n", sha([]byte("newer")))
	mu.Unlock()
	out, _ = e.try("recipes", "audit", "other", "--apply")
	mustContain(t, out, "fedora:other (unconfirmed): Fedora's sources for other lists other-1.1.tar.gz, not this file")
	b0, _ := os.ReadFile(filepath.Join(e.Root, "etc", "recipes", "other", "recipe.toml"))
	mustLack(t, string(b0), "checksums")
	mu.Lock()
	fedora["other"] = fmt.Sprintf("SHA512 (other-1.0.tar.gz) = %s\n", sha(other))
	mu.Unlock()
	out, _ = e.try("recipes", "audit", "other")
	mustContain(t, out, `+ checksums = "fedora:other"`)
	// -n with --apply shows the change and writes nothing
	out, _ = e.try("recipes", "audit", "other", "--apply", "-n")
	mustContain(t, out, "would be fixed (dry run: nothing written)")
	mustLack(t, out, "added to")
	b, _ = os.ReadFile(filepath.Join(e.Root, "etc", "recipes", "other", "recipe.toml"))
	mustLack(t, string(b), "checksums")
	e.run("recipes", "audit", "other", "--apply")
	b, _ = os.ReadFile(filepath.Join(e.Root, "etc", "recipes", "other", "recipe.toml"))
	mustContain(t, string(b), `checksums = "fedora:other"`)
	mustContain(t, e.run("recipes", "check", "other"), "other 1.0")
}
