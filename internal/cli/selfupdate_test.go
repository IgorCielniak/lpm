package cli

import (
	"runtime"
	"strings"
	"testing"
)

func TestAssetNameMatchesMakefile(t *testing.T) {
	n := assetName()
	if !strings.HasPrefix(n, "lpm-"+runtime.GOOS+"-") {
		t.Fatal(n)
	}
}

func TestSumFor(t *testing.T) {
	listing := []byte("aaaa  other\n" + strings.Repeat("ab", 32) + "  lpm-linux-amd64\n" + strings.Repeat("cd", 32) + " *lpm-linux-arm64\n")
	if sumFor(listing, "lpm-linux-amd64") != strings.Repeat("ab", 32) || sumFor(listing, "lpm-linux-arm64") != strings.Repeat("cd", 32) {
		t.Fatal("sumFor")
	}
	if sumFor(listing, "missing") != "" {
		t.Fatal("missing")
	}
}
