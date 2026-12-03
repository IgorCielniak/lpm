// Package sbom writes software bills of materials (SPDX 2.3 and
// CycloneDX 1.5, JSON) for packages installed in getod stores, and reads
// license information from Debian machine-readable copyright files.
package sbom

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/IgorCielniak/getod/internal/lazyre"
)

// Component is one installed package.
type Component struct {
	Name    string
	Version string
	Arch    string
	License string // as declared by the distribution ("" = unknown)
	// LicenseText marks License as free text (e.g. Debian copyright short
	// names) that must not be emitted as an SPDX expression.
	LicenseText bool
	Supplier    string // e.g. "Debian"
	PURL        string
	Store       string // getod store it is installed in
}

// Doc is the input of a bill of materials.
type Doc struct {
	Name       string // document name, e.g. "getod-debian"
	Tool       string // e.g. "getod-0.1.0"
	Created    time.Time
	Components []Component
}

// ---------------------------------------------------------------- purl

// PURLType maps a getod backend to its package-url type
// (https://github.com/package-url/purl-spec); "" when the spec has none.
func PURLType(backend string) string {
	switch backend {
	case "deb":
		return "deb"
	case "apk":
		return "apk"
	case "rpm":
		return "rpm"
	case "pacman":
		return "alpm"
	}
	return ""
}

