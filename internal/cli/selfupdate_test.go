package cli

import (
	"runtime"
	"strings"
	"testing"
)

func TestAssetNameMatchesMakefile(t *testing.T) {
	n := assetName()
	if !strings.HasPrefix(n, "getod-"+runtime.GOOS+"-") {
		t.Fatal(n)
	}
}

func TestSumFor(t *testing.T) {
	listing := []byte("aaaa  other\n" + strings.Repeat("ab", 32) + "  getod-linux-amd64\n" + strings.Repeat("cd", 32) + " *getod-linux-arm64\n")
	if sumFor(listing, "getod-linux-amd64") != strings.Repeat("ab", 32) || sumFor(listing, "getod-linux-arm64") != strings.Repeat("cd", 32) {
		t.Fatal("sumFor")
	}
	if sumFor(listing, "missing") != "" {
		t.Fatal("missing")
	}
}
