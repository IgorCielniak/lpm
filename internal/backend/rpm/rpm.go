// Package rpm implements rpm-md repositories (Fedora, openSUSE, …).
package rpm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/IgorCielniak/getod/internal/archive"
	"github.com/IgorCielniak/getod/internal/backend"
	"github.com/IgorCielniak/getod/internal/config"
	"github.com/IgorCielniak/getod/internal/fetch"
	"github.com/IgorCielniak/getod/internal/pkg"
	"github.com/IgorCielniak/getod/internal/verify"
	"github.com/IgorCielniak/getod/internal/version"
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
	repos := src.Components
	if len(repos) == 0 {
		repos = []string{""}
	}
	// repositories are fetched concurrently: each needs a metalink round
	// trip to MirrorManager before its mirror can be asked anything
	fetched := make([]*fetchedRepo, len(repos))
	errs := make([]error, len(repos))
	var wg sync.WaitGroup
	for i, repo := range repos {
		wg.Add(1)
		go func(i int, repo string) {
			defer wg.Done()
			repo = src.Expand(repo, "")
			bases, mdSum := b.mirrors(ctx, env, src, repo, i == 0)
			if len(bases) == 0 {
				errs[i] = fmt.Errorf("%s: no mirrors for %s", src.Name, repo)
				return
			}
			fr, err := fetchRepo(ctx, env, src, repo, bases, mdSum, "primary")
			if err != nil && repo != "" {
				err = fmt.Errorf("%s: %w", repo, err)
			}
			fetched[i], errs[i] = fr, err
		}(i, repo)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	if env.Unchanged() {
		return nil, backend.ErrUnchanged
	}
	parsed := make([][]*pkg.Package, len(fetched))
	for i, fr := range fetched {
		wg.Add(1)
		go func(i int, fr *fetchedRepo) {
			defer wg.Done()
			parsed[i], errs[i] = parseRepo(src, fr)
		}(i, fr)
	}
	wg.Wait()
	for i := range parsed {
		if errs[i] != nil {
			return nil, errs[i]
		}
		ix.Packages = append(ix.Packages, parsed[i]...)
	}
	if len(ix.Packages) == 0 {
		return nil, errors.New("no packages in primary metadata")
	}
	return ix, nil
}

// mirrors returns repo base URLs (best first) and, when a metalink was used,
// the expected repomd.xml checksum.
func (b Backend) mirrors(ctx context.Context, env *backend.Env, src *config.Source, repo string, primary bool) ([]string, string) {
	var bases []string
	sum := ""
	if src.Metalink != "" {
		u := src.Expand(src.Metalink, repo)
		if data, err := env.Fetch.GetBytes(ctx, []string{u}); err == nil {
			ml, s, err := ParseMetalink(data)
			if err == nil {
				bases, sum = ml, s
			} else {
				env.Warnf("%s: metalink: %v", src.Name, err)
			}
		} else {
			env.Warnf("%s: metalink unavailable (%v); using %s", src.Name, err, src.URL)
		}
		if len(bases) > 5 {
			bases = bases[:5]
		}
	}
	if len(bases) == 0 && (primary || src.Metalink == "") {
		for _, u := range src.BaseURLs() {
			bases = append(bases, src.Expand(u, repo))
		}
	}
	return bases, sum
}

type metalink struct {
	Files []struct {
		Name   string `xml:"name,attr"`
		Hashes []struct {
			Type  string `xml:"type,attr"`
			Value string `xml:",chardata"`
		} `xml:"verification>hash"`
		URLs []struct {
			Protocol   string `xml:"protocol,attr"`
			Preference int    `xml:"preference,attr"`
			Value      string `xml:",chardata"`
		} `xml:"resources>url"`
	} `xml:"files>file"`
}

