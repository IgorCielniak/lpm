package e2e

import (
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

// TestBuildNativeForgeVerified: on LFS, lpm build --native github:owner/repo
// checks the release archive against the distributions before building: one
// Arch's PKGBUILD lists (by hash) is built and its build info says so; one no
// distribution lists stops the build (nothing installed), and --unverified
// builds it, saying so.
func TestBuildNativeForgeVerified(t *testing.T) {
	for _, tool := range []string{"tar", "cc", "make", "pkg-config"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("needs %s", tool)
		}
	}
	steps := map[string]string{".lpm-build.toml": "steps = \"\"\"\nmkdir -p $DESTDIR$PREFIX/bin\nprintf '#!/bin/sh\\necho tool\\n' > $DESTDIR$PREFIX/bin/tool\nchmod 755 $DESTDIR$PREFIX/bin/tool\n\"\"\"\n"}
	archives := map[string][]byte{"v1.2": tgz(t, "tool-1.2", steps), "v1.3": tgz(t, "tool-1.3", steps)}
	sum := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	var mu sync.Mutex
	tag := "v1.2"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		p := r.URL.Path
		switch {
		case p == "/repos/acme/tool/releases/latest":
			json.NewEncoder(w).Encode(map[string]any{"tag_name": tag, "name": tag})
		case p == "/repos/acme/tool":
			json.NewEncoder(w).Encode(map[string]any{"default_branch": "main", "name": "tool"})
		case p == "/repos/acme/tool/languages":
			w.Write([]byte("{}"))
		case strings.HasPrefix(p, "/codeload/acme/tool/tar.gz/"):
			if b, ok := archives[strings.TrimPrefix(p, "/codeload/acme/tool/tar.gz/")]; ok {
				w.Write(b)
				return
			}
			http.NotFound(w, r)
		case p == "/arch/tool/-/raw/1.2-1/PKGBUILD": // Arch has 1.2 only
			fmt.Fprintf(w, "pkgname=tool\npkgver=1.2\nsha256sums=('%s')\n", sum(archives["v1.2"]))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	e := newEnv(t, "LPM_GITHUB_API="+srv.URL, "LPM_GITHUB_CODELOAD="+srv.URL+"/codeload", "LPM_ARCH_PKG="+srv.URL+"/arch",
		"LPM_GENTOO_SEARCH="+srv.URL+"/gentoo-search", "LPM_GENTOO_REPO="+srv.URL+"/gentoo", "LPM_FEDORA_SRC="+srv.URL+"/fedora")
	osr := filepath.Join(e.Root, "os-release")
	os.WriteFile(osr, []byte("ID=lfs\nNAME=\"Linux From Scratch\"\n"), 0o644)
	sys := filepath.Join(e.Root, "sys")
	e.vars = append(e.vars, "LPM_OS_RELEASE="+osr, "LPM_NATIVE=lfs", "LPM_OPT_ROOT="+sys, "LPM_BUILD_ROOT="+filepath.Join(e.Root, "build"))

	out := e.run("build", "github:acme/tool", "--native", "-y")
	if _, err := os.Stat(filepath.Join(sys, "opt", "tool", "1.2", "bin", "tool")); err != nil {
		t.Fatalf("1.2 not installed:\n%s", out)
	}
	mustContain(t, out, "verified: SHA256 in Arch's PKGBUILD of tool (1.2-1)")
	mustContain(t, e.run("opt", "builds", "tool"), "SHA256 in Arch's PKGBUILD of tool (1.2-1)")

	// 1.3: no distribution lists it
	mu.Lock()
	tag = "v1.3"
	mu.Unlock()
	out, err := e.try("build", "github:acme/tool", "--native", "-y")
	if err == nil {
		t.Fatalf("an archive no distribution lists was built:\n%s", out)
	}
	mustContain(t, out, "no distribution (Arch, Gentoo, Fedora, the BLFS book) lists the archive of github:acme/tool v1.3")
	mustContain(t, out, sum(archives["v1.3"]))
	if _, err := os.Stat(filepath.Join(sys, "opt", "tool", "1.3")); err == nil {
		t.Fatal("1.3 was installed")
	}
	e.run("build", "github:acme/tool", "--native", "-y", "--unverified")
	if _, err := os.Stat(filepath.Join(sys, "opt", "tool", "1.3", "bin", "tool")); err != nil {
		t.Fatal("--unverified: 1.3 not installed")
	}
	mustContain(t, e.run("opt", "builds", "tool"), "no distribution lists it (sha256 "+sum(archives["v1.3"])+"), --unverified")
}
