package sbom

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestPURL(t *testing.T) {
	for _, c := range []struct{ backend, flavor, name, ver, arch, distro, want string }{
		{"deb", "debian", "jq", "1.7.1-6", "amd64", "", "pkg:deb/debian/jq@1.7.1-6?arch=amd64"},
		{"deb", "debian", "libc6", "2.41-12", "amd64", "trixie", "pkg:deb/debian/libc6@2.41-12?arch=amd64&distro=trixie"},
		{"deb", "debian", "dash", "1:0.5.12-12", "arm64", "", "pkg:deb/debian/dash@1%3A0.5.12-12?arch=arm64"},
		{"apk", "alpine", "jq", "1.8.1-r0", "x86_64", "", "pkg:apk/alpine/jq@1.8.1-r0?arch=x86_64"},
		{"rpm", "fedora", "bash", "5.2.37-1.fc45", "x86_64", "fedora-45", "pkg:rpm/fedora/bash@5.2.37-1.fc45?arch=x86_64&distro=fedora-45"},
		{"rpm", "fedora", "perl-libs", "4:5.40.0-1.fc45", "x86_64", "", "pkg:rpm/fedora/perl-libs@5.40.0-1.fc45?arch=x86_64&epoch=4"},
		{"pacman", "arch", "pacman", "7.0.0-1", "x86_64", "", "pkg:alpm/arch/pacman@7.0.0-1?arch=x86_64"},
		{"deb", "debian", "g++", "4:14.2.0-1", "", "", "pkg:deb/debian/g%2B%2B@4%3A14.2.0-1"},
		{"xbps", "void", "xbps", "0.60_1", "x86_64", "", "pkg:generic/xbps@0.60_1?arch=x86_64&distro=void"},
	} {
		if got := PURL(c.backend, c.flavor, c.name, c.ver, c.arch, c.distro); got != c.want {
			t.Errorf("PURL(%s %s) = %s, want %s", c.backend, c.name, got, c.want)
		}
	}
}

func TestIsSPDXExpression(t *testing.T) {
	for s, want := range map[string]bool{
		"MIT":                                  true,
		"GPL-2.0-or-later AND MIT":             true,
		"(MIT OR Apache-2.0) AND BSD-3-Clause": true,
		"GPL-2.0-only WITH Linux-syscall-note": true,
		"custom:foo":                           false,
		"GPL2 or later":                        false,
		"MIT AND":                              false,
		"(MIT":                                 false,
		"":                                     false,
	} {
		if got := IsSPDXExpression(s); got != want {
			t.Errorf("IsSPDXExpression(%q) = %v", s, got)
		}
	}
}

func TestDebCopyright(t *testing.T) {
	in := `Format: https://www.debian.org/doc/packaging-manuals/copyright-format/1.0/
Upstream-Name: jq

Files: *
Copyright: 2012 Stephen Dolan
License: MIT

Files: src/decNumber/*
License: ICU

Files: debian/*
License: GPL-2+ or Artistic

License: MIT
 Permission is hereby granted ...
`
	got := DebCopyright(strings.NewReader(in))
	if want := []string{"MIT", "ICU", "GPL-2+", "Artistic"}; !reflect.DeepEqual(got, want) {
		t.Errorf("DebCopyright = %v, want %v", got, want)
	}
	if DebCopyright(strings.NewReader("This is free software.\nLicense: GPL\n")) != nil {
		t.Error("non-DEP-5 file parsed")
	}
}

var doc = Doc{Name: "getod-debian", Tool: "getod-1.0", Created: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	Components: []Component{
		{Name: "jq", Version: "1.7.1-6", License: "MIT", Supplier: "Debian", PURL: "pkg:deb/debian/jq@1.7.1-6?arch=amd64", Store: "debian"},
		{Name: "libonig5", Version: "6.9.9-1", License: "BSD-2-clause and GPL-2+", Supplier: "Debian", Store: "debian"},
	}}

func TestSPDX(t *testing.T) {
	b, err := SPDX(doc)
	if err != nil {
		t.Fatal(err)
	}
	var d struct {
		SPDXVersion, DataLicense, SPDXID, Name, DocumentNamespace string
		CreationInfo                                              struct {
			Created  string
			Creators []string
		}
		Packages []struct {
			Name, SPDXID, VersionInfo, Supplier, DownloadLocation string
			LicenseDeclared, LicenseComments                      string
			FilesAnalyzed                                         bool
			ExternalRefs                                          []struct{ ReferenceCategory, ReferenceType, ReferenceLocator string }
		}
		Relationships []struct{ SpdxElementId, RelationshipType, RelatedSpdxElement string }
	}
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	if d.SPDXVersion != "SPDX-2.3" || d.DataLicense != "CC0-1.0" || d.SPDXID != "SPDXRef-DOCUMENT" ||
		!strings.HasPrefix(d.DocumentNamespace, "https://") || d.CreationInfo.Created != "2026-01-02T03:04:05Z" ||
		d.CreationInfo.Creators[0] != "Tool: getod-1.0" {
		t.Errorf("header: %+v", d)
	}
	if len(d.Packages) != 2 || len(d.Relationships) != 2 {
		t.Fatalf("packages: %+v", d.Packages)
	}
	p := d.Packages[0]
	if p.SPDXID != "SPDXRef-Package-debian-jq" || p.Supplier != "Organization: Debian" || p.LicenseDeclared != "MIT" ||
		p.DownloadLocation != "NOASSERTION" || p.ExternalRefs[0].ReferenceType != "purl" ||
		p.ExternalRefs[0].ReferenceLocator != doc.Components[0].PURL {
		t.Errorf("package: %+v", p)
	}
	if p := d.Packages[1]; p.LicenseDeclared != "NOASSERTION" || !strings.Contains(p.LicenseComments, "GPL-2+") {
		t.Errorf("non-SPDX license: %+v", p)
	}
	if r := d.Relationships[0]; r.RelationshipType != "DESCRIBES" || r.RelatedSpdxElement != p.SPDXID {
		t.Errorf("relationship: %+v", r)
	}
}

func TestCycloneDX(t *testing.T) {
	b, err := CycloneDX(doc)
	if err != nil {
		t.Fatal(err)
	}
	var d map[string]any
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	if d["bomFormat"] != "CycloneDX" || d["specVersion"] != "1.5" || !strings.HasPrefix(d["serialNumber"].(string), "urn:uuid:") {
		t.Errorf("header: %v", d)
	}
	comps := d["components"].([]any)
	c0 := comps[0].(map[string]any)
	if c0["purl"] != doc.Components[0].PURL || c0["bom-ref"] != doc.Components[0].PURL || c0["type"] != "library" ||
		c0["supplier"].(map[string]any)["name"] != "Debian" {
		t.Errorf("component: %v", c0)
	}
	if l := c0["licenses"].([]any)[0].(map[string]any); l["expression"] != "MIT" {
		t.Errorf("license: %v", l)
	}
	c1 := comps[1].(map[string]any)
	if l := c1["licenses"].([]any)[0].(map[string]any); l["license"].(map[string]any)["name"] != "BSD-2-clause and GPL-2+" {
		t.Errorf("license name: %v", l)
	}
}