// ParseMetalink extracts https mirror base URLs (by preference) and the
// sha256 of repomd.xml from a MirrorManager metalink.
func ParseMetalink(data []byte) ([]string, string, error) {
	var ml metalink
	if err := xml.Unmarshal(data, &ml); err != nil {
		return nil, "", err
	}
	for _, f := range ml.Files {
		if f.Name != "repomd.xml" {
			continue
		}
		sum := ""
		for _, h := range f.Hashes {
			if h.Type == "sha256" {
				sum = "sha256:" + strings.TrimSpace(h.Value)
			}
		}
		urls := f.URLs
		sort.SliceStable(urls, func(i, j int) bool { return urls[i].Preference > urls[j].Preference })
		var bases []string
		for _, u := range urls {
			v := strings.TrimSpace(u.Value)
			if u.Protocol != "https" || !strings.HasSuffix(v, "/repodata/repomd.xml") {
				continue
			}
			bases = append(bases, strings.TrimSuffix(v, "/repodata/repomd.xml"))
		}
		if len(bases) == 0 {
			return nil, "", errors.New("no https mirrors listed")
		}
		return bases, sum, nil
	}
	return nil, "", errors.New("no repomd.xml entry")
}

type fetchedRepo struct {
	repo, base string
	primaries  []string // files of the requested metadata kind
}

// fetchRepo downloads one rpm-md repository's metadata from the first
// working mirror.
func fetchRepo(ctx context.Context, env *backend.Env, src *config.Source, repo string, bases []string, mdSum string, kind string) (*fetchedRepo, error) {
	tag := repo
	if tag == "" {
		tag = "main"
	}
	var lastErr error
	for _, base := range bases {
		mdPath := backend.HTTPCache(env.Paths, src.Name, tag+"-repomd.xml")
		if err := env.FetchMeta(ctx, []string{base + "/repodata/repomd.xml"}, mdPath, fetch.Opts{Checksum: mdSum, Conditional: mdSum == ""}); err != nil {
			lastErr = err
			env.Logf("%s: %s: %v", src.Name, base, err)
			continue
		}
		raw, err := os.ReadFile(mdPath)
		if err != nil {
			return nil, err
		}
		var md repomd
		if err := xml.Unmarshal(raw, &md); err != nil {
			os.Remove(mdPath + ".meta")
			lastErr = fmt.Errorf("repomd.xml: %w", err)
			continue
		}
		fr := &fetchedRepo{repo: repo, base: base}
		ok := true
		for _, d := range md.Data {
			if d.Type != kind {
				continue
			}
			dest := backend.HTTPCache(env.Paths, src.Name, tag+"-"+kind+ext(d.Location.Href))
			sum := strings.ToLower(d.Checksum.Type) + ":" + strings.TrimSpace(d.Checksum.Value)
			if d.Checksum.Type == "sha" {
				sum = "sha1:" + strings.TrimSpace(d.Checksum.Value)
			}
			if err := env.FetchMeta(ctx, []string{base + "/" + d.Location.Href}, dest, fetch.Opts{Checksum: sum, Size: d.Size, Label: src.Name}); err != nil {
				lastErr, ok = err, false
				break
			}
			fr.primaries = append(fr.primaries, dest)
		}
		if ok {
			return fr, nil
		}
	}
	return nil, lastErr
}

func parseRepo(src *config.Source, fr *fetchedRepo) ([]*pkg.Package, error) {
	a := src.ArchName()
	var out []*pkg.Package
	for _, dest := range fr.primaries {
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
			p.Source, p.BaseURL, p.Repo = src.Name, fr.base, fr.repo
		}
		out = append(out, pkgs...)
	}
	return out, nil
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

// richDep converts an rpm boolean dependency into getod deps (best effort).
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
	return parsePrimaryParallel(r, arches, 8<<20)
}

// parsePrimaryParallel cuts the document after </package> tags and parses
// the pieces on all CPUs; the scanner ignores everything outside <package>
// elements, so each piece parses on its own.
func parsePrimaryParallel(r io.Reader, arches map[string]bool, chunk int) ([]*pkg.Package, error) {
	return backend.ParseChunked(r, []byte("</package>"), chunk, func(b []byte) ([]*pkg.Package, error) {
		return parsePrimaryFast(bytes.NewReader(b), arches)
	})
}

