package e2e

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// fakeGitHub serves one release of IgorCielniak/lpm the way GitHub's API
// and download URLs do.
type fakeGitHub struct {
	srv    *httptest.Server
	files  map[string][]byte // asset name → content
	tag    string
	signed bool
}

func newFakeGitHub(t *testing.T, tag string, bin []byte, key ed25519.PrivateKey) *fakeGitHub {
	g := &fakeGitHub{files: map[string][]byte{}, tag: tag, signed: key != nil}
	name := "lpm-linux-" + runtime.GOARCH
	if runtime.GOARCH == "arm" {
		name += "v7"
	}
	g.files[name] = bin
	sum := sha256.Sum256(bin)
	sums := []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), name))
	g.files["SHA256SUMS"] = sums
	if key != nil {
		g.files["SHA256SUMS.sig"] = ed25519.Sign(key, sums)
	}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/IgorCielniak/lpm/releases/latest":
			type asset struct {
				Name string `json:"name"`
				URL  string `json:"browser_download_url"`
				Size int    `json:"size"`
			}
			var as []asset
			for n, b := range g.files {
				as = append(as, asset{n, g.srv.URL + "/dl/" + n, len(b)})
			}
			json.NewEncoder(w).Encode(map[string]any{"tag_name": g.tag, "name": g.tag, "assets": as})
		default:
			if b, ok := g.files[filepath.Base(r.URL.Path)]; ok && filepath.Dir(r.URL.Path) == "/dl" {
				w.Write(b)
				return
			}
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(g.srv.Close)
	return g
}

// TestSelfUpdateSigned: a release signed with a trusted key replaces the
// binary; a bad signature, an untrusted key or no signature does not.
func TestSelfUpdateSigned(t *testing.T) {
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	trusted := "LPM_RELEASE_KEYS=" + base64.StdEncoding.EncodeToString(pub)
	newBin, _ := os.ReadFile(lpmBin)

	install := func(t *testing.T, e *env) string {
		dst := filepath.Join(e.Root, "lpm")
		os.WriteFile(dst, append([]byte{}, newBin...), 0o755)
		return dst
	}
	cases := []struct {
		name   string
		key    ed25519.PrivateKey
		args   []string
		wantOK bool
	}{
		{"signed", key, nil, true},
		{"untrusted key", other, nil, false},
		{"unsigned", nil, nil, false},
		{"unsigned allowed", nil, []string{"--allow-unsigned"}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := newFakeGitHub(t, "v9.9.9", newBin, c.key)
			e := newEnv(t, trusted, "LPM_GITHUB_API="+g.srv.URL)
			exe := install(t, e)
			out, err := e.exec(exe, append([]string{"self-update", "-y"}, c.args...)...)
			_, statErr := os.Stat(exe + ".old")
			replaced := statErr == nil
			if c.wantOK && (err != nil || !replaced) {
				t.Fatalf("self-update failed: %v\n%s", err, out)
			}
			if !c.wantOK && (err == nil || replaced) {
				t.Fatalf("self-update accepted the release:\n%s", out)
			}
			t.Log(out)
		})
	}
}
