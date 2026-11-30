// Package rpm implements rpm-md repositories (Fedora, openSUSE, …).
package rpm

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/IgorCielniak/lpm/internal/archive"
	"github.com/IgorCielniak/lpm/internal/backend"
	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/pkg"
	"github.com/IgorCielniak/lpm/internal/version"
)

func init() { backend.Register(Backend{}) }

// Backend is the rpm backend.
type Backend struct{}

func (Backend) Name() string { return "rpm" }

func (Backend) BaseSet(*config.Source) []string {
	return []string{"setup", "filesystem", "glibc", "bash", "coreutils", "ca-certificates"}
}

type repomd struct {
	Data []struct {
		Type     string `xml:"type,attr"`
		Checksum struct {
			Type  string `xml:"type,attr"`
			Value string `xml:",chardata"`
		} `xml:"checksum"`
		Location struct {
			Href string `xml:"href,attr"`
		} `xml:"location"`
		Size int64 `xml:"size"`
	} `xml:"data"`
}

func (b Backend) Sync(ctx context.Context, env *backend.Env, src *config.Source) (*pkg.Index, error) {
	a := src.ArchName()
	ix := &pkg.Index{Source: src.Name, Backend: "rpm", Flavor: src.Flavor, Arch: a, Updated: time.Now()}
	var bases []string
	for _, u := range src.BaseURLs() {
		bases = append(bases, src.Expand(u, ""))
	}
	urls := func(rel string) []string {
		var out []string
		for _, b := range bases {
			out = append(out, b+"/"+rel)
		}
		return out
	}
	mdPath := backend.HTTPCache(env.Paths, src.Name, "repomd.xml")
	if _, err := env.Fetch.Fetch(ctx, urls("repodata/repomd.xml"), mdPath, fetch.Opts{Conditional: true}); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(mdPath)
	if err != nil {
		return nil, err
	}
	var md repomd
	if err := xml.Unmarshal(raw, &md); err != nil {
		os.Remove(mdPath + ".meta")
		return nil, fmt.Errorf("repomd.xml: %w", err)
	}
	for _, d := range md.Data {
		if d.Type != "primary" {
			continue
		}
		dest := backend.HTTPCache(env.Paths, src.Name, "primary"+ext(d.Location.Href))
		sum := strings.ToLower(d.Checksum.Type) + ":" + strings.TrimSpace(d.Checksum.Value)
		if d.Checksum.Type == "sha" {
			sum = "sha1:" + strings.TrimSpace(d.Checksum.Value)
		}
		if _, err := env.Fetch.Fetch(ctx, urls(d.Location.Href), dest, fetch.Opts{Checksum: sum, Size: d.Size, Label: src.Name}); err != nil {
			return nil, err
		}
		f, err := os.Open(dest)
		if err != nil {
			return nil, err
		}
		r, err := archive.Decompress(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		pkgs, err := ParsePrimary(r, map[string]bool{a: true, "noarch": true})
		r.Close()
		f.Close()
		if err != nil {
			return nil, fmt.Errorf("primary.xml: %w", err)
		}
		for _, p := range pkgs {
			p.Source, p.BaseURL = src.Name, bases[0]
		}
		ix.Packages = append(ix.Packages, pkgs...)
	}
	if len(ix.Packages) == 0 {
		return nil, errors.New("no packages in primary metadata")
	}
	return ix, nil
}

func ext(href string) string {
	for _, e := range []string{".xml.zst", ".xml.gz", ".xml.xz", ".xml.bz2", ".xml"} {
		if strings.HasSuffix(href, e) {
			return e
		}
	}
	return ".xml"
}

type xEntry struct {
	Name  string `xml:"name,attr"`
	Flags string `xml:"flags,attr"`
	Epoch string `xml:"epoch,attr"`
	Ver   string `xml:"ver,attr"`
	Rel   string `xml:"rel,attr"`
}

type xPkg struct {
	Name    string `xml:"name"`
	Arch    string `xml:"arch"`
	Version struct {
		Epoch string `xml:"epoch,attr"`
		Ver   string `xml:"ver,attr"`
		Rel   string `xml:"rel,attr"`
	} `xml:"version"`
	Checksum struct {
		Type  string `xml:"type,attr"`
		Value string `xml:",chardata"`
	} `xml:"checksum"`
	Summary  string `xml:"summary"`
	URL      string `xml:"url"`
	Packager string `xml:"packager"`
	Size     struct {
		Package   int64 `xml:"package,attr"`
		Installed int64 `xml:"installed,attr"`
	} `xml:"size"`
	Location struct {
		Href string `xml:"href,attr"`
	} `xml:"location"`
	Format struct {
		License   string   `xml:"license"`
		Group     string   `xml:"group"`
		SourceRPM string   `xml:"sourcerpm"`
		Provides  []xEntry `xml:"provides>entry"`
		Requires  []xEntry `xml:"requires>entry"`
		Conflicts []xEntry `xml:"conflicts>entry"`
		Obsoletes []xEntry `xml:"obsoletes>entry"`
		Files     []string `xml:"file"`
	} `xml:"format"`
}

func evr(e, v, r string) string {
	s := v
	if r != "" {
		s += "-" + r
	}
	if e != "" && e != "0" {
		s = e + ":" + s
	}
	return s
}

func entryAtom(e xEntry) version.Constraint {
	c := version.Constraint{Name: e.Name}
	if e.Flags != "" && e.Ver != "" {
		switch e.Flags {
		case "EQ":
			c.Op = version.EQ
		case "LT":
			c.Op = version.LT
		case "LE":
			c.Op = version.LE
		case "GT":
			c.Op = version.GT
		case "GE":
			c.Op = version.GE
		}
		c.Version = evr(e.Epoch, e.Ver, e.Rel)
	}
	return c
}

// richDep converts an rpm boolean dependency into lpm deps (best effort).
func richDep(s string) []pkg.Dep {
	s = strings.TrimSpace(s)
	for strings.HasPrefix(s, "(") && strings.HasSuffix(s, ")") {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	if strings.Contains(s, " if ") || strings.Contains(s, " unless ") || strings.Contains(s, " with ") || strings.Contains(s, " without ") {
		return nil // conditional dependency: ignore
	}
	if strings.Contains(s, "(") {
		return nil // nested: ignore
	}
	if strings.Contains(s, " and ") {
		var out []pkg.Dep
		for _, p := range strings.Split(s, " and ") {
			out = append(out, pkg.Dep{version.ParseAtom(p)})
		}
		return out
	}
	var d pkg.Dep
	for _, p := range strings.Split(s, " or ") {
		d = append(d, version.ParseAtom(p))
	}
	return []pkg.Dep{d}
}

// ParsePrimary streams primary.xml, keeping packages for the given arches.
func ParsePrimary(r io.Reader, arches map[string]bool) ([]*pkg.Package, error) {
	dec := xml.NewDecoder(bufio.NewReaderSize(r, 1<<20))
	var out []*pkg.Package
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "package" {
			continue
		}
		var x xPkg
		if err := dec.DecodeElement(&x, &se); err != nil {
			return out, err
		}
		if arches != nil && !arches[x.Arch] {
			continue
		}
		p := &pkg.Package{
			Name: x.Name, Arch: x.Arch, Version: evr(x.Version.Epoch, x.Version.Ver, x.Version.Rel),
			Description: x.Summary, URL: x.URL, Maintainer: x.Packager, License: x.Format.License,
			Section: x.Format.Group, Size: x.Size.Package, InstalledSize: x.Size.Installed,
			Filename: x.Location.Href, Files: x.Format.Files,
		}
		ct := strings.ToLower(x.Checksum.Type)
		if ct == "sha" {
			ct = "sha1"
		}
		p.Checksum = ct + ":" + strings.TrimSpace(x.Checksum.Value)
		if s := x.Format.SourceRPM; s != "" {
			p.Origin = strings.TrimSuffix(s, ".src.rpm")
		}
		for _, e := range x.Format.Provides {
			p.Provides = append(p.Provides, entryAtom(e))
		}
		for _, f := range x.Format.Files {
			p.Provides = append(p.Provides, version.Constraint{Name: f})
		}
		seen := map[string]bool{}
		for _, e := range x.Format.Requires {
			if strings.HasPrefix(e.Name, "rpmlib(") || seen[e.Name] {
				continue
			}
			seen[e.Name] = true
			if strings.HasPrefix(e.Name, "(") {
				p.Depends = append(p.Depends, richDep(e.Name)...)
				continue
			}
			p.Depends = append(p.Depends, pkg.Dep{entryAtom(e)})
		}
		for _, e := range x.Format.Conflicts {
			p.Conflicts = append(p.Conflicts, entryAtom(e))
		}
		for _, e := range x.Format.Obsoletes {
			p.Replaces = append(p.Replaces, entryAtom(e))
		}
		out = append(out, p)
	}
}

// ---------------------------------------------------------------- .rpm files

const (
	tagPreIn      = 1023
	tagPostIn     = 1024
	tagPreUn      = 1025
	tagPostUn     = 1026
	tagPreInProg  = 1085
	tagPostInProg = 1086
	tagPreUnProg  = 1087
	tagPostUnProg = 1088
)

type header struct {
	entries map[int32]hdrEntry
	data    []byte
}

type hdrEntry struct {
	typ, off, count int32
}

func readHeader(r io.Reader, pad bool) (*header, int64, error) {
	var pre [16]byte
	if _, err := io.ReadFull(r, pre[:]); err != nil {
		return nil, 0, err
	}
	if pre[0] != 0x8e || pre[1] != 0xad || pre[2] != 0xe8 {
		return nil, 0, errors.New("rpm: bad header magic")
	}
	n := int32(binary.BigEndian.Uint32(pre[8:12]))
	dsize := int32(binary.BigEndian.Uint32(pre[12:16]))
	if n < 0 || n > 1<<20 || dsize < 0 || dsize > 1<<28 {
		return nil, 0, errors.New("rpm: header too large")
	}
	idx := make([]byte, 16*n)
	if _, err := io.ReadFull(r, idx); err != nil {
		return nil, 0, err
	}
	h := &header{entries: map[int32]hdrEntry{}, data: make([]byte, dsize)}
	if _, err := io.ReadFull(r, h.data); err != nil {
		return nil, 0, err
	}
	for i := int32(0); i < n; i++ {
		e := idx[i*16:]
		h.entries[int32(binary.BigEndian.Uint32(e[0:4]))] = hdrEntry{
			typ: int32(binary.BigEndian.Uint32(e[4:8])), off: int32(binary.BigEndian.Uint32(e[8:12])),
			count: int32(binary.BigEndian.Uint32(e[12:16])),
		}
	}
	total := int64(16 + 16*n + dsize)
	if pad && total%8 != 0 {
		p := 8 - total%8
		if _, err := io.CopyN(io.Discard, r, p); err != nil {
			return nil, 0, err
		}
		total += p
	}
	return h, total, nil
}

func (h *header) str(tag int32) string {
	e, ok := h.entries[tag]
	if !ok || e.off < 0 || int(e.off) >= len(h.data) {
		return ""
	}
	switch e.typ {
	case 6, 8, 9: // STRING, STRING_ARRAY, I18NSTRING: first string
		b := h.data[e.off:]
		if i := strings.IndexByte(string(b), 0); i >= 0 {
			return string(b[:i])
		}
		return string(b)
	}
	return ""
}

// Extract unpacks an .rpm into root.
func (Backend) Extract(env *backend.Env, src *config.Source, p *pkg.Package, file, root string) (*backend.Extracted, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, 256*1024)
	lead := make([]byte, 96)
	if _, err := io.ReadFull(br, lead); err != nil || lead[0] != 0xed || lead[1] != 0xab {
		return nil, fmt.Errorf("%s: not an rpm", p.NV())
	}
	if _, _, err := readHeader(br, true); err != nil { // signature header
		return nil, fmt.Errorf("%s: signature header: %w", p.NV(), err)
	}
	h, _, err := readHeader(br, false)
	if err != nil {
		return nil, fmt.Errorf("%s: header: %w", p.NV(), err)
	}
	payload, err := archive.Decompress(br)
	if err != nil {
		return nil, fmt.Errorf("%s: payload: %w", p.NV(), err)
	}
	defer payload.Close()
	x := &archive.Extractor{Root: root}
	links := map[uint32]string{} // inode -> first path for hardlinks
	err = archive.ReadCpio(payload, func(e *archive.CpioEntry) error {
		typ, mode := archive.CpioMode(e.Mode)
		if typ == 0 || e.Name == "." {
			return nil
		}
		if typ == '0' && e.Nlink > 1 {
			if first, ok := links[e.Ino]; ok && e.Size == 0 {
				return x.Add(e.Name, mode, '1', first, nil)
			}
			if e.Size > 0 {
				links[e.Ino] = e.Name
			}
		}
		return x.Add(e.Name, mode, typ, e.Linkname, e.Data)
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p.NV(), err)
	}
	ex := &backend.Extracted{Entries: x.Entries, Skipped: x.Skipped}
	add := func(body, prog, phase string) {
		if body == "" && prog == "" {
			return
		}
		if prog == "" || prog == "<lua>" {
			if prog == "<lua>" {
				env.Logf("%s: skipping lua %s scriptlet", p.Name, phase)
				return
			}
			prog = "/bin/sh"
		}
		ex.Scripts = append(ex.Scripts, backend.Script{Phase: phase, Body: "#!" + prog + "\n" + body, Args: []string{"1"}})
	}
	add(h.str(tagPreIn), h.str(tagPreInProg), "pre-install")
	add(h.str(tagPostIn), h.str(tagPostInProg), "post-install")
	add(h.str(tagPreUn), h.str(tagPreUnProg), "pre-remove")
	add(h.str(tagPostUn), h.str(tagPostUnProg), "post-remove")
	_ = strconv.Itoa
	return ex, nil
}
