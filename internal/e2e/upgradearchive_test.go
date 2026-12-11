package e2e

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// tgz makes a .tar.gz with dir/NAME = content for each entry.
func tgz(t *testing.T, dir string, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	tw.WriteHeader(&tar.Header{Name: dir + "/", Typeflag: tar.TypeDir, Mode: 0o755})
	for n, c := range files {
		tw.WriteHeader(&tar.Header{Name: dir + "/" + n, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(c))})
		tw.Write([]byte(c))
	}
	tw.Close()
	gz.Close()
	return b.Bytes()
}

// TestUpgradeBuildsArchiveRecipe: lpm upgrade --builds moves a verifiable
// archive recipe (signed checksum list) to the new release and builds it; a
// build that fails puts the recipe back, and a bad signature builds nothing.
func TestUpgradeBuildsArchiveRecipe(t *testing.T) {
	for _, tool := range []string{"tar", "cc", "make", "pkg-config"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("needs %s", tool)
		}
	}
	const fpr = "14F26682D0916CDD81E37B6D61B7B526D98F0353"
	var mu sync.Mutex
	files := map[string][]byte{}
	sigOK := map[string]bool{}
	latest := "1.0"
	release := func(v string, good bool, broken bool) {
		content := map[string]string{"version": v + "\n"}
		if broken {
			content = map[string]string{"README": "no version file\n"}
		}
		tar := tgz(t, "tool-"+v, content)
		s := sha256.Sum256(tar)
		mu.Lock()
		defer mu.Unlock()
		files["/pub/tool/"+v+"/tool-"+v+".tar.gz"] = tar
		files["/pub/tool/"+v+"/SHA256SUMS"] = []byte(fmt.Sprintf("%s  tool-%s.tar.gz\n", hex.EncodeToString(s[:]), v))
		sigOK[v] = good
		latest = v
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/vks/v1/by-fingerprint/"+fpr:
			w.Write([]byte("KEY " + fpr))
		case r.URL.Path == "/product-details.json":
			json.NewEncoder(w).Encode(map[string]string{"LATEST_FIREFOX_VERSION": latest})
		case strings.HasSuffix(r.URL.Path, "/SHA256SUMS.asc"):
			if sigOK[strings.Split(r.URL.Path, "/")[3]] {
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
	osr := filepath.Join(e.Root, "os-release")
	os.WriteFile(osr, []byte("ID=lfs\nNAME=\"Linux From Scratch\"\n"), 0o644)
	sys := filepath.Join(e.Root, "sys")
	e.vars = append(e.vars, "LPM_OS_RELEASE="+osr, "LPM_NATIVE=lfs", "LPM_OPT_ROOT="+sys, "LPM_BUILD_ROOT="+filepath.Join(e.Root, "build"))
	os.MkdirAll(filepath.Join(e.Root, "bin"), 0o755)
	os.WriteFile(filepath.Join(e.Root, "bin", "sqv"), []byte("#!/bin/sh\n[ \"$1\" = --keyring ] && grep -q '^KEY "+fpr+"$' \"$2\" && [ \"$(cat \"$3\")\" = GOOD ] && [ -f \"$4\" ] || { echo bad signature >&2; exit 1; }\necho "+fpr+"\n"), 0o755)

	sources := filepath.Join(e.Root, "sources")
	os.MkdirAll(sources, 0o755)
	release("1.0", true, false)
	os.WriteFile(filepath.Join(sources, "tool-1.0.tar.gz"), files["/pub/tool/1.0/tool-1.0.tar.gz"], 0o644)
	s0 := sha256.Sum256(files["/pub/tool/1.0/tool-1.0.tar.gz"])
	rdir := filepath.Join(e.Root, "etc", "recipes", "tool")
	os.MkdirAll(rdir, 0o755)
	recipeFile := filepath.Join(rdir, "recipe.toml")
	os.WriteFile(recipeFile, []byte(`version = "1.0"
source = "`+srv.URL+`/pub/tool/1.0/tool-1.0.tar.gz"
sha256 = "`+hex.EncodeToString(s0[:])+`"
cache = "`+filepath.Join(sources, "tool-1.0.tar.gz")+`"
upstream = "mozilla:firefox"
checksums = "`+srv.URL+`/pub/tool/{version}/SHA256SUMS"
signature = "`+srv.URL+`/pub/tool/{version}/SHA256SUMS.asc"
signing_key = "`+fpr+`"
`), 0o644)
	// the steps fail when the tarball has no version file
	os.WriteFile(filepath.Join(rdir, "build.toml"), []byte(`steps = """
v=$(cat version)
mkdir -p $DESTDIR$PREFIX/bin
printf '#!/bin/sh\necho %s\n' "$v" > $DESTDIR$PREFIX/bin/tool
chmod 755 $DESTDIR$PREFIX/bin/tool
"""
`), 0o644)
	read := func() string { b, _ := os.ReadFile(recipeFile); return string(b) }
	current := func() string { l, _ := os.Readlink(filepath.Join(sys, "opt", "tool", "current")); return l }
	e.run("build", "--native", "recipe:tool", "-y")

	// a signed release: reported, then built by --builds
	release("1.1", true, false)
	mustContain(t, e.run("upgrade", "--no-native"), "sudo lpm upgrade --builds tool")
	out := e.run("upgrade", "--no-native", "--builds", "-y")
	if current() != "1.1" || !strings.Contains(read(), `version = "1.1"`) {
		t.Fatalf("--builds did not build 1.1 (current %q):\n%s", current(), out)
	}
	if got, _ := e.exec(filepath.Join(sys, "usr", "local", "bin", "tool")); strings.TrimSpace(got) != "1.1" {
		t.Fatalf("tool says %q", got)
	}

	// a release whose build fails: the recipe goes back, 1.1 stays current
	release("1.2", true, true)
	out, _ = e.try("upgrade", "--no-native", "--builds", "-y")
	if current() != "1.1" || !strings.Contains(read(), `version = "1.1"`) {
		t.Fatalf("a failed build changed things (current %q):\n%s\nrecipe:\n%s", current(), out, read())
	}
	mustContain(t, out, "points at 1.1 again")

	// a bad signature: nothing is built, the recipe stays
	release("1.3", false, false)
	out, _ = e.try("upgrade", "--no-native", "--builds", "-y")
	if current() != "1.1" || !strings.Contains(read(), `version = "1.1"`) {
		t.Fatalf("a bad signature was built (current %q):\n%s", current(), out)
	}
	mustContain(t, out, "signature")
}