// parsePrimaryStd is the encoding/xml reference implementation, kept for
// cross-checking the fast scanner in tests.
func parsePrimaryStd(r io.Reader, arches map[string]bool) ([]*pkg.Package, error) {
	dec := xml.NewDecoder(bufio.NewReaderSize(r, 1<<20))
	var out []*pkg.Package
	var x *xPkg
	var text *string // destination for character data
	var buf []byte
	var list *[]xEntry
	attr := func(se xml.StartElement, name string) string {
		for _, a := range se.Attr {
			if a.Name.Local == name {
				return a.Value
			}
		}
		return ""
	}
	for {
		tok, err := dec.RawToken()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if x == nil {
				if t.Name.Local == "package" {
					x = &xPkg{}
				}
				continue
			}
			text = nil
			switch t.Name.Space + ":" + t.Name.Local {
			case ":name":
				text = &x.Name
			case ":arch":
				text = &x.Arch
			case ":summary":
				text = &x.Summary
			case ":url":
				text = &x.URL
			case ":packager":
				text = &x.Packager
			case ":checksum":
				x.Checksum.Type = attr(t, "type")
				text = &x.Checksum.Value
			case ":version":
				x.Version.Epoch, x.Version.Ver, x.Version.Rel = attr(t, "epoch"), attr(t, "ver"), attr(t, "rel")
			case ":size":
				x.Size.Package, _ = strconv.ParseInt(attr(t, "package"), 10, 64)
				x.Size.Installed, _ = strconv.ParseInt(attr(t, "installed"), 10, 64)
			case ":location":
				x.Location.Href = attr(t, "href")
			case "rpm:license":
				text = &x.Format.License
			case "rpm:group":
				text = &x.Format.Group
			case "rpm:sourcerpm":
				text = &x.Format.SourceRPM
			case "rpm:provides":
				list = &x.Format.Provides
			case "rpm:requires":
				list = &x.Format.Requires
			case "rpm:conflicts":
				list = &x.Format.Conflicts
			case "rpm:obsoletes":
				list = &x.Format.Obsoletes
			case "rpm:recommends", "rpm:suggests", "rpm:supplements", "rpm:enhances":
				list = nil
			case "rpm:entry":
				if list != nil {
					*list = append(*list, xEntry{Name: attr(t, "name"), Flags: attr(t, "flags"),
						Epoch: attr(t, "epoch"), Ver: attr(t, "ver"), Rel: attr(t, "rel")})
				}
			case ":file":
				x.Format.Files = append(x.Format.Files, "")
				text = &x.Format.Files[len(x.Format.Files)-1]
			}
			buf = buf[:0]
		case xml.CharData:
			if text != nil {
				buf = append(buf, t...)
			}
		case xml.EndElement:
			if x == nil {
				continue
			}
			if text != nil {
				*text = string(buf)
				text = nil
			}
			switch t.Name.Local {
			case "provides", "requires", "conflicts", "obsoletes", "recommends", "suggests", "supplements", "enhances":
				list = nil
			case "package":
				if arches == nil || arches[x.Arch] {
					out = append(out, xpkgToPkg(x))
				}
				x = nil
			}
		}
	}
}

