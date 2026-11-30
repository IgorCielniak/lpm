// Package verify checks hashes and repository signatures.
package verify

import (
	"bytes"
	"crypto"
	"crypto/md5"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"embed"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path"
	"strings"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/clearsign"
)

//go:embed keys
var keyFS embed.FS

// NewHash returns a hasher for "sha256", "sha512", "sha1" or "md5".
func NewHash(algo string) (hash.Hash, error) {
	switch strings.ToLower(algo) {
	case "sha256":
		return sha256.New(), nil
	case "sha512":
		return sha512.New(), nil
	case "sha1":
		return sha1.New(), nil
	case "md5":
		return md5.New(), nil
	}
	return nil, fmt.Errorf("unsupported hash %q", algo)
}

// SplitChecksum splits "sha256:abc" into ("sha256","abc").
func SplitChecksum(c string) (algo, hexsum string) {
	if i := strings.IndexByte(c, ':'); i > 0 {
		return c[:i], strings.ToLower(c[i+1:])
	}
	return "", c
}

// Checker verifies a file against a backend-specific checksum.
type Checker func(path, want string) error

var checkers = map[string]Checker{}

// RegisterChecker adds a custom checksum algorithm (e.g. apk's "Q1" sums).
func RegisterChecker(algo string, c Checker) { checkers[algo] = c }

// File checks the checksum ("algo:hex") of a file.
func File(p, checksum string) error {
	if checksum == "" {
		return nil
	}
	algo, want := SplitChecksum(checksum)
	if c := checkers[algo]; c != nil {
		return c(p, want)
	}
	h, err := NewHash(algo)
	if err != nil {
		return err
	}
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf("%s: %s mismatch: got %s want %s", path.Base(p), algo, got, want)
	}
	return nil
}

// Bytes returns the hex digest of data.
func Bytes(algo string, data []byte) string {
	h, err := NewHash(algo)
	if err != nil {
		return ""
	}
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

// ---------------------------------------------------------------- OpenPGP

// Keyring loads the embedded keyring(s) for a flavour plus any extra files.
func Keyring(flavor string, extra ...string) (openpgp.EntityList, error) {
	var names []string
	switch flavor {
	case "debian":
		names = []string{"keys/debian.pgp"}
	case "ubuntu":
		names = []string{"keys/ubuntu.pgp"}
	case "termux":
		ents, _ := keyFS.ReadDir("keys/termux")
		for _, e := range ents {
			names = append(names, "keys/termux/"+e.Name())
		}
	}
	var ring openpgp.EntityList
	for _, n := range names {
		data, err := keyFS.ReadFile(n)
		if err != nil {
			return nil, err
		}
		ents, err := readKeys(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", n, err)
		}
		ring = append(ring, ents...)
	}
	for _, p := range extra {
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		ents, err := readKeys(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		ring = append(ring, ents...)
	}
	if len(ring) == 0 {
		return nil, fmt.Errorf("no OpenPGP keys known for %q", flavor)
	}
	return ring, nil
}

func readKeys(data []byte) (openpgp.EntityList, error) {
	if bytes.Contains(data[:min(len(data), 64)], []byte("-----BEGIN")) {
		return openpgp.ReadArmoredKeyRing(bytes.NewReader(data))
	}
	return openpgp.ReadKeyRing(bytes.NewReader(data))
}

// ClearSigned verifies an inline-signed (clearsigned) message and returns the
// signed plaintext.
func ClearSigned(ring openpgp.EntityList, data []byte) ([]byte, error) {
	b, _ := clearsign.Decode(data)
	if b == nil {
		return nil, errors.New("not a clearsigned message")
	}
	_, err := b.VerifySignature(ring, nil)
	if err != nil {
		return nil, fmt.Errorf("OpenPGP signature check failed: %w", err)
	}
	return b.Plaintext, nil
}

// Detached verifies a detached (binary or armored) signature.
func Detached(ring openpgp.EntityList, signed, sig []byte) error {
	var err error
	if bytes.HasPrefix(bytes.TrimSpace(sig), []byte("-----BEGIN")) {
		_, err = openpgp.CheckArmoredDetachedSignature(ring, bytes.NewReader(signed), bytes.NewReader(sig), nil)
	} else {
		_, err = openpgp.CheckDetachedSignature(ring, bytes.NewReader(signed), bytes.NewReader(sig), nil)
	}
	if err != nil {
		return fmt.Errorf("OpenPGP signature check failed: %w", err)
	}
	return nil
}

// ---------------------------------------------------------------- Alpine RSA

// AlpineKey returns the embedded Alpine RSA public key with the given file
// name (as referenced by ".SIGN.RSA.<name>" / ".SIGN.RSA256.<name>").
func AlpineKey(name string) (*rsa.PublicKey, error) {
	data, err := keyFS.ReadFile("keys/alpine/" + path.Base(name))
	if err != nil {
		if extra := os.Getenv("LPM_ALPINE_KEYS"); extra != "" {
			data, err = os.ReadFile(path.Join(extra, path.Base(name)))
		}
		if err != nil {
			return nil, fmt.Errorf("unknown Alpine signing key %s", name)
		}
	}
	blk, _ := pem.Decode(data)
	if blk == nil {
		return nil, fmt.Errorf("bad PEM in key %s", name)
	}
	pub, err := x509.ParsePKIXPublicKey(blk.Bytes)
	if err != nil {
		return nil, err
	}
	rk, ok := pub.(*rsa.PublicKey)
	if !ok {
		return nil, fmt.Errorf("key %s is not RSA", name)
	}
	return rk, nil
}

// AlpineSig verifies an apk signature over the gzip stream that follows it.
// sha256 is true for ".SIGN.RSA256." signatures (SHA-256), else SHA-1.
func AlpineSig(keyName string, sig, signed []byte, sha256Sig bool) error {
	k, err := AlpineKey(keyName)
	if err != nil {
		return err
	}
	var digest []byte
	h := crypto.SHA1
	if sha256Sig {
		d := sha256.Sum256(signed)
		digest, h = d[:], crypto.SHA256
	} else {
		d := sha1.Sum(signed)
		digest = d[:]
	}
	if err := rsa.VerifyPKCS1v15(k, h, digest, sig); err != nil {
		return fmt.Errorf("Alpine signature check failed (%s): %w", keyName, err)
	}
	return nil
}
