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
	"testing"
)

// TestNewReleaseSources: upstream = "version:URL" (a plain-text latest
// file), "golang:" (go.dev's list) and "crates:NAME" (crates.io) report new
// releases; a bump is verified against a JSON checksum list (a manifest
// naming files by platform: the hash identifies the file) and refused when
// the list lacks the download's hash.
func TestNewReleaseSources(t *testing.T) {
	t10 := tgz(t, "tool-1.0", map[string]string{"v": "1.0\n"})
	t11 := tgz(t, "tool-1.1", map[string]string{"v": "1.1\n"})
	h := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	manifestHash := h(t11)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dl/1.0/linux-x64/tool-1.0.tar.gz":
			w.Write(t10)
		case "/dl/1.1/linux-x64/tool-1.1.tar.gz":
			w.Write(t11)
		case "/dl/latest":
			w.Write([]byte("1.1\n"))
		case "/dl/1.1/manifest.json":
			fmt.Fprintf(w, `{"version":"1.1","platforms":{"linux-x64":{"checksum":"%s"},"darwin-arm64":{"checksum":"%s"}}}`, manifestHash, strings.Repeat("c", 64))
		case "/go":
			w.Write([]byte(`[{"version":"go1.27.6","stable":true},{"version":"go1.28rc1","stable":false},{"version":"go1.26.9","stable":true}]`))
		case "/crates/tool":
			w.Write([]byte(`{"crate":{"name":"tool","max_stable_version":"1.1.0","max_version":"1.2.0-beta"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	e := newEnv(t, "LPM_GOLANG_DL="+srv.URL+"/go", "LPM_CRATES_API="+srv.URL+"/crates")
	osr := filepath.Join(e.Root, "os-release")
	os.WriteFile(osr, []byte("ID=lfs\nNAME=\"Linux From Scratch\"\nVERSION_ID=13.1\n"), 0o644)
	e.vars = append(e.vars, "LPM_OS_RELEASE="+osr, "LPM_NATIVE=lfs", "LPM_BUILD_ROOT="+filepath.Join(e.Root, "build"))
	write := func(name, version, upstream string) {
		d := filepath.Join(e.Root, "etc", "recipes", name)
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, "recipe.toml"), []byte(`version = "`+version+`"
source = "`+srv.URL+`/dl/`+version+`/linux-x64/tool-`+version+`.tar.gz"
sha256 = "`+h(t10)+`"
checksums = "`+srv.URL+`/dl/{version}/manifest.json"
upstream = "`+upstream+`"
`), 0o644)
		os.WriteFile(filepath.Join(d, "build.toml"), []byte("steps = \"mkdir -p $DESTDIR$PREFIX/bin && cp v $DESTDIR$PREFIX/bin/tool-v\"\n"), 0o644)
	}
	write("tool", "1.0", "version:"+srv.URL+"/dl/latest")
	e.run("build", "--native", "recipe:tool", "-y")
	mustContain(t, e.run("upgrade", "--no-native"), "tool (/opt build from a recipe): 1.0 installed, "+srv.URL+"/dl/latest released 1.1")
	out := e.run("recipes", "bump", "tool")
	mustContain(t, out, "sha256 from an unsigned checksum list")
	b, _ := os.ReadFile(filepath.Join(e.Root, "etc", "recipes", "tool", "recipe.toml"))
	mustContain(t, string(b), `version = "1.1"`)

	// the manifest lacks the download's hash: refused
	manifestHash = strings.Repeat("d", 64)
	write("tool2", "1.0", "version:"+srv.URL+"/dl/latest")
	if out, err := e.try("recipes", "bump", "tool2"); err == nil || !strings.Contains(out, "no entry with the download's hash") {
		t.Fatalf("bumped against a manifest without its hash:\n%s", out)
	}
	// go.dev and crates.io as release sources (stable versions only)
	write("gotool", "1.0", "golang:")
	write("crate", "1.0", "crates:tool")
	out = e.run("recipes", "check", "gotool", "crate")
	for _, n := range []string{"gotool", "crate"} {
		os.MkdirAll(filepath.Join(e.Root, "optroot", "opt", n, "1.0", "bin"), 0o755)
		os.WriteFile(filepath.Join(e.Root, "optroot", "opt", n, "1.0", "bin", n), []byte("#!/bin/sh\n"), 0o755)
		os.WriteFile(filepath.Join(e.Root, "optroot", "opt", n, "1.0", "BUILD-INFO"), []byte("origin   recipe:"+n+"\nref      1.0\n"), 0o644)
		e.run("opt", "switch", n, "1.0")
	}
	out = e.run("upgrade", "--no-native")
	mustContain(t, out, "gotool (/opt build from a recipe): 1.0 installed, go.dev released 1.27.6")
	mustContain(t, out, "crate (/opt build from a recipe): 1.0 installed, crates.io (tool) released 1.1.0")
	mustLack(t, out, "1.28rc1")
	mustLack(t, out, "1.2.0-beta")
}