func xpkgToPkg(x *xPkg) *pkg.Package {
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
	return p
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
	raw     []byte // the header exactly as stored (what signatures cover)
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
	h.raw = make([]byte, 0, 16+len(idx)+len(h.data))
	h.raw = append(append(append(h.raw, pre[:]...), idx...), h.data...)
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

// bin returns a BIN tag's bytes.
func (h *header) bin(tag int32) []byte {
	e, ok := h.entries[tag]
	if !ok || e.typ != 7 || e.off < 0 || int(e.off)+int(e.count) > len(h.data) {
		return nil
	}
	return h.data[e.off : e.off+e.count]
}

// int32v returns the first value of an INT32 tag.
func (h *header) int32v(tag int32) (int32, bool) {
	e, ok := h.entries[tag]
	if !ok || e.typ != 4 || int(e.off)+4 > len(h.data) {
		return 0, false
	}
	return int32(binary.BigEndian.Uint32(h.data[e.off:])), true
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
	err = extractCpio(payload, x)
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

// Signature header tags.
const (
	sigTagDSA            = 267 // OpenPGP DSA signature of the header
	sigTagRSA            = 268 // OpenPGP RSA/EdDSA signature of the header
	sigTagSHA256         = 273 // hex SHA-256 of the header
	sigTagOpenPGP        = 278 // rpm v6: base64 OpenPGP signatures (string array)
	tagPayloadDigest     = 5092
	tagPayloadDigestAlgo = 5093
)

// VerifyPackage checks an rpm's header signature with the source's keys,
// then the header's own SHA-256 and the payload digest the header records,
// so signature → header → payload is one chain.
func (Backend) VerifyPackage(ctx context.Context, env *backend.Env, src *config.Source, p *pkg.Package, file string) error {
	ring, err := verify.Keyring(src.Flavor, src.Keys...)
	if err != nil {
		return err
	}
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, 256*1024)
	lead := make([]byte, 96)
	if _, err := io.ReadFull(br, lead); err != nil || lead[0] != 0xed || lead[1] != 0xab {
		return errors.New("not an rpm")
	}
	sigh, _, err := readHeader(br, true)
	if err != nil {
		return fmt.Errorf("signature header: %w", err)
	}
	h, _, err := readHeader(br, false)
	if err != nil {
		return fmt.Errorf("header: %w", err)
	}
	var sigs [][]byte
	if b := sigh.bin(sigTagRSA); b != nil {
		sigs = append(sigs, b)
	}
	if b := sigh.bin(sigTagDSA); b != nil {
		sigs = append(sigs, b)
	}
	if e, ok := sigh.entries[sigTagOpenPGP]; ok && (e.typ == 8 || e.typ == 6) {
		for _, s64 := range sigh.strs(sigTagOpenPGP) {
			if b, err := base64.StdEncoding.DecodeString(s64); err == nil {
				sigs = append(sigs, b)
			}
		}
	}
	if len(sigs) == 0 {
		return errors.New("package is not signed")
	}
	var sigErr error
	ok := false
	for _, sig := range sigs {
		if sigErr = verify.DetachedReader(ring, bytes.NewReader(h.raw), sig); sigErr == nil {
			ok = true
			break
		}
	}
	if !ok {
		return sigErr
	}
	if want := sigh.str(sigTagSHA256); want != "" {
		if got := verify.Bytes("sha256", h.raw); got != want {
			return errors.New("header SHA-256 mismatch")
		}
	}
	want := h.str(tagPayloadDigest)
	if want == "" {
		return errors.New("header records no payload digest")
	}
	algo := "sha256"
	if a, ok := h.int32v(tagPayloadDigestAlgo); ok {
		switch a {
		case 8:
			algo = "sha256"
		case 9:
			algo = "sha384"
		case 10:
			algo = "sha512"
		case 2:
			algo = "sha1"
		default:
			return fmt.Errorf("unsupported payload digest algorithm %d", a)
		}
	}
	hh, err := verify.NewHash(algo)
	if err != nil {
		return err
	}
	if _, err := io.Copy(hh, br); err != nil {
		return err
	}
	if hex.EncodeToString(hh.Sum(nil)) != want {
		return errors.New("payload digest mismatch")
	}
	return nil
}

// strs returns every string of a STRING_ARRAY tag.
func (h *header) strs(tag int32) []string {
	e, ok := h.entries[tag]
	if !ok || e.off < 0 || int(e.off) >= len(h.data) {
		return nil
	}
	parts := strings.SplitN(string(h.data[e.off:]), "\x00", int(e.count)+1)
	if len(parts) > int(e.count) {
		parts = parts[:e.count]
	}
	return parts
}

// SyncFiles downloads filelists.xml for every repository of the source.
func (b Backend) SyncFiles(ctx context.Context, env *backend.Env, src *config.Source) ([]string, error) {
	repos := src.Components
	if len(repos) == 0 {
		repos = []string{""}
	}
	var out []string
	for i, repo := range repos {
		repo = src.Expand(repo, "")
		bases, mdSum := b.mirrors(ctx, env, src, repo, i == 0)
		fr, err := fetchRepo(ctx, env, src, repo, bases, mdSum, "filelists")
		if err != nil {
			return nil, err
		}
		out = append(out, fr.primaries...)
	}
	if len(out) == 0 {
		return nil, errors.New("the repository publishes no filelists")
	}
	return out, nil
}

// ScanFiles streams filelists.xml: <package name= arch=><file>…</file>.
func (Backend) ScanFiles(src *config.Source, files []string, fn func(pkg, path string) bool) error {
	arches := map[string]bool{src.ArchName(): true, "noarch": true}
	for _, path := range files {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		r, err := archive.Decompress(f)
		if err != nil {
			f.Close()
			return err
		}
		sc := newScanner(r)
		var name string
		keep, inFile, isDir := false, false, false
		stop := false
		for !stop {
			err := sc.next()
			if err == io.EOF {
				break
			}
			if err != nil {
				r.Close()
				f.Close()
				return err
			}
			switch sc.kind {
			case tStart:
				_, local := sc.local()
				switch local {
				case "package":
					name, keep = sc.attr("name"), arches[sc.attr("arch")]
				case "file":
					inFile, isDir = true, sc.attr("type") == "dir"
				}
			case tText:
				if inFile && keep && !isDir {
					if !fn(name, string(sc.text)) {
						stop = true
					}
				}
			case tEnd:
				inFile = false
			}
		}
		r.Close()
		f.Close()
		if stop {
			return nil
		}
	}
	return nil
}

// extractCpio writes an rpm cpio payload through x.
func extractCpio(payload io.Reader, x *archive.Extractor) error {
	var err error
	// newc hard links: every name of an inode is listed, but only the LAST
	// entry carries the data; the earlier ones have size 0. Defer those
	// names until the data arrives, then link them to it.
	type pending struct {
		names []string
		mode  fs.FileMode
	}
	deferred := map[uint32]*pending{}
	err = archive.ReadCpio(payload, func(e *archive.CpioEntry) error {
		typ, mode := archive.CpioMode(e.Mode)
		if typ == 0 || e.Name == "." {
			return nil
		}
		if typ == '0' && e.Nlink > 1 {
			if e.Size == 0 {
				d := deferred[e.Ino]
				if d == nil {
					d = &pending{mode: mode}
					deferred[e.Ino] = d
				}
				d.names = append(d.names, e.Name)
				return nil
			}
			if err := x.Add(e.Name, mode, typ, "", e.Data); err != nil {
				return err
			}
			if d := deferred[e.Ino]; d != nil {
				for _, n := range d.names {
					if err := x.Add(n, d.mode, '1', e.Name, nil); err != nil {
						return err
					}
				}
				delete(deferred, e.Ino)
			}
			return nil
		}
		return x.Add(e.Name, mode, typ, e.Linkname, e.Data)
	})
	if err == nil { // links to empty files never get a data entry
		for _, d := range deferred {
			for _, n := range d.names {
				if err = x.Add(n, d.mode, '0', "", bytes.NewReader(nil)); err != nil {
					break
				}
			}
		}
	}
	return err
}

func extractCpioForTest(r io.Reader, root string) error {
	return extractCpio(r, &archive.Extractor{Root: root})
}
