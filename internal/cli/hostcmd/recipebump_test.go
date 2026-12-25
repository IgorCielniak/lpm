package hostcmd

import (
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"github.com/IgorCielniak/lpm/internal/cli"
	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/recipe"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCheckListed: Mozilla's SHA512SUMS names one firefox-V.tar.xz per
// language; the download URL's longest path suffix picks the right line.
func TestCheckListed(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "firefox-162.0.tar.xz")
	os.WriteFile(file, []byte("english"), 0o644)
	h := func(s string) string { x := sha512.Sum512([]byte(s)); return hex.EncodeToString(x[:]) }
	list := filepath.Join(dir, "SHA512SUMS")
	os.WriteFile(list, []byte(strings.Join([]string{
		h("german") + "  linux-x86_64/de/firefox-162.0.tar.xz",
		h("english") + "  linux-x86_64/en-US/firefox-162.0.tar.xz",
		h("mac") + "  mac/en-US/Firefox 162.0.dmg",
		"not a hash line",
	}, "\n")+"\n"), 0o644)
	u := "https://archive.mozilla.org/pub/firefox/releases/162.0/linux-x86_64/en-US/firefox-162.0.tar.xz"
	if algo, err := checkListed(list, u, file); err != nil || algo != "sha512" {
		t.Fatalf("en-US: %q %v", algo, err)
	}
	if _, err := checkListed(list, strings.Replace(u, "en-US", "de", 1), file); err == nil {
		t.Fatal("the German line matched the English file")
	}
	if _, err := checkListed(list, strings.Replace(u, "en-US", "fr", 1), file); err == nil || !strings.Contains(err.Error(), "does not name") {
		t.Fatalf("a file not in the list: %v", err)
	}
}

func TestCheckJSONListed(t *testing.T) {
	d := t.TempDir()
	f := filepath.Join(d, "claude")
	os.WriteFile(f, []byte("the binary"), 0o755)
	s := sha256.Sum256([]byte("the binary"))
	sum := hex.EncodeToString(s[:])
	manifest := `{"version":"2.1.350","platforms":{"linux-x64":{"checksum":"` + sum + `","size":10},"darwin-arm64":{"checksum":"` + strings.Repeat("a", 64) + `"}}}`
	if algo, err := checkJSONListed([]byte(manifest), f); err != nil || algo != "sha256" {
		t.Errorf("claude manifest: %v %v", algo, err)
	}
	zig := `{"0.17.1":{"aarch64-linux":{"tarball":"https://ziglang.org/download/0.17.1/zig-aarch64-linux-0.17.1.tar.xz","shasum":"` + sum + `","size":"10"}}}`
	if algo, err := checkJSONListed([]byte(zig), f); err != nil || algo != "sha256" {
		t.Errorf("ziglang.org index (shasum): %v %v", algo, err)
	}
	godl := `[{"version":"go1.27.6","stable":true,"files":[{"filename":"go1.27.6.linux-amd64.tar.gz","sha256":"` + strings.Repeat("b", 64) + `"}]}]`
	if _, err := checkJSONListed([]byte(godl), f); err == nil {
		t.Error("a list without the file's hash verified it")
	}
	if _, err := checkJSONListed([]byte(`{"version":"1"}`), f); err == nil {
		t.Error("a list without hashes verified it")
	}
	if _, err := checkJSONListed([]byte(`{"checksum": "`), f); err == nil {
		t.Error("broken JSON verified it")
	}
}

// TestBumpTargetsUnwritableCache: a recipe from another machine names that
// machine's source directory (/sources on the laptop): where it cannot be
// written (the phone), the new release is saved in lpm's cache instead.
func TestBumpTargetsUnwritableCache(t *testing.T) {
	cache := t.TempDir()
	a := app{&cli.App{Cfg: &config.Config{Paths: config.Paths{Cache: cache}}}}
	ok := t.TempDir()
	for _, c := range []struct{ cache, want string }{
		{filepath.Join(ok, "claude-code-2.1.357-linux-x64"), filepath.Join(ok, "claude-code-2.1.358-linux-x64")},
		{"/proc/lpm-test-unwritable/claude-code-2.1.357-linux-x64", filepath.Join(cache, "recipes", "claude-code", "claude")},
	} {
		rec := &recipe.Recipe{Name: "claude-code", Version: "2.1.357-2",
			Archive: recipe.Archive{URL: "https://x/claude-code-releases/2.1.357/linux-x64/claude", Cache: c.cache}}
		url, dest := a.bumpTargets(rec, "2.1.358")
		if url != "https://x/claude-code-releases/2.1.358/linux-x64/claude" || dest != c.want {
			t.Errorf("cache %s: %s %s, want %s", c.cache, url, dest, c.want)
		}
	}
}
