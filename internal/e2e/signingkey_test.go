package e2e

import (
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

// TestSigningKeyURL: signing_key_url fetches the key from the project
// instead of the keyserver (whose copy is stale here); a key cached from
// before that no longer verifies is fetched once more; the pinned
// fingerprint stays the trust anchor (a key of another fingerprint fails).
func TestSigningKeyURL(t *testing.T) {
	fpr := strings.Repeat("AB12", 10)
	t11 := tgz(t, "tool-1.1", map[string]string{"v": "1.1\n"})
	var mu sync.Mutex
	keyserver, project := "KEY "+strings.Repeat("0", 40)+"\n", "KEY "+fpr+"\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasPrefix(r.URL.Path, "/vks/v1/by-fingerprint/"):
			w.Write([]byte(keyserver))
		case r.URL.Path == "/project/key.asc":
			w.Write([]byte(project))
		case r.URL.Path == "/dl/tool-1.1.tar.gz":
			w.Write(t11)
		case r.URL.Path == "/dl/tool-1.1.tar.gz.asc":
			w.Write([]byte("GOOD"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	e := newEnv(t, "LPM_KEYSERVER="+srv.URL)
	os.MkdirAll(filepath.Join(e.Root, "bin"), 0o755)
	// sqv: a good signature when the keyring holds the key it names
	os.WriteFile(filepath.Join(e.Root, "bin", "sqv"), []byte("#!/bin/sh\nk=$(sed -n 's/^KEY //p' \"$2\")\n[ \"$1\" = --keyring ] && [ \"$(cat \"$3\")\" = GOOD ] && [ -n \"$k\" ] || { echo bad signature >&2; exit 1; }\necho $k\n"), 0o755)
	dir := filepath.Join(e.Root, "etc", "recipes", "tool")
	os.MkdirAll(dir, 0o755)
	s0 := sha256.Sum256([]byte("old"))
	write := func(extra string) {
		os.WriteFile(filepath.Join(dir, "recipe.toml"), []byte(`version = "1.0"
source = "`+srv.URL+`/dl/tool-1.0.tar.gz"
sha256 = "`+hex.EncodeToString(s0[:])+`"
signature = "`+srv.URL+`/dl/tool-{version}.tar.gz.asc"
signing_key = "`+fpr+`"
`+extra), 0o644)
	}
	os.WriteFile(filepath.Join(dir, "build.toml"), []byte("steps = \"true\"\n"), 0o644)
	// the keyserver's copy is another key: refused
	write("")
	if out, err := e.try("recipes", "bump", "tool", "1.1"); err == nil || !strings.Contains(out, "not by "+fpr) {
		t.Fatalf("verified with the keyserver's other key:\n%s", out)
	}
	// from the project: verified
	write(`signing_key_url = "` + srv.URL + `/project/key.asc"` + "\n")
	if out, err := e.try("recipes", "bump", "tool", "1.1"); err != nil || !strings.Contains(out, "OpenPGP signature by "+fpr) {
		t.Fatalf("signing_key_url: %v\n%s", err, out)
	}
	// a cached key that no longer verifies is fetched again (the project renewed it)
	write("")
	os.WriteFile(filepath.Join(e.Root, "data", "keys", fpr+".asc"), []byte("KEY "+strings.Repeat("9", 40)+"\n"), 0o644)
	mu.Lock()
	keyserver = "KEY " + fpr + "\n"
	mu.Unlock()
	b, _ := os.ReadFile(filepath.Join(dir, "recipe.toml"))
	os.WriteFile(filepath.Join(dir, "recipe.toml"), []byte(strings.Replace(string(b), `version = "1.0"`, `version = "1.0"`, 1)), 0o644)
	if out, err := e.try("recipes", "bump", "tool", "1.1"); err != nil || !strings.Contains(out, "OpenPGP signature by "+fpr) {
		t.Fatalf("a stale cached key was not fetched again: %v\n%s", err, out)
	}
	// signature_policy = "sha1-bindings" reaches sqv as its crypto policy
	os.WriteFile(filepath.Join(e.Root, "bin", "sqv"), []byte("#!/bin/sh\ngrep -q 'sha1.second_preimage_resistance = \"always\"' \"$SEQUOIA_CRYPTO_POLICY\" || { echo SHA1 is not considered secure >&2; exit 1; }\necho "+fpr+"\n"), 0o755)
	write("")
	if out, err := e.try("recipes", "bump", "tool", "1.1"); err == nil || !strings.Contains(out, "SHA1 is not considered secure") {
		t.Fatalf("verified without the policy:\n%s", out)
	}
	write(`signature_policy = "sha1-bindings"` + "\n")
	if out, err := e.try("recipes", "bump", "tool", "1.1"); err != nil {
		t.Fatalf("sha1-bindings: %v\n%s", err, out)
	}
	write(`signature_policy = "anything"` + "\n")
	if out, err := e.try("recipes", "check", "tool"); err == nil {
		t.Fatalf("an unknown signature_policy was accepted:\n%s", out)
	}
	// signing_key_url needs the fingerprint
	os.WriteFile(filepath.Join(dir, "recipe.toml"), []byte(`version = "1.0"
source = "`+srv.URL+`/dl/tool-1.0.tar.gz"
sha256 = "`+hex.EncodeToString(s0[:])+`"
signing_key_url = "`+srv.URL+`/project/key.asc"
`), 0o644)
	if out, err := e.try("recipes", "check", "tool"); err == nil {
		t.Fatalf("signing_key_url without signing_key was accepted:\n%s", out)
	}
}
