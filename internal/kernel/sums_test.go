package kernel

import (
	"bytes"
	"crypto"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/clearsign"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/ulikunitz/xz"
)

func TestWKD(t *testing.T) {
	// hashes as GnuPG computes them (gpg-wks-client --print-wkd-hash)
	for email, h := range map[string]string{
		"autosigner@kernel.org": "ew8uiogxwri7d3fuioqgt7u1d5sngorx",
		"torvalds@kernel.org":   "pf113mfnx1f3eb1yiwhsipa91xfc7o4x",
		"gregkh@kernel.org":     "e3n9xnm94c5apezqnj1pmrfuaoyfm8cf",
	} {
		u := WKDURLs(email)
		local := strings.Split(email, "@")[0]
		want := []string{
			"https://openpgpkey.kernel.org/.well-known/openpgpkey/kernel.org/hu/" + h + "?l=" + local,
			"https://kernel.org/.well-known/openpgpkey/hu/" + h + "?l=" + local,
		}
		if len(u) != 2 || u[0] != want[0] || u[1] != want[1] {
			t.Errorf("%s: %v", email, u)
		}
	}
}

// The real sha256sums.asc of v7.x and the autosigner's key from kernel.org's
// Web Key Directory.
func TestRealSums(t *testing.T) {
	key, _ := os.ReadFile("testdata/autosigner.pgp")
	asc, _ := os.ReadFile("testdata/sha256sums-v7.x.asc")
	ring, err := PinnedKey(key, Autosigner.Fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	sums, err := VerifiedSums(ring, asc)
	if err != nil {
		t.Fatal(err)
	}
	if got := sums["linux-7.3.8.tar.xz"]; got != "92e118f37ec9971bb20f91144cc5907fac4af7899f60109681ce2462e0e22eec" {
		t.Errorf("linux-7.3.8.tar.xz: %q", got)
	}
	// one changed digit in the signed text
	bad := bytes.Replace(asc, []byte("92e118f37ec9971bb20f"), []byte("92e118f37ec9971bb20e"), 1)
	if _, err := VerifiedSums(ring, bad); err == nil {
		t.Error("a changed checksum verified")
	}
	// a line added after the signature is not part of the signed text
	extra := append(append([]byte{}, asc...), []byte("\n0000000000000000000000000000000000000000000000000000000000000000  linux-9.9.tar.xz\n")...)
	if s, err := VerifiedSums(ring, extra); err == nil && s["linux-9.9.tar.xz"] != "" {
		t.Error("an unsigned line was accepted")
	}
	// the key is pinned
	if _, err := PinnedKey(key, Developers[0].Fingerprint); err == nil {
		t.Error("the autosigner's key passed as Linus Torvalds'")
	}
}

func newKey(t *testing.T, name string) *openpgp.Entity {
	t.Helper()
	e, err := openpgp.NewEntity(name, "", name+"@example.org", &packet.Config{RSABits: 2048, DefaultHash: crypto.SHA256})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func pubKey(t *testing.T, e *openpgp.Entity) []byte {
	var b bytes.Buffer
	if err := e.Serialize(&b); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func fpr(e *openpgp.Entity) string { return hexUpper(e.PrimaryKey.Fingerprint) }

func hexUpper(b []byte) string {
	const h = "0123456789ABCDEF"
	out := make([]byte, 0, 2*len(b))
	for _, c := range b {
		out = append(out, h[c>>4], h[c&15])
	}
	return string(out)
}

func TestSignedSumsWithTestKey(t *testing.T) {
	signer, other := newKey(t, "signer"), newKey(t, "other")
	text := "a3b1c2d3e4f5a6b7c8d9e0f1a2b3c4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b1  linux-1.2.3.tar.xz\nnot a sum line\n"
	var asc bytes.Buffer
	w, err := clearsign.Encode(&asc, signer.PrivateKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	w.Write([]byte(text))
	w.Close()
	ring, err := PinnedKey(pubKey(t, signer), fpr(signer))
	if err != nil {
		t.Fatal(err)
	}
	sums, err := VerifiedSums(ring, asc.Bytes())
	if err != nil || len(sums) != 1 || sums["linux-1.2.3.tar.xz"] == "" {
		t.Fatalf("sums %v, err %v", sums, err)
	}
	oring, _ := PinnedKey(pubKey(t, other), fpr(other))
	if _, err := VerifiedSums(oring, asc.Bytes()); err == nil {
		t.Error("verified with another key")
	}
	if _, err := VerifiedSums(ring, []byte(text)); err == nil {
		t.Error("an unsigned list verified")
	}
	// several keys in the data: only the pinned one is taken
	both := append(pubKey(t, other), pubKey(t, signer)...)
	r, err := PinnedKey(both, fpr(signer))
	if err != nil || len(r) != 1 || fpr(r[0]) != fpr(signer) {
		t.Errorf("PinnedKey picked %v (%v)", r, err)
	}
}

func TestVerifyTarSign(t *testing.T) {
	signer, other := newKey(t, "dev"), newKey(t, "mallory")
	tarData := bytes.Repeat([]byte("kernel source tar "), 50000)
	dir := t.TempDir()
	var xzb bytes.Buffer
	xw, err := xz.NewWriter(&xzb)
	if err != nil {
		t.Fatal(err)
	}
	xw.Write(tarData)
	xw.Close()
	tarXZ := filepath.Join(dir, "linux-1.2.3.tar.xz")
	os.WriteFile(tarXZ, xzb.Bytes(), 0o644)
	var sig bytes.Buffer
	if err := openpgp.ArmoredDetachSign(&sig, signer, bytes.NewReader(tarData), nil); err != nil {
		t.Fatal(err)
	}
	ring, _ := PinnedKey(pubKey(t, signer), fpr(signer))
	oring, _ := PinnedKey(pubKey(t, other), fpr(other))
	check := func(label string) {
		if err := VerifyTarSign(ring, tarXZ, sig.Bytes()); err != nil {
			t.Errorf("%s: %v", label, err)
		}
		if err := VerifyTarSign(oring, tarXZ, sig.Bytes()); err == nil {
			t.Errorf("%s: verified with another key", label)
		}
		// a signature of the compressed file is not one of the tar
		var sig2 bytes.Buffer
		openpgp.ArmoredDetachSign(&sig2, signer, bytes.NewReader(xzb.Bytes()), nil)
		if err := VerifyTarSign(ring, tarXZ, sig2.Bytes()); err == nil {
			t.Errorf("%s: a signature of the .xz passed", label)
		}
	}
	check("xz(1) or Go")
	t.Setenv("PATH", t.TempDir()) // no xz: Go decompresses
	check("Go")
}

func TestParseSums(t *testing.T) {
	s := ParseSums([]byte("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef  a.tar.xz\n" +
		"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef *b.bin\nshort  c\n"))
	if len(s) != 2 || s["a.tar.xz"] == "" || s["b.bin"] == "" {
		t.Errorf("%v", s)
	}
}
