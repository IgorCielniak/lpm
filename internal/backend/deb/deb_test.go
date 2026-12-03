package deb

import (
	"strings"
	"testing"

	"github.com/IgorCielniak/getod/internal/version"
)

const packages = `Package: jq
Version: 1.7.1-6
Architecture: amd64
Maintainer: X <x@example.org>
Installed-Size: 125
Pre-Depends: libc6 (>= 2.34)
Depends: libjq1 (= 1.7.1-6), libonig5 | libonig4
Provides: jq-tool (= 1.7)
Breaks: oldjq (<< 1.0)
Multi-Arch: foreign
Filename: pool/main/j/jq/jq_1.7.1-6_amd64.deb
Size: 64000
SHA256: abcdef
Section: utils
Description: lightweight JSON processor
 long description line
 .
 more

Package: libjq1
Source: jq (1.7.1-6)
Version: 1.7.1-6
Architecture: amd64
Essential: yes
Filename: pool/main/j/jq/libjq1_1.7.1-6_amd64.deb
SHA256: 123456
Description: library
`

func TestParsePackages(t *testing.T) {
	var stz []Stanza
	if err := ParseStanzas(strings.NewReader(packages), func(s Stanza) { stz = append(stz, s) }); err != nil {
		t.Fatal(err)
	}
	if len(stz) != 2 {
		t.Fatalf("got %d stanzas", len(stz))
	}
	p := stanzaToPkg(stz[0])
	if p.Name != "jq" || p.Version != "1.7.1-6" || p.Checksum != "sha256:abcdef" || p.InstalledSize != 125*1024 {
		t.Fatalf("%+v", p)
	}
	if p.Description != "lightweight JSON processor" {
		t.Errorf("description %q", p.Description)
	}
	if len(p.Depends) != 3 || p.Depends[0][0].Name != "libc6" || p.Depends[0][0].Op != version.GE {
		t.Errorf("depends %v (pre-depends must come first)", p.Depends)
	}
	if len(p.Depends[2]) != 2 || p.Depends[2][1].Name != "libonig4" {
		t.Errorf("alternatives %v", p.Depends[2])
	}
	if len(p.Conflicts) != 1 || p.Conflicts[0].Op != version.LT {
		t.Errorf("breaks %v", p.Conflicts)
	}
	if p.Provides[0].Version != "1.7" || p.MultiArch != "foreign" {
		t.Errorf("provides %v / multiarch %q", p.Provides, p.MultiArch)
	}
	q := stanzaToPkg(stz[1])
	if !q.Essential || q.Origin != "jq" {
		t.Errorf("%+v", q)
	}
}

func TestParseRelease(t *testing.T) {
	rel := "Origin: Debian\nSuite: stable\nSHA256:\n aaaa 100 main/binary-amd64/Packages.xz\n bbbb 200 main/binary-arm64/Packages\n"
	st, files := parseRelease([]byte(rel))
	if st["Origin"] != "Debian" {
		t.Fatal(st)
	}
	f := files["main/binary-amd64/Packages.xz"]
	if f.sum != "sha256:aaaa" || f.size != 100 {
		t.Fatalf("%+v", f)
	}
}

func TestStripClearsign(t *testing.T) {
	in := "-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA256\n\nOrigin: X\n-----BEGIN PGP SIGNATURE-----\nabc\n"
	if got := string(stripClearsign([]byte(in))); got != "Origin: X\n" {
		t.Fatalf("%q", got)
	}
}
