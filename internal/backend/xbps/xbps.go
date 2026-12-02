// Package xbps implements Void Linux repositories.
package xbps

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"github.com/IgorCielniak/lpm/internal/lazyre"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/IgorCielniak/lpm/internal/archive"
	"github.com/IgorCielniak/lpm/internal/backend"
	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/pkg"
	"github.com/IgorCielniak/lpm/internal/verify"
	"github.com/IgorCielniak/lpm/internal/version"
)

func init() { backend.Register(Backend{}) }

// Backend is the xbps backend.
type Backend struct{}

func (Backend) Name() string { return "xbps" }

func (Backend) BaseSet(src *config.Source) []string {
	libc := "glibc"
	if src.Flavor == "void-musl" {
		libc = "musl"
	}
	return []string{"base-files", libc, "bash", "dash", "coreutils", "ca-certificates"}
}

func repoArch(src *config.Source) string {
	a := src.ArchName()
	if src.Flavor == "void-musl" && !strings.HasSuffix(a, "-musl") {
		a += "-musl"
	}
	return a
}

func (b Backend) Sync(ctx context.Context, env *backend.Env, src *config.Source) (*pkg.Index, error) {
	a := repoArch(src)
	ix := &pkg.Index{Source: src.Name, Backend: "xbps", Flavor: src.Flavor, Arch: a, Updated: time.Now()}
	repos := src.Components
	if len(repos) == 0 {
		repos = []string{""}
	}
	err := backend.ForEach(len(repos), func(i int) error {
		repo := repos[i]
		var urls []string
		for _, u := range src.BaseURLs() {
			base := src.Expand(u, repo)
			if repo != "" {
				base += "/" + repo
			}
			urls = append(urls, base+"/"+a+"-repodata")
		}
		dest := backend.HTTPCache(env.Paths, src.Name, repo+a+"-repodata")
		return env.FetchMeta(ctx, urls, dest, fetch.Opts{Conditional: true, Label: src.Name})
	})
	if err != nil {
		return nil, err
	}
	if env.Unchanged() {
		return nil, backend.ErrUnchanged
	}
	parsed := make([][]*pkg.Package, len(repos))
	err = backend.ForEach(len(repos), func(i int) error {
		repo := repos[i]
		dest := backend.HTTPCache(env.Paths, src.Name, repo+a+"-repodata")
		f, err := os.Open(dest)
		if err != nil {
			return err
		}
		files, err := archive.ReadTarFiles(f, func(n string) bool { return n == "index.plist" })
		f.Close()
		if err != nil || files["index.plist"] == nil {
			os.Remove(dest + ".meta")
			return fmt.Errorf("%s: bad repodata: %v", src.Name, err)
		}
		pkgs, err := ParseIndex(files["index.plist"])
		if err != nil {
			return err
		}
		base := src.Expand(src.URL, repo)
		if repo != "" {
			base += "/" + repo
		}
		for _, p := range pkgs {
			p.Source, p.Repo, p.BaseURL = src.Name, repo, base
		}
		parsed[i] = pkgs
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, ps := range parsed {
		ix.Packages = append(ix.Packages, ps...)
	}
	return ix, nil
}

// ---------------------------------------------------------------- plist

// DecodePlist decodes an XML property list into Go values.
func DecodePlist(data []byte) (any, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local != "plist" {
			return decodeValue(dec, se)
		}
	}
}

func decodeValue(dec *xml.Decoder, se xml.StartElement) (any, error) {
	switch se.Name.Local {
	case "dict":
		m := map[string]any{}
		var key string
		for {
			tok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			switch t := tok.(type) {
			case xml.StartElement:
				if t.Name.Local == "key" {
					var k string
					if err := dec.DecodeElement(&k, &t); err != nil {
						return nil, err
					}
					key = k
					continue
				}
				v, err := decodeValue(dec, t)
				if err != nil {
					return nil, err
				}
				m[key] = v
			case xml.EndElement:
				return m, nil
			}
		}
	case "array":
		var a []any
		for {
			tok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			switch t := tok.(type) {
			case xml.StartElement:
				v, err := decodeValue(dec, t)
				if err != nil {
					return nil, err
				}
				a = append(a, v)
			case xml.EndElement:
				return a, nil
			}
		}
	case "true", "false":
		dec.Skip()
		return se.Name.Local == "true", nil
	case "integer":
		var s string
		if err := dec.DecodeElement(&s, &se); err != nil {
			return nil, err
		}
		n, _ := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
		return n, nil
	default: // string, data, date, real
		var s string
		if err := dec.DecodeElement(&s, &se); err != nil {
			return nil, err
		}
		return s, nil
	}
}

func str(m map[string]any, k string) string { s, _ := m[k].(string); return s }
func strs(m map[string]any, k string) []string {
	a, _ := m[k].([]any)
	var out []string
	for _, x := range a {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
func num(m map[string]any, k string) int64 { n, _ := m[k].(int64); return n }

var pkgverRe = lazyre.New(`^(.+)-([^-]+_[0-9]+)$`)

// SplitPkgver splits "foo-1.2_3" into ("foo", "1.2_3").
func SplitPkgver(s string) (string, string) {
	if m := pkgverRe().FindStringSubmatch(s); m != nil {
		return m[1], m[2]
	}
	return s, ""
}

func pattern(s string) version.Constraint {
	if strings.ContainsAny(s, "<>=~") {
		return version.ParseAtom(s)
	}
	if strings.ContainsAny(s, "*?[") { // glob pattern: name only
		n, _ := SplitPkgver(s)
		return version.Constraint{Name: strings.TrimRight(n, "-*?")}
	}
	if n, v := SplitPkgver(s); v != "" {
		return version.Constraint{Name: n, Op: version.EQ, Version: v}
	}
	return version.Constraint{Name: s}
}

// ParseIndex parses index.plist.
func ParseIndex(data []byte) ([]*pkg.Package, error) {
	v, err := DecodePlist(data)
	if err != nil {
		return nil, fmt.Errorf("index.plist: %w", err)
	}
	root, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("index.plist: not a dict")
	}
	var out []*pkg.Package
	for name, raw := range root {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		pv := str(m, "pkgver")
		_, ver := SplitPkgver(pv)
		arch := str(m, "architecture")
		p := &pkg.Package{
			Name: name, Version: ver, Arch: arch, Description: str(m, "short_desc"),
			URL: str(m, "homepage"), License: str(m, "license"), Maintainer: str(m, "maintainer"),
			Size: num(m, "filename-size"), InstalledSize: num(m, "installed_size"),
			Filename: pv + "." + arch + ".xbps",
		}
		if s := str(m, "filename-sha256"); s != "" {
			p.Checksum = "sha256:" + s
		}
		for _, d := range strs(m, "run_depends") {
			p.Depends = append(p.Depends, pkg.Dep{pattern(d)})
		}
		for _, d := range strs(m, "shlib-requires") {
			p.Depends = append(p.Depends, pkg.Dep{{Name: "so:" + d}})
		}
		for _, d := range strs(m, "shlib-provides") {
			p.Provides = append(p.Provides, version.Constraint{Name: "so:" + d})
		}
		for _, d := range strs(m, "provides") {
			c := pattern(d)
			p.Provides = append(p.Provides, c)
		}
		for _, d := range strs(m, "conflicts") {
			p.Conflicts = append(p.Conflicts, pattern(d))
		}
		for _, d := range strs(m, "replaces") {
			p.Replaces = append(p.Replaces, pattern(d))
		}
		out = append(out, p)
	}
	return out, nil
}

// Extract unpacks an .xbps into root.
func (Backend) Extract(env *backend.Env, src *config.Source, p *pkg.Package, file, root string) (*backend.Extracted, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	x := &archive.Extractor{Root: root}
	x.Capture = func(rel string) bool { return rel == "INSTALL" || rel == "REMOVE" }
	x.Map = func(rel string) string {
		if rel == "props.plist" || rel == "files.plist" {
			return ""
		}
		return rel
	}
	if err := x.Tar(f, func(n string) bool { return false }); err != nil {
		return nil, fmt.Errorf("%s: %w", p.NV(), err)
	}
	ex := &backend.Extracted{Entries: x.Entries, Skipped: x.Skipped}
	a := p.Arch
	if b := x.Captured["INSTALL"]; len(b) > 0 {
		ex.Scripts = append(ex.Scripts,
			backend.Script{Phase: "pre-install", Body: string(b), Args: []string{"pre", p.Name, p.Version, "no", "no", a}},
			backend.Script{Phase: "post-install", Body: string(b), Args: []string{"post", p.Name, p.Version, "no", "no", a}})
	}
	if b := x.Captured["REMOVE"]; len(b) > 0 {
		ex.Scripts = append(ex.Scripts,
			backend.Script{Phase: "pre-remove", Body: string(b), Args: []string{"pre", p.Name, p.Version, "no", "no", a}},
			backend.Script{Phase: "post-remove", Body: string(b), Args: []string{"post", p.Name, p.Version, "no", "no", a}})
	}
	return ex, nil
}

// VerifyPackage checks the package's .sig2 (RSA, SHA-256) against Void's key.
func (Backend) VerifyPackage(ctx context.Context, env *backend.Env, src *config.Source, p *pkg.Package, file string) error {
	keys, err := verify.RSAPublicKeys("void")
	if err != nil {
		return err
	}
	for _, kf := range src.Keys {
		if b, err := os.ReadFile(kf); err == nil {
			if k, err := verify.ParseRSAPEM(b); err == nil {
				keys = append(keys, k)
			}
		}
	}
	var urls []string
	for _, u := range backend.PackageURLs(src, p) {
		urls = append(urls, u+".sig2")
	}
	sigPath := file + ".sig2"
	if _, err := env.Fetch.Fetch(ctx, urls, sigPath, fetch.Opts{}); err != nil {
		return fmt.Errorf("package is not signed: %w", err)
	}
	sig, err := os.ReadFile(sigPath)
	if err != nil {
		return err
	}
	if err := verify.RSAFileSHA256(keys, file, sig); err != nil {
		os.Remove(sigPath)
		return err
	}
	return nil
}
