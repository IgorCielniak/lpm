package hostcmd

import (
	"crypto/sha512"
	"encoding/hex"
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
