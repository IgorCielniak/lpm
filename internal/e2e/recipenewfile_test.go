package e2e

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

// TestRecipeNewFile: lpm recipes new NAME URL --file F takes this machine's
// copy of the archive instead of a download: looked up by hash in the
// distributions like a download (a copy no distribution lists is refused),
// recorded as the recipe's cache, and the URL is not fetched.
func TestRecipeNewFile(t *testing.T) {
	good := tgz(t, "tool-1.0", map[string]string{"x": "1\n"})
	bad := tgz(t, "tool-1.0", map[string]string{"x": "changed\n"})
	var fetched atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dl/tool-1.0.tar.gz":
			fetched.Add(1)
			w.Write(good)
		case "/fedora/tool/raw/rawhide/f/sources":
			fmt.Fprintf(w, "SHA512 (tool-1.0.tar.gz) = %s\n", sha512hex(good))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	e := newEnv(t, "LPM_FEDORA_SRC="+srv.URL+"/fedora", "LPM_GENTOO_SEARCH="+srv.URL+"/nothing", "LPM_NATIVE=lfs")
	src := t.TempDir()
	local := filepath.Join(src, "tool-1.0.tar.gz")
	os.WriteFile(local, bad, 0o644)
	if out, err := e.try("recipes", "new", "tool", srv.URL+"/dl/tool-1.0.tar.gz", "--file", local); err == nil {
		t.Errorf("a copy no distribution lists was taken:\n%s", out)
	} else {
		mustContain(t, out, "no distribution (Gentoo, Fedora, the BLFS book) lists tool-1.0.tar.gz with this hash")
	}
	os.WriteFile(local, good, 0o644)
	other := filepath.Join(src, "other-1.0.tar.gz")
	os.WriteFile(other, good, 0o644)
	if out, err := e.try("recipes", "new", "tool", srv.URL+"/dl/tool-1.0.tar.gz", "--file", other); err == nil {
		t.Errorf("a file of another name was taken:\n%s", out)
	}
	out := e.run("recipes", "new", "tool", srv.URL+"/dl/tool-1.0.tar.gz", "--file", local)
	mustContain(t, out, "fedora:tool")
	rec, _ := os.ReadFile(filepath.Join(e.Root, "etc", "recipes", "tool", "recipe.toml"))
	mustContain(t, string(rec), `cache = "`+local+`"`)
	mustContain(t, string(rec), `checksums = "fedora:tool"`)
	if n := fetched.Load(); n != 0 {
		t.Errorf("the URL was fetched %d times", n)
	}
	if _, err := os.Stat(local); err != nil {
		t.Error("the local copy is gone")
	}
}
