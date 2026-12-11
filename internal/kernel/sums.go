package kernel

import (
	"bufio"
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"github.com/IgorCielniak/lpm/internal/verify"
	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ulikunitz/xz"
)

// Verification of kernel.org tarballs, as kernel.org describes it
// (https://www.kernel.org/signature.html):
//
//   - sha256sums.asc in each vN.x directory is clearsigned by the kernel.org
//     checksum autosigner; it lists the SHA-256 of every file there.
//   - linux-VERSION.tar.sign is a detached signature of the uncompressed tar
//     by the developer who made the release (Linus Torvalds for mainline,
//     Greg Kroah-Hartman for stable and longterm).
//
// The keys come from kernel.org's Web Key Directory and are accepted only
// when their primary fingerprint is one of those pinned here (the ones
// kernel.org publishes); they are kept in lpm's own keyring files, never in
// a GnuPG home.

// Signer is a key that signs kernel.org releases.
type Signer struct {
	Name, Email, Fingerprint string
}

// Autosigner signs the sha256sums.asc files.
var Autosigner = Signer{"Kernel.org checksum autosigner", "autosigner@kernel.org", "B8868C80BA62A1FFFAF5FDA9632D3A06589DA6B1"}

// Developers sign the tarballs.
var Developers = []Signer{
	{"Linus Torvalds", "torvalds@kernel.org", "ABAF11C65A2970B130ABE3C479BE3E4300411886"},
	{"Greg Kroah-Hartman", "gregkh@kernel.org", "647F28654894E3BD457199BE38DBBDC86092693E"},
}

// Local is the part of the e-mail address before the @.
func (s Signer) Local() string { l, _, _ := strings.Cut(s.Email, "@"); return l }

const zbase32Alphabet = "ybndrfg8ejkmcpqxot1uwisza345h769"

// zbase32 encodes data as z-base-32 (RFC 6189), as WKD uses it.
func zbase32(data []byte) string {
	var b strings.Builder
	var acc, bits uint
	for _, c := range data {
		acc = acc<<8 | uint(c)
		bits += 8
		for bits >= 5 {
			b.WriteByte(zbase32Alphabet[(acc>>(bits-5))&31])
			bits -= 5
		}
	}
	if bits > 0 {
		b.WriteByte(zbase32Alphabet[(acc<<(5-bits))&31])
	}
	return b.String()
}

// WKDURLs are the Web Key Directory locations of an address's key: the
// advanced method first, then the direct one.
func WKDURLs(email string) []string {
	local, domain, ok := strings.Cut(email, "@")
	if !ok {
		return nil
	}
	sum := sha1.Sum([]byte(strings.ToLower(local)))
	h := zbase32(sum[:])
	domain = strings.ToLower(domain)
	return []string{
		fmt.Sprintf("https://openpgpkey.%s/.well-known/openpgpkey/%s/hu/%s?l=%s", domain, domain, h, local),
		fmt.Sprintf("https://%s/.well-known/openpgpkey/hu/%s?l=%s", domain, h, local),
	}
}

// PinnedKey parses key data (binary or armored) and returns the key whose
// primary fingerprint is fpr; other keys in the data are ignored.
func PinnedKey(data []byte, fpr string) (openpgp.EntityList, error) {
	var ents openpgp.EntityList
	var err error
	if bytes.Contains(data[:min(len(data), 64)], []byte("-----BEGIN")) {
		ents, err = openpgp.ReadArmoredKeyRing(bytes.NewReader(data))
	} else {
		ents, err = openpgp.ReadKeyRing(bytes.NewReader(data))
	}
	if err != nil {
		return nil, fmt.Errorf("not an OpenPGP key: %w", err)
	}
	want := strings.ToUpper(strings.ReplaceAll(fpr, " ", ""))
	for _, e := range ents {
		if e.PrimaryKey != nil && strings.ToUpper(hex.EncodeToString(e.PrimaryKey.Fingerprint)) == want {
			return openpgp.EntityList{e}, nil
		}
	}
	return nil, fmt.Errorf("no key with fingerprint %s in the data", want)
}

var sumLineRE = regexp.MustCompile(`^([0-9a-f]{64})\s+\*?(\S+)$`)

// ParseSums reads "HEX  NAME" lines (sha256sum's format).
func ParseSums(text []byte) map[string]string {
	out := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(text))
	for sc.Scan() {
		if m := sumLineRE.FindStringSubmatch(strings.TrimSpace(sc.Text())); m != nil {
			out[m[2]] = m[1]
		}
	}
	return out
}

// VerifiedSums checks the clearsigned sha256sums.asc with ring (the
// autosigner's key) and returns the checksums it lists. Only the signed text
// counts: lines outside the signature are ignored.
func VerifiedSums(ring openpgp.EntityList, asc []byte) (map[string]string, error) {
	plain, err := verify.ClearSigned(ring, asc)
	if err != nil {
		return nil, fmt.Errorf("sha256sums.asc: %w", err)
	}
	sums := ParseSums(plain)
	if len(sums) == 0 {
		return nil, errors.New("sha256sums.asc lists no checksums")
	}
	return sums, nil
}

// VerifyTarSign checks a detached signature of the uncompressed tar inside a
// .tar.xz. xz(1) decompresses when installed (much faster); otherwise Go does.
func VerifyTarSign(ring openpgp.EntityList, tarXZ string, sig []byte) error {
	if p, err := exec.LookPath("xz"); err == nil {
		cmd := exec.Command(p, "-dc", "--", tarXZ)
		out, err := cmd.StdoutPipe()
		if err != nil {
			return err
		}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Start(); err != nil {
			return err
		}
		verr := verify.DetachedReader(ring, out, sig)
		io.Copy(io.Discard, out)
		werr := cmd.Wait()
		if werr != nil {
			return fmt.Errorf("xz -dc %s: %v: %s", tarXZ, werr, strings.TrimSpace(stderr.String()))
		}
		return verr
	}
	f, err := os.Open(tarXZ)
	if err != nil {
		return err
	}
	defer f.Close()
	r, err := xz.NewReader(bufio.NewReaderSize(f, 1<<20))
	if err != nil {
		return err
	}
	return verify.DetachedReader(ring, r, sig)
}
