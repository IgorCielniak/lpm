package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// TestRecipeReleaseReport: lpm upgrade reports a newer upstream release of an
// archive recipe built into /opt (found through its GitHub source URL), says
// nothing for the same or an older release or a local revision of it, and
// never rebuilds it (a new release needs a new sha256).
func TestRecipeReleaseReport(t *testing.T) {
	for _, tool := range []string{"tar", "cc", "make", "pkg-config"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("needs %s", tool)
		}
	}
	var mu sync.Mutex
	tag := "v1.0"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/tool/releases/latest" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"tag_name": tag, "name": tag})
	}))
	defer srv.Close()
	setTag := func(s string) { mu.Lock(); tag = s; mu.Unlock() }

	e := newEnv(t, "LPM_GITHUB_API="+srv.URL)
	osr := filepath.Join(e.Root, "os-release")
	os.WriteFile(osr, []byte("ID=lfs\nNAME=\"Linux From Scratch\"\n"), 0o644)
	sys := filepath.Join(e.Root, "sys")
	e.vars = append(e.vars, "LPM_OS_RELEASE="+osr, "LPM_NATIVE=lfs", "LPM_OPT_ROOT="+sys, "LPM_BUILD_ROOT="+filepath.Join(e.Root, "build"))

	srcDir := filepath.Join(e.Root, "src", "tool-1.0")
	os.MkdirAll(srcDir, 0o755)
	os.WriteFile(filepath.Join(srcDir, "README"), []byte("tool\n"), 0o644)
	archive := filepath.Join(e.Root, "tool-1.0.tar.gz")
	if out, err := e.exec("tar", "-C", filepath.Dir(srcDir), "-czf", archive, "tool-1.0"); err != nil {
		t.Fatalf("tar: %v\n%s", err, out)
	}
	b, _ := os.ReadFile(archive)
	sum := sha256.Sum256(b)
	rdir := filepath.Join(e.Root, "etc", "recipes", "tool")
	os.MkdirAll(rdir, 0o755)
	writeRecipe := func(version string) {
		os.WriteFile(filepath.Join(rdir, "recipe.toml"), []byte(`version = "`+version+`"
source = "https://github.com/acme/tool/archive/refs/tags/v1.0.tar.gz"
sha256 = "`+hex.EncodeToString(sum[:])+`"
cache = "`+archive+`"
`), 0o644)
	}
	os.WriteFile(filepath.Join(rdir, "build.toml"), []byte(`steps = """
mkdir -p $DESTDIR$PREFIX/bin
printf '#!/bin/sh\necho tool\n' > $DESTDIR$PREFIX/bin/tool
chmod 755 $DESTDIR$PREFIX/bin/tool
"""
`), 0o644)
	writeRecipe("1.0")
	e.run("build", "--native", "recipe:tool", "-y")

	// the installed release is the newest: nothing to report
	out := e.run("upgrade", "--no-native")
	mustLack(t, out, "released")

	// a newer release: reported with what to change, not built
	setTag("v1.1")
	out = e.run("upgrade", "--no-native")
	mustContain(t, out, "github:acme/tool released 1.1")
	mustContain(t, out, filepath.Join(rdir, "recipe.toml"))
	out = e.run("upgrade", "--no-native", "--builds", "-y")
	mustContain(t, out, "released 1.1")
	if _, err := os.Stat(filepath.Join(sys, "opt", "tool", "1.1")); err == nil {
		t.Fatal("lpm upgrade --builds built a release the recipe does not name")
	}

	// an older or non-version tag, or a hold: nothing
	for _, tg := range []string{"v0.9", "nightly"} {
		setTag(tg)
		if out := e.run("upgrade", "--no-native"); strings.Contains(out, "released") {
			t.Fatalf("tag %s reported:\n%s", tg, out)
		}
	}
	setTag("v1.1")
	e.run("hold", "opt:tool")
	mustLack(t, e.run("upgrade", "--no-native"), "released")
	e.run("unhold", "opt:tool")

	// a local revision of the release (1.1-fix) is newer than 1.1
	writeRecipe("1.1-fix")
	e.run("build", "--native", "recipe:tool", "-y")
	mustLack(t, e.run("upgrade", "--no-native"), "released")
}

// TestMozillaReleaseReport: upstream = "mozilla:firefox" makes lpm upgrade read
// Mozilla's version list (product-details) and report a newer Firefox release.
func TestMozillaReleaseReport(t *testing.T) {
	for _, tool := range []string{"tar", "cc", "make", "pkg-config"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("needs %s", tool)
		}
	}
	var mu sync.Mutex
	latest := "162.0"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		json.NewEncoder(w).Encode(map[string]string{"LATEST_FIREFOX_VERSION": latest, "FIREFOX_ESR": "153.9.0esr", "FIREFOX_NIGHTLY": "164.0a1"})
	}))
	defer srv.Close()
	e := newEnv(t, "LPM_MOZILLA_PRODUCT_DETAILS="+srv.URL+"/1.0/firefox_versions.json")
	osr := filepath.Join(e.Root, "os-release")
	os.WriteFile(osr, []byte("ID=lfs\nNAME=\"Linux From Scratch\"\n"), 0o644)
	sys := filepath.Join(e.Root, "sys")
	e.vars = append(e.vars, "LPM_OS_RELEASE="+osr, "LPM_NATIVE=lfs", "LPM_OPT_ROOT="+sys, "LPM_BUILD_ROOT="+filepath.Join(e.Root, "build"))

	src := filepath.Join(e.Root, "src", "firefox")
	os.MkdirAll(src, 0o755)
	os.WriteFile(filepath.Join(src, "firefox"), []byte("#!/bin/sh\necho firefox\n"), 0o755)
	archive := filepath.Join(e.Root, "firefox-162.0.tar.xz")
	if out, err := e.exec("tar", "-C", filepath.Dir(src), "-czf", archive, "firefox"); err != nil {
		t.Fatalf("tar: %v\n%s", err, out)
	}
	b, _ := os.ReadFile(archive)
	sum := sha256.Sum256(b)
	rdir := filepath.Join(e.Root, "etc", "recipes", "firefox")
	os.MkdirAll(rdir, 0o755)
	os.WriteFile(filepath.Join(rdir, "recipe.toml"), []byte(`version = "162.0"
source = "https://archive.mozilla.org/pub/firefox/releases/162.0/linux-x86_64/en-US/firefox-162.0.tar.xz"
sha256 = "`+hex.EncodeToString(sum[:])+`"
cache = "`+archive+`"
upstream = "mozilla:firefox"
`), 0o644)
	os.WriteFile(filepath.Join(rdir, "build.toml"), []byte(`steps = """
install -Dm755 firefox $DESTDIR$PREFIX/bin/firefox
"""
`), 0o644)
	e.run("build", "--native", "recipe:firefox", "-y")

	mustLack(t, e.run("upgrade", "--no-native"), "released")
	mu.Lock()
	latest = "162.0.1"
	mu.Unlock()
	out := e.run("upgrade", "--no-native")
	mustContain(t, out, "Mozilla (firefox) released 162.0.1")
}
