package verify

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
)

// makeV3 builds an old-format v3 RSA/SHA-512 signature packet over data.
func makeV3(t *testing.T, key *rsa.PrivateKey, keyID uint64, data []byte) []byte {
	t.Helper()
	created := make([]byte, 4)
	binary.BigEndian.PutUint32(created, uint32(time.Now().Unix()))
	h := sha512.New()
	h.Write(data)
	h.Write([]byte{0x00})
	h.Write(created)
	digest := h.Sum(nil)
	s, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA512, digest)
	if err != nil {
		t.Fatal(err)
	}
	body := []byte{3, 5, 0x00}
	body = append(body, created...)
	id := make([]byte, 8)
	binary.BigEndian.PutUint64(id, keyID)
	body = append(body, id...)
	body = append(body, 1, 10, digest[0], digest[1])
	bits := make([]byte, 2)
	binary.BigEndian.PutUint16(bits, uint16(len(s)*8))
	body = append(body, bits...)
	body = append(body, s...)
	hdr := []byte{0x80 | (2 << 2) | 1, byte(len(body) >> 8), byte(len(body))}
	return append(hdr, body...)
}

func TestV3Signature(t *testing.T) {
	ent, err := openpgp.NewEntity("t", "", "t@example.org", &packet.Config{Algorithm: packet.PubKeyAlgoRSA, RSABits: 2048})
	if err != nil {
		t.Fatal(err)
	}
	priv := ent.PrivateKey.PrivateKey.(*rsa.PrivateKey)
	ring := openpgp.EntityList{ent}
	data := []byte("rpm header bytes")
	sig := makeV3(t, priv, ent.PrimaryKey.KeyId, data)
	if err := DetachedReader(ring, bytes.NewReader(data), sig); err != nil {
		t.Fatalf("valid v3 signature rejected: %v", err)
	}
	if err := DetachedReader(ring, bytes.NewReader([]byte("tampered")), sig); err == nil {
		t.Fatal("v3 signature over other data accepted")
	}
	other, _ := openpgp.NewEntity("o", "", "o@example.org", &packet.Config{Algorithm: packet.PubKeyAlgoRSA, RSABits: 2048})
	if err := DetachedReader(openpgp.EntityList{other}, bytes.NewReader(data), sig); err == nil || !strings.Contains(err.Error(), "unknown signer") {
		t.Fatalf("v3 signature with unknown key: %v", err)
	}
}

func TestRSAFileSHA256(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	p := filepath.Join(t.TempDir(), "pkg.xbps")
	os.WriteFile(p, []byte("package contents"), 0o644)
	d := sha256.Sum256([]byte("package contents"))
	sig, _ := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, d[:])
	if err := RSAFileSHA256([]*rsa.PublicKey{&key.PublicKey}, p, sig); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(p, []byte("package contentz"), 0o644)
	if err := RSAFileSHA256([]*rsa.PublicKey{&key.PublicKey}, p, sig); err == nil {
		t.Fatal("tampered file accepted")
	}
}

func TestEmbeddedKeyrings(t *testing.T) {
	for _, fl := range []string{"debian", "ubuntu", "termux", "arch", "archarm", "fedora", "opensuse", "gentoo"} {
		ring, err := Keyring(fl)
		if err != nil || len(ring) == 0 {
			t.Errorf("%s: %v (%d keys)", fl, err, len(ring))
		}
	}
	if keys, err := RSAPublicKeys("void"); err != nil || len(keys) != 1 || keys[0].N.BitLen() != 4096 {
		t.Errorf("void key: %v", err)
	}
	// Arch: revoked fingerprints must not be in the ring
	ring, _ := Keyring("arch")
	rev, _ := keyFS.ReadFile("keys/arch/archlinux-revoked")
	revoked := map[string]bool{}
	for _, fp := range strings.Fields(string(rev)) {
		revoked[strings.ToUpper(fp)] = true
	}
	for _, e := range ring {
		if revoked[strings.ToUpper(hex.EncodeToString(e.PrimaryKey.Fingerprint))] {
			t.Fatalf("revoked key %X kept", e.PrimaryKey.Fingerprint)
		}
	}
	if len(revoked) == 0 {
		t.Error("expected a non-empty Arch revocation list")
	}
}

func TestGentooBinpkgKey(t *testing.T) {
	ring, err := Keyring("gentoo")
	if err != nil {
		t.Fatal(err)
	}
	// subkey of "Gentoo Linux Release Engineering (Automated Weekly Release Key)"
	if len(ring.KeysById(0x2C44695DB9F6043D)) == 0 {
		t.Fatal("Gentoo binpkg signing subkey missing from the keyring")
	}
}