// PURL builds a package URL. flavor becomes the namespace (debian, ubuntu,
// alpine, arch, fedora, opensuse, …); distro (e.g. "trixie", "fedora-45")
// is an optional qualifier. Backends without a purl type use
// pkg:generic/<name>@<version>?distro=<flavor>.
func PURL(backend, flavor, name, version, arch, distro string) string {
	t := PURLType(backend)
	q := map[string]string{}
	if arch != "" {
		q["arch"] = arch
	}
	if distro != "" {
		q["distro"] = distro
	}
	ns := strings.ToLower(flavor)
	if t == "" {
		t, ns = "generic", ""
		if flavor != "" && distro == "" {
			q["distro"] = strings.ToLower(flavor)
		}
	}
	if t == "rpm" {
		// rpm: the epoch is a qualifier, not part of the version
		if e, v, ok := strings.Cut(version, ":"); ok && e != "" && strings.Trim(e, "0123456789") == "" {
			q["epoch"] = e
			version = v
		}
	}
	var b strings.Builder
	b.WriteString("pkg:" + t + "/")
	if ns != "" {
		b.WriteString(esc(ns) + "/")
	}
	b.WriteString(esc(name))
	if version != "" {
		b.WriteString("@" + esc(version))
	}
	if len(q) > 0 {
		keys := make([]string, 0, len(q))
		for k := range q {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for i, k := range keys {
			if i == 0 {
				b.WriteByte('?')
			} else {
				b.WriteByte('&')
			}
			b.WriteString(k + "=" + esc(q[k]))
		}
	}
	return b.String()
}

// esc percent-encodes everything except unreserved characters.
func esc(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// Supplier names the organisation behind a distribution flavour.
func Supplier(flavor string) string {
	switch flavor {
	case "debian":
		return "Debian"
	case "ubuntu":
		return "Canonical (Ubuntu)"
	case "alpine":
		return "Alpine Linux"
	case "arch", "archarm":
		return "Arch Linux"
	case "fedora":
		return "Fedora Project"
	case "opensuse":
		return "openSUSE Project"
	case "void", "void-musl":
		return "Void Linux"
	case "gentoo":
		return "Gentoo"
	case "termux":
		return "Termux"
	}
	return flavor
}

// ---------------------------------------------------------------- licenses

var spdxToken = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9.+\-]*$`)

// IsSPDXExpression reports whether s looks like a valid SPDX license
// expression (identifiers joined by AND/OR/WITH, with parentheses).
func IsSPDXExpression(s string) bool {
	s = strings.NewReplacer("(", " ( ", ")", " ) ").Replace(s)
	f := strings.Fields(s)
	if len(f) == 0 {
		return false
	}
	depth, wantID := 0, true
	for _, t := range f {
		switch t {
		case "(":
			if !wantID {
				return false
			}
			depth++
		case ")":
			if wantID || depth == 0 {
				return false
			}
			depth--
		case "AND", "OR", "WITH":
			if wantID {
				return false
			}
			wantID = true
		default:
			if !wantID || !spdxToken().MatchString(t) {
				return false
			}
			wantID = false
		}
	}
	return depth == 0 && !wantID
}

// DebCopyright returns the license short names of a machine-readable
// Debian copyright file (DEP-5), in order of first appearance; nil when
// the file is not in that format.
func DebCopyright(r io.Reader) []string {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	first := true
	seen := map[string]bool{}
	var out []string
	for sc.Scan() {
		line := sc.Text()
		if first {
			first = false
			if !strings.HasPrefix(line, "Format:") || !strings.Contains(line, "copyright-format") {
				return nil
			}
			continue
		}
		v, ok := strings.CutPrefix(line, "License:")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		// "GPL-2+ or Artistic" — split expressions into names
		for _, part := range splitLicense(v) {
			if !seen[part] {
				seen[part] = true
				out = append(out, part)
			}
		}
	}
	return out
}

func splitLicense(v string) []string {
	v = strings.NewReplacer("(", " ", ")", " ", ",", " ").Replace(v)
	var out []string
	for _, f := range strings.Fields(v) {
		switch strings.ToLower(f) {
		case "and", "or", "with", "exception":
			continue
		}
		out = append(out, f)
	}
	return out
}

// ---------------------------------------------------------------- writers

func uuid() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

var spdxIDBad = lazyre.New(`[^A-Za-z0-9.\-]+`)

// SPDX renders the document as SPDX 2.3 JSON.
func SPDX(d Doc) ([]byte, error) {
	type ref struct {
		Category string `json:"referenceCategory"`
		Type     string `json:"referenceType"`
		Locator  string `json:"referenceLocator"`
	}
	type pkgT struct {
		Name             string `json:"name"`
		SPDXID           string `json:"SPDXID"`
		VersionInfo      string `json:"versionInfo,omitempty"`
		Supplier         string `json:"supplier,omitempty"`
		DownloadLocation string `json:"downloadLocation"`
		FilesAnalyzed    bool   `json:"filesAnalyzed"`
		LicenseConcluded string `json:"licenseConcluded"`
		LicenseDeclared  string `json:"licenseDeclared"`
		LicenseComments  string `json:"licenseComments,omitempty"`
		CopyrightText    string `json:"copyrightText"`
		Comment          string `json:"comment,omitempty"`
		ExternalRefs     []ref  `json:"externalRefs,omitempty"`
	}
	type rel struct {
		Element string `json:"spdxElementId"`
		Type    string `json:"relationshipType"`
		Related string `json:"relatedSpdxElement"`
	}
	doc := struct {
		SPDXVersion       string `json:"spdxVersion"`
		DataLicense       string `json:"dataLicense"`
		SPDXID            string `json:"SPDXID"`
		Name              string `json:"name"`
		DocumentNamespace string `json:"documentNamespace"`
		CreationInfo      struct {
			Created  string   `json:"created"`
			Creators []string `json:"creators"`
		} `json:"creationInfo"`
		Packages      []pkgT `json:"packages"`
		Relationships []rel  `json:"relationships"`
	}{SPDXVersion: "SPDX-2.3", DataLicense: "CC0-1.0", SPDXID: "SPDXRef-DOCUMENT", Name: d.Name,
		Packages: []pkgT{}, Relationships: []rel{}}
	doc.DocumentNamespace = "https://getod.invalid/spdx/" + esc(d.Name) + "-" + uuid()
	doc.CreationInfo.Created = created(d).Format(time.RFC3339)
	doc.CreationInfo.Creators = []string{"Tool: " + d.Tool}
	used := map[string]int{}
	for _, c := range d.Components {
		id := "SPDXRef-Package-" + spdxIDBad().ReplaceAllString(c.Store+"-"+c.Name, "-")
		if n := used[id]; n > 0 {
			used[id]++
			id = fmt.Sprintf("%s-%d", id, n+1)
		} else {
			used[id] = 1
		}
		p := pkgT{Name: c.Name, SPDXID: id, VersionInfo: c.Version, DownloadLocation: "NOASSERTION",
			LicenseConcluded: "NOASSERTION", LicenseDeclared: "NOASSERTION", CopyrightText: "NOASSERTION"}
		if c.Supplier != "" {
			p.Supplier = "Organization: " + c.Supplier
		}
		if c.License != "" {
			if !c.LicenseText && IsSPDXExpression(c.License) {
				p.LicenseDeclared = c.License
			} else {
				p.LicenseComments = "declared by the distribution: " + c.License
			}
		}
		if c.Store != "" {
			p.Comment = "installed in getod store " + c.Store
		}
		if c.PURL != "" {
			p.ExternalRefs = []ref{{"PACKAGE-MANAGER", "purl", c.PURL}}
		}
		doc.Packages = append(doc.Packages, p)
		doc.Relationships = append(doc.Relationships, rel{"SPDXRef-DOCUMENT", "DESCRIBES", id})
	}
	return json.MarshalIndent(doc, "", "  ")
}

type entity struct {
	Name string `json:"name"`
}

// CycloneDX renders the document as CycloneDX 1.5 JSON.
func CycloneDX(d Doc) ([]byte, error) {
	type license struct {
		Expression string  `json:"expression,omitempty"`
		License    *entity `json:"license,omitempty"`
	}
	type prop struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	}
	type comp struct {
		Type       string    `json:"type"`
		BOMRef     string    `json:"bom-ref"`
		Supplier   *entity   `json:"supplier,omitempty"`
		Name       string    `json:"name"`
		Version    string    `json:"version,omitempty"`
		Licenses   []license `json:"licenses,omitempty"`
		PURL       string    `json:"purl,omitempty"`
		Properties []prop    `json:"properties,omitempty"`
	}
	type tool struct {
		Type    string `json:"type"`
		Name    string `json:"name"`
		Version string `json:"version,omitempty"`
	}
	doc := struct {
		BOMFormat    string `json:"bomFormat"`
		SpecVersion  string `json:"specVersion"`
		SerialNumber string `json:"serialNumber"`
		Version      int    `json:"version"`
		Metadata     struct {
			Timestamp string `json:"timestamp"`
			Tools     struct {
				Components []tool `json:"components"`
			} `json:"tools"`
			Component *tool `json:"component,omitempty"`
		} `json:"metadata"`
		Components []comp `json:"components"`
	}{BOMFormat: "CycloneDX", SpecVersion: "1.5", SerialNumber: "urn:uuid:" + uuid(), Version: 1, Components: []comp{}}
	doc.Metadata.Timestamp = created(d).Format(time.RFC3339)
	name, ver, _ := strings.Cut(d.Tool, "-")
	doc.Metadata.Tools.Components = []tool{{Type: "application", Name: name, Version: ver}}
	doc.Metadata.Component = &tool{Type: "operating-system", Name: d.Name}
	seen := map[string]int{}
	for _, c := range d.Components {
		ref := c.PURL
		if ref == "" {
			ref = c.Store + ":" + c.Name + "@" + c.Version
		}
		if n := seen[ref]; n > 0 {
			seen[ref]++
			ref = fmt.Sprintf("%s#%d", ref, n+1)
		} else {
			seen[ref] = 1
		}
		x := comp{Type: "library", BOMRef: ref, Name: c.Name, Version: c.Version, PURL: c.PURL}
		if c.Supplier != "" {
			x.Supplier = &entity{c.Supplier}
		}
		if c.License != "" {
			if !c.LicenseText && IsSPDXExpression(c.License) {
				x.Licenses = []license{{Expression: c.License}}
			} else {
				x.Licenses = []license{{License: &entity{c.License}}}
			}
		}
		if c.Store != "" {
			x.Properties = append(x.Properties, prop{"getod:store", c.Store})
		}
		doc.Components = append(doc.Components, x)
	}
	return json.MarshalIndent(doc, "", "  ")
}

func created(d Doc) time.Time {
	if d.Created.IsZero() {
		return time.Now().UTC()
	}
	return d.Created.UTC()
}
