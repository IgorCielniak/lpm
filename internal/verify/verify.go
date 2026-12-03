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
	"sync"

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
	case "sha384":
		return sha512.New384(), nil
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

// keyDirs maps a source flavour to its embedded key directory.
var keyDirs = map[string]string{
	"debian": "keys/debian.pgp", "ubuntu": "keys/ubuntu.pgp", "termux": "keys/termux",
	"arch": "keys/arch", "archarm": "keys/archarm", "fedora": "keys/fedora", "opensuse": "keys/opensuse",
	"gentoo": "keys/gentoo",
}

var (
	ringMu    sync.Mutex
	ringCache = map[string]openpgp.EntityList{}
)

// HasKeys reports whether keys are embedded for a flavour.
func HasKeys(flavor string) bool { _, ok := keyDirs[flavor]; return ok }

// Keyring loads the embedded keyring of a flavour plus any extra key files.
// Keys listed in a "*-revoked" file next to the keyring (Arch style:
// one fingerprint per line) are dropped. Parsed keyrings are cached.
func Keyring(flavor string, extra ...string) (openpgp.EntityList, error) {
	cacheKey := flavor + "\x00" + strings.Join(extra, "\x00")
	ringMu.Lock()
	defer ringMu.Unlock()
	if r, ok := ringCache[cacheKey]; ok {
		return r, nil
	}
	var names []string
	revoked := map[string]bool{}
	if dir, ok := keyDirs[flavor]; ok {
		if ents, err := keyFS.ReadDir(dir); err == nil {
			for _, e := range ents {
				n := dir + "/" + e.Name()
				switch {
				case strings.HasSuffix(e.Name(), "-revoked"):
					b, _ := keyFS.ReadFile(n)
					for _, fp := range strings.Fields(string(b)) {
						revoked[strings.ToUpper(fp)] = true
					}
				case strings.HasSuffix(e.Name(), "-trusted"):
				default:
					names = append(names, n)
				}
			}
		} else {
			names = []string{dir} // a single keyring file
		}
	}
	var ring openpgp.EntityList
	add := func(name string, data []byte) error {
		ents, err := readKeys(data)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		for _, e := range ents {
			if e.PrimaryKey != nil && revoked[strings.ToUpper(hex.EncodeToString(e.PrimaryKey.Fingerprint))] {
				continue
			}
			ring = append(ring, e)
		}
		return nil
	}
	for _, n := range names {
		data, err := keyFS.ReadFile(n)
		if err != nil {
			return nil, err
		}
		if err := add(n, data); err != nil {
			return nil, err
		}
	}
	for _, p := range extra {
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		if err := add(p, data); err != nil {
			return nil, err
		}
	}
	if len(ring) == 0 {
		return nil, fmt.Errorf("no OpenPGP keys known for %q (add keys = [\"/path/key.asc\"] to the source)", flavor)
	}
	ringCache[cacheKey] = ring
	return ring, nil
}

// DetachedReader verifies a detached signature over a stream.
func DetachedReader(ring openpgp.EntityList, signed io.Reader, sig []byte) error {
	if v3, err := parseV3(sig); err != nil {
		return err
	} else if v3 != nil {
		return verifyV3(ring, v3, signed)
	}
	var err error
	if bytes.HasPrefix(bytes.TrimSpace(sig), []byte("-----BEGIN")) {
		_, err = openpgp.CheckArmoredDetachedSignature(ring, signed, bytes.NewReader(sig), nil)
	} else {
		_, err = openpgp.CheckDetachedSignature(ring, signed, bytes.NewReader(sig), nil)
	}
	if err != nil {
		return fmt.Errorf("OpenPGP signature check failed: %w", err)
	}
	return nil
}

// RSAPublicKeys returns the embedded PEM RSA keys of a flavour (Void).
func RSAPublicKeys(flavor string) ([]*rsa.PublicKey, error) {
	dir := "keys/" + flavor
	ents, err := keyFS.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("no RSA keys known for %q", flavor)
	}
	var out []*rsa.PublicKey
	for _, e := range ents {
		if !strings.HasSuffix(e.Name(), ".pem") {
			continue
		}
		data, _ := keyFS.ReadFile(dir + "/" + e.Name())
		k, err := ParseRSAPEM(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		out = append(out, k)
	}
	return out, nil
}

// ParseRSAPEM parses a PEM "PUBLIC KEY" (PKIX) or "RSA PUBLIC KEY" (PKCS#1).
func ParseRSAPEM(data []byte) (*rsa.PublicKey, error) {
	blk, _ := pem.Decode(data)
	if blk == nil {
		return nil, errors.New("bad PEM")
	}
	if blk.Type == "RSA PUBLIC KEY" {
		return x509.ParsePKCS1PublicKey(blk.Bytes)
	}
	pub, err := x509.ParsePKIXPublicKey(blk.Bytes)
	if err != nil {
		return nil, err
	}
	k, ok := pub.(*rsa.PublicKey)
	if !ok {
		return nil, errors.New("not an RSA key")
	}
	return k, nil
}

// RSAFileSHA256 verifies an RSA PKCS#1 v1.5 signature over SHA-256(file)
// against any of keys.
func RSAFileSHA256(keys []*rsa.PublicKey, path string, sig []byte) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	digest := h.Sum(nil)
	for _, k := range keys {
		if rsa.VerifyPKCS1v15(k, crypto.SHA256, digest, sig) == nil {
			return nil
		}
	}
	return errors.New("RSA signature check failed")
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
		if extra := os.Getenv("GETOD_ALPINE_KEYS"); extra != "" {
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
