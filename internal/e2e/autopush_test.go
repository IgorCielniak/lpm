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

// TestAutoPushRecipes: after a successful build from a recipe, lpm pushes
// the recipes when every changed recipe is built at its version and works;
// a recipe changed but not built yet, an uncommitted change, a failed build
// or lpm.autopush=false keep them local.
func TestAutoPushRecipes(t *testing.T) {
	for _, tool := range []string{"git", "tar", "sh"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("needs %s", tool)
		}
	}
	srcs := map[string][]byte{}
	for _, v := range []string{"1.0", "1.1", "2.0"} {
		srcs["a-"+v+".tar.gz"] = tgz(t, "a-"+v, map[string]string{"v": v + "\n"})
		srcs["b-"+v+".tar.gz"] = tgz(t, "b-"+v, map[string]string{"v": v + "\n"})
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
	e.vars = append(e.vars, "LPM_OS_RELEASE="+osr, "LPM_NATIVE=lfs", "LPM_BUILD_ROOT="+filepath.Join(e.Root, "build"))
	rdir := filepath.Join(e.Root, "etc", "recipes")
	write := func(name, ver, steps string) {
		d := filepath.Join(rdir, name)
		os.MkdirAll(d, 0o755)
		s := sha256.Sum256(srcs[name+"-"+ver+".tar.gz"])
		os.WriteFile(filepath.Join(d, "recipe.toml"), []byte(`version = "`+ver+`"
source = "`+srv.URL+`/dl/`+name+`-`+ver+`.tar.gz"
sha256 = "`+hex.EncodeToString(s[:])+`"
`), 0o644)
		os.WriteFile(filepath.Join(d, "build.toml"), []byte("steps = \"\"\"\n"+steps+"\n\"\"\"\n"), 0o644)
	}
	ok := "mkdir -p $DESTDIR$PREFIX/bin && cp v $DESTDIR$PREFIX/bin/NAME-v"
	write("a", "1.0", strings.ReplaceAll(ok, "NAME", "a"))
	write("b", "1.0", strings.ReplaceAll(ok, "NAME", "b"))
	bare := filepath.Join(t.TempDir(), "recipes.git")
	if out, err := exec.Command("git", "init", "-q", "--bare", bare).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	remote := func() string {
		out, _ := exec.Command("git", "-C", bare, "log", "--format=%s", "main").CombinedOutput()
		return string(out)
	}
	e.run("recipes", "repo", "init")
	e.run("recipes", "repo", "remote", bare)
	// the first push needs every recipe built: a is, b is not yet
	out := e.run("build", "--native", "recipe:a", "-y")
	mustContain(t, out, "recipes not pushed: recipe b 1.0 is not built yet")
	out = e.run("build", "--native", "recipe:b", "-y")
	mustContain(t, out, "recipes pushed to "+bare)
	mustContain(t, remote(), "the recipes of this machine")

	// a bumped (committed) but not built: building b does not push it
	write("a", "1.1", strings.ReplaceAll(ok, "NAME", "a"))
	exec.Command("git", "-C", rdir, "commit", "-qam", "a: 1.1 by hand").Run()
	exec.Command("git", "-C", rdir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qam", "a: 1.1 by hand").Run()
	out = e.run("build", "--native", "recipe:b", "-y", "--rebuild")
	mustContain(t, out, "recipe a 1.1 is not built yet (1.0 is)")
	mustLack(t, remote(), "a: 1.1 by hand")
	// built: pushed
	out = e.run("build", "--native", "recipe:a", "-y")
	mustContain(t, out, "recipes pushed")
	mustContain(t, remote(), "a: 1.1 by hand")

	// an uncommitted change: not pushed
	os.WriteFile(filepath.Join(rdir, "b", "notes.txt"), []byte("x"), 0o644)
	out = e.run("build", "--native", "recipe:a", "-y", "--rebuild")
	mustContain(t, out, "the repository has uncommitted changes")
	os.Remove(filepath.Join(rdir, "b", "notes.txt"))

	// a failed build pushes nothing
	write("b", "2.0", "exit 1")
	exec.Command("git", "-C", rdir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qam", "b: 2.0 broken").Run()
	if out, err := e.try("build", "--native", "recipe:b", "-y"); err == nil {
		t.Fatalf("the broken build succeeded:\n%s", out)
	} else {
		mustLack(t, out, "recipes pushed")
	}
	mustLack(t, remote(), "b: 2.0 broken")

	// turned off
	write("b", "1.0", strings.ReplaceAll(ok, "NAME", "b"))
	exec.Command("git", "-C", rdir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qam", "b: back to 1.0").Run()
	exec.Command("git", "-C", rdir, "config", "lpm.autopush", "false").Run()
	out = e.run("build", "--native", "recipe:b", "-y", "--rebuild")
	mustLack(t, out, "recipes pushed")
	mustLack(t, remote(), "b: back to 1.0")
}
