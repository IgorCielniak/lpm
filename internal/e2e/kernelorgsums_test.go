package e2e

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// TestKernelOrgChecksums: checksums = "kernel.org:linux" checks a release
// against kernel.org's sha256sums.asc of its series, signed by the checksum
// autosigner (the real file and key, from internal/kernel/testdata): a
// tarball with another hash is refused, and so is a list whose signature
// does not verify.
func TestKernelOrgChecksums(t *testing.T) {
	key, err := os.ReadFile("../kernel/testdata/autosigner.pgp")
	if err != nil {
		t.Fatal(err)
	}
	asc, _ := os.ReadFile("../kernel/testdata/sha256sums-v7.x.asc")
	tampered := bytes.Replace(asc, []byte("ff01dcb449279d5b4cfccdb01fee639cf5ff1803f1749a77844dd33915422c49"), []byte(strings.Repeat("0", 64)), 1)
	var mu sync.Mutex // the server answers on its own goroutines, and the test changes what it serves
	serve := asc
	tarball := []byte("not the real linux-7.1.8")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v7.x/sha256sums.asc":
			mu.Lock()
			b := serve
			mu.Unlock()
			w.Write(b)
		case "/v7.x/linux-7.1.8.tar.xz":
			w.Write(tarball)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	e := newEnv(t, "LPM_KERNEL_CDN="+srv.URL)
	os.MkdirAll(filepath.Join(e.Root, "data", "kernel", "keys"), 0o755)
	os.WriteFile(filepath.Join(e.Root, "data", "kernel", "keys", "autosigner.pgp"), key, 0o644)
	rdir := filepath.Join(e.Root, "etc", "recipes", "linux-api-headers")
	os.MkdirAll(rdir, 0o755)
	old := []byte("7.1.7")
	sum := sha256.Sum256(old)
	os.WriteFile(filepath.Join(rdir, "recipe.toml"), []byte("version = \"7.1.7\"\nsource = \""+srv.URL+"/v7.x/linux-7.1.7.tar.xz\"\nsha256 = \""+hex.EncodeToString(sum[:])+"\"\ntarget = \"system\"\nchecksums = \"kernel.org:linux\"\n"), 0o644)
	os.WriteFile(filepath.Join(rdir, "build.toml"), []byte("steps = \"\"\"\ntrue\n\"\"\"\n"), 0o644)

	out, err := e.try("recipes", "bump", "linux-api-headers", "7.1.8")
	if err == nil {
		t.Fatalf("a tarball not in the signed list was taken:\n%s", out)
	}
	mustContain(t, out, "kernel.org's signed sha256sums.asc has no file with this hash")
	mustLack(t, out, "unsigned checksum list")
	mu.Lock()
	serve = tampered
	mu.Unlock()
	out, err = e.try("recipes", "bump", "linux-api-headers", "7.1.8")
	if err == nil {
		t.Fatalf("a list whose signature does not verify was taken:\n%s", out)
	}
	mustContain(t, out, "sha256sums.asc:")
	if b, _ := os.ReadFile(filepath.Join(rdir, "recipe.toml")); !bytes.Contains(b, []byte(`version = "7.1.7"`)) {
		t.Error("a refused bump changed the recipe")
	}
}
