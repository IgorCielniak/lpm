package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestAutoDepends: a recipe build that links another recipe's library gets
// that recipe added to its depends by itself; lpm recipes depends reports
// and --apply adds what is missing (-n writes nothing).
func TestAutoDepends(t *testing.T) {
	for _, tool := range []string{"cc", "tar", "sh"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("needs %s", tool)
		}
	}
	srcs := map[string][]byte{
		"libfoo-1.0.tar.gz": tgz(t, "libfoo-1.0", map[string]string{"foo.c": "int foo(void) { return 42; }\n"}),
		"app-1.0.tar.gz":    tgz(t, "app-1.0", map[string]string{"main.c": "int foo(void);\nint main(void) { return foo() == 42 ? 0 : 1; }\n"}),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b, ok := srcs[strings.TrimPrefix(r.URL.Path, "/dl/")]; ok {
			w.Write(b)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	e := newEnv(t)
	osr := filepath.Join(e.Root, "os-release")
	os.WriteFile(osr, []byte("ID=lfs\nNAME=\"Linux From Scratch\"\nVERSION_ID=13.1\n"), 0o644)
	opt := filepath.Join(e.Root, "optroot")
	e.vars = append(e.vars, "LPM_OS_RELEASE="+osr, "LPM_NATIVE=lfs", "LPM_BUILD_ROOT="+filepath.Join(e.Root, "build"))
	write := func(name, steps string) {
		d := filepath.Join(e.Root, "etc", "recipes", name)
		os.MkdirAll(d, 0o755)
		sum := sha256.Sum256(srcs[name+"-1.0.tar.gz"])
		os.WriteFile(filepath.Join(d, "recipe.toml"), []byte(`version = "1.0"
source = "`+srv.URL+`/dl/`+name+`-1.0.tar.gz"
sha256 = "`+hex.EncodeToString(sum[:])+`"
`), 0o644)
		os.WriteFile(filepath.Join(d, "build.toml"), []byte("steps = \"\"\"\n"+steps+"\n\"\"\"\n"), 0o644)
	}
	write("libfoo", `mkdir -p $DESTDIR$PREFIX/lib
cc -shared -fPIC -Wl,-soname,libfoo.so.1 -o $DESTDIR$PREFIX/lib/libfoo.so.1 foo.c
ln -s libfoo.so.1 $DESTDIR$PREFIX/lib/libfoo.so`)
	write("app", `mkdir -p $DESTDIR$PREFIX/bin
cc -o $DESTDIR$PREFIX/bin/app main.c -L`+filepath.Join(opt, "usr/local/lib")+` -lfoo`)
	e.run("build", "--native", "recipe:libfoo", "-y")
	out := e.run("build", "--native", "recipe:app", "-y")
	mustContain(t, out, "recipe app: depends now also lists libfoo (libraries the build links)")
	rb, _ := os.ReadFile(filepath.Join(e.Root, "etc", "recipes", "app", "recipe.toml"))
	mustContain(t, string(rb), `depends = ["libfoo"]`)
	mustContain(t, e.run("recipes", "depends"), "every installed recipe build lists what it links")

	// a recipe whose depends was taken out again: reported, -n writes nothing, --apply adds it
	os.WriteFile(filepath.Join(e.Root, "etc", "recipes", "app", "recipe.toml"), []byte(strings.Replace(string(rb), "depends = [\"libfoo\"]\n", "", 1)), 0o644)
	out = e.run("recipes", "depends")
	mustContain(t, out, "app: links libfoo")
	mustContain(t, out, "+ depends: libfoo (linked, not listed)")
	out = e.dryCheck("recipes depends", []string{e.Root}, "recipes", "depends", "--apply")
	mustContain(t, out, "would add 1 dependency")
	mustContain(t, e.run("recipes", "depends", "--apply"), "1 recipe changed")
	rb, _ = os.ReadFile(filepath.Join(e.Root, "etc", "recipes", "app", "recipe.toml"))
	mustContain(t, string(rb), `depends = ["libfoo"]`)
	// libfoo links nothing of another recipe
	mustContain(t, e.run("recipes", "depends", "libfoo"), "libfoo: links no other recipe's build")
}
