package cli

import (
	"encoding/base64"
	"testing"
)

// A signature made with the release key by `openssl pkeyutl -sign -rawin`
// (as `make release` does) verifies against the key built into lpm.
func TestReleaseKey(t *testing.T) {
	msg := []byte("lpm release key check\n")
	sig, _ := base64.StdEncoding.DecodeString("PlEcCTDelrnovo5pEwwOiJbL2iLXr99laWk5xr1Pa2k+rhwk0cC9augVmXdfSeWpBH265UBQG+z6gP17boANBA==")
	if err := verifyRelease(msg, sig); err != nil {
		t.Fatal(err)
	}
	if err := verifyRelease([]byte("something else\n"), sig); err == nil {
		t.Fatal("a signature over other data verified")
	}
	if err := verifyRelease(msg, []byte("PlEcCTDelrnovo5pEwwOiJbL2iLXr99laWk5xr1Pa2k+rhwk0cC9augVmXdfSeWpBH265UBQG+z6gP17boANBA==")); err != nil {
		t.Fatalf("base64 signature: %v", err)
	}
}
