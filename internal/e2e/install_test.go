package e2e

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// TestInstallScript runs install.sh (with a test key in place of the
// release key) against a fake release: a good release installs; a forged
// signature, a tampered binary and an unsigned release do not.
func TestInstallScript(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("install.sh is for Linux")
	}
	if out, err := exec.Command("openssl", "version").Output(); err != nil || !strings.HasPrefix(string(out), "OpenSSL 3") {
		t.Skip("needs openssl 3 to check signatures")
	}
	asset := map[string]string{"amd64": "lpm-linux-amd64", "arm64": "lpm-linux-arm64", "386": "lpm-linux-386",
		"riscv64": "lpm-linux-riscv64", "arm": "lpm-linux-armv7"}[runtime.GOARCH]
	if asset == "" {
		t.Skip("no release build for " + runtime.GOARCH)
	}
	script, err := os.ReadFile("../../install.sh")
	if err != nil {
		t.Fatal(err)
	}
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	der, _ := x509.MarshalPKIXPublicKey(pub)
	pemKey := strings.TrimSpace(string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})))
	re := regexp.MustCompile(`(?s)PUBKEY='-----BEGIN PUBLIC KEY-----.*?-----END PUBLIC KEY-----'`)
	if !re.Match(script) {
		t.Fatal("install.sh: no PUBKEY block")
	}
	script = re.ReplaceAll(script, []byte("PUBKEY='"+pemKey+"'"))
	dir := t.TempDir()
	sh := filepath.Join(dir, "install.sh")
	os.WriteFile(sh, script, 0o755)

	bin, _ := os.ReadFile(lpmBin)
	type release map[string][]byte
	mk := func(bin []byte, signer ed25519.PrivateKey) release {
		sum := sha256.Sum256(bin)
		sums := []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), asset))
		r := release{asset: bin, "SHA256SUMS": sums}
		if signer != nil {
			r["SHA256SUMS.sig"] = ed25519.Sign(signer, sums)
		}
		return r
	}
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	tampered := mk(bin, key)
	tampered[asset] = append(append([]byte{}, bin...), 'x')
	cases := []struct {
		name   string
		rel    release
		env    []string
		wantOK bool
	}{
		{"good", mk(bin, key), nil, true},
		{"forged signature", mk(bin, other), nil, false},
		{"tampered binary", tampered, nil, false},
		{"unsigned", mk(bin, nil), nil, false},
		{"unsigned allowed", mk(bin, nil), []string{"LPM_ALLOW_UNSIGNED=1"}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if b, ok := c.rel[filepath.Base(r.URL.Path)]; ok && strings.HasPrefix(r.URL.Path, "/latest/download/") {
					w.Write(b)
					return
				}
				http.NotFound(w, r)
			}))
			defer srv.Close()
			home := t.TempDir()
			cmd := exec.Command("sh", sh)
			cmd.Env = append([]string{"HOME=" + home, "PATH=/usr/bin:/bin", "LPM_INSTALL_BASE=" + srv.URL}, c.env...)
			out, err := cmd.CombinedOutput()
			installed, _ := os.ReadFile(filepath.Join(home, ".local/bin/lpm"))
			ok := err == nil && len(installed) == len(bin)
			if ok != c.wantOK {
				t.Fatalf("installed=%v, want %v: %v\n%s", ok, c.wantOK, err, out)
			}
			if !c.wantOK && len(installed) > 0 {
				t.Fatal("a refused release left a binary behind")
			}
		})
	}
}
