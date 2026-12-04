// Package deb implements Debian-style apt repositories (Debian, Ubuntu, Termux).
package deb

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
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
)

func init() { backend.Register(Backend{}) }

// Backend is the deb backend.
type Backend struct{}

func (Backend) Name() string { return "deb" }

func (Backend) BaseSet(src *config.Source) []string {
	if src.Flavor == "termux" {
		return []string{"termux-tools", "bash", "coreutils", "ca-certificates"}
	}
	// Packages with "Essential: yes" are added by the store as well: Debian
	// packages depend on them implicitly.
	return []string{"base-files", "base-passwd", "libc6", "libc-bin", "dash", "bash", "coreutils", "ca-certificates", "debianutils", "dpkg", "debconf", "sed", "grep", "findutils", "gzip", "tar", "diffutils", "mawk", "perl-base"}
}

// Stanza is one RFC822-style paragraph.
type Stanza map[string]string

// ParseStanzas parses a Packages/Release style file.
func ParseStanzas(r io.Reader, fn func(Stanza)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	st := Stanza{}
	last := ""
	for sc.Scan() {
		line := sc.Text()
		if strings.TrimSpace(line) == "" {
			if len(st) > 0 {
				fn(st)
				st = Stanza{}
			}
			last = ""
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			if last != "" {
				st[last] += "\n" + strings.TrimSpace(line)
			}
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		last = k
		st[k] = strings.TrimSpace(v)
	}
	if len(st) > 0 {
		fn(st)
	}
	return sc.Err()
}

type releaseFile struct {
	path string
	size int64
	sum  string
}

func parseRelease(b []byte) (Stanza, map[string]releaseFile) {
	var rel Stanza
	ParseStanzas(bytes.NewReader(b), func(s Stanza) {
		if rel == nil {
			rel = s
		}
	})
	files := map[string]releaseFile{}
	for _, line := range strings.Split(rel["SHA256"], "\n") {
		f := strings.Fields(line)
		if len(f) == 3 {
			sz, _ := strconv.ParseInt(f[1], 10, 64)
			files[f[2]] = releaseFile{path: f[2], size: sz, sum: "sha256:" + f[0]}
		}
	}
	return rel, files
}

// release fetches and verifies InRelease and returns its file list plus a
// URL builder for paths under dists/<suite>/.
func release(ctx context.Context, env *backend.Env, src *config.Source) (map[string]releaseFile, func(string) []string, []string, error) {
	var bases []string
	for _, u := range src.BaseURLs() {
		bases = append(bases, strings.TrimRight(src.Expand(u, ""), "/"))
	}
	urls := func(rel string) []string {
		var out []string
		for _, b := range bases {
			out = append(out, b+"/dists/"+src.Suite+"/"+rel)
		}
		return out
	}
	inrel := backend.HTTPCache(env.Paths, src.Name, "InRelease")
	if err := env.FetchMeta(ctx, urls("InRelease"), inrel, fetch.Opts{Conditional: true}); err != nil {
		return nil, nil, nil, err
	}
	raw, err := os.ReadFile(inrel)
	if err != nil {
		return nil, nil, nil, err
	}
	var body []byte
	if src.Verify == "strict" {
		ring, err := verify.Keyring(src.Flavor, src.Keys...)
		if err != nil {
			return nil, nil, nil, err
		}
		body, err = verify.ClearSigned(ring, raw)
		if err != nil {
			os.Remove(inrel + ".meta")
			return nil, nil, nil, fmt.Errorf("%s InRelease: %w", src.Name, err)
		}
	} else {
		body = stripClearsign(raw)
	}
	rel, files := parseRelease(body)
	if vu := rel["Valid-Until"]; vu != "" && src.Verify == "strict" {
		if t, err := time.Parse(time.RFC1123, vu); err == nil && time.Now().After(t) {
			return nil, nil, nil, fmt.Errorf("%s: Release file expired on %s", src.Name, vu)
		}
	}
	return files, urls, bases, nil
}

func (b Backend) Sync(ctx context.Context, env *backend.Env, src *config.Source) (*pkg.Index, error) {
	a := src.ArchName()
	ix := &pkg.Index{Source: src.Name, Backend: "deb", Flavor: src.Flavor, Arch: a, Updated: time.Now()}
	files, urls, bases, err := release(ctx, env, src)
	if err != nil {
		return nil, err
	}
	comps := src.Components
	chosenFiles := make([]*releaseFile, len(comps))
	err = backend.ForEach(len(comps), func(i int) error {
		comp := comps[i]
		var chosen *releaseFile
		for _, ext := range []string{".xz", ".gz", ""} {
			if f, ok := files[comp+"/binary-"+a+"/Packages"+ext]; ok {
				chosen = &f
				break
			}
		}
		if chosen == nil {
			env.Warnf("%s: no Packages for %s/%s", src.Name, comp, a)
			return nil
		}
		dest := backend.HTTPCache(env.Paths, src.Name, chosen.path)
		if err := env.FetchMeta(ctx, urls(chosen.path), dest, fetch.Opts{Checksum: chosen.sum, Size: chosen.size}); err != nil {
			return err
		}
		chosenFiles[i] = chosen
		return nil
	})
	if err != nil {
		return nil, err
	}
	if env.Unchanged() {
		return nil, backend.ErrUnchanged
	}
	parsed := make([][]*pkg.Package, len(comps))
	err = backend.ForEach(len(comps), func(i int) error {
		chosen := chosenFiles[i]
		if chosen == nil {
			return nil
		}
		comp := comps[i]
		f, err := os.Open(backend.HTTPCache(env.Paths, src.Name, chosen.path))
		if err != nil {
			return err
		}
		defer f.Close()
		r, err := archive.Decompress(f)
		if err != nil {
			return err
		}
		defer r.Close()
		parsed[i], err = backend.ParseChunked(r, []byte("\n\n"), 4<<20, func(b []byte) ([]*pkg.Package, error) {
			var out []*pkg.Package
			err := ParseStanzas(bytes.NewReader(b), func(s Stanza) {
				if p := stanzaToPkg(s); p != nil {
					p.Source, p.Repo, p.BaseURL = src.Name, comp, bases[0]
					out = append(out, p)
				}
			})
			return out, err
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	for _, ps := range parsed {
		ix.Packages = append(ix.Packages, ps...)
	}
	if len(ix.Packages) == 0 {
		return nil, errors.New("no packages found")
	}
	return ix, nil
}

func stripClearsign(b []byte) []byte {
	s := string(b)
	if i := strings.Index(s, "\n\n"); strings.HasPrefix(s, "-----BEGIN PGP SIGNED") && i > 0 {
		s = s[i+2:]
		if j := strings.Index(s, "-----BEGIN PGP SIGNATURE"); j > 0 {
			s = s[:j]
		}
	}
	return []byte(s)
}

// ParsePackages parses a Packages file (as found in /var/lib/apt/lists).
func ParsePackages(r io.Reader) ([]*pkg.Package, error) {
	var out []*pkg.Package
	err := ParseStanzas(r, func(s Stanza) {
		if p := stanzaToPkg(s); p != nil {
			out = append(out, p)
		}
	})
	return out, err
}

func stanzaToPkg(s Stanza) *pkg.Package {
	if s["Package"] == "" || s["Filename"] == "" {
		return nil
	}
	p := &pkg.Package{
		Name: s["Package"], Version: s["Version"], Arch: s["Architecture"],
		Filename: s["Filename"], Section: s["Section"], Priority: s["Priority"],
		URL: s["Homepage"], Maintainer: s["Maintainer"], Essential: s["Essential"] == "yes",
		MultiArch: s["Multi-Arch"],
	}
	if d := s["Description"]; d != "" {
		p.Description, _, _ = strings.Cut(d, "\n")
	}
	if src := s["Source"]; src != "" {
		p.Origin, _, _ = strings.Cut(src, " ")
	}
	p.Size, _ = strconv.ParseInt(s["Size"], 10, 64)
	if is, err := strconv.ParseInt(s["Installed-Size"], 10, 64); err == nil {
		p.InstalledSize = is * 1024
	}
	switch {
	case s["SHA256"] != "":
		p.Checksum = "sha256:" + s["SHA256"]
	case s["SHA512"] != "":
		p.Checksum = "sha512:" + s["SHA512"]
	case s["MD5sum"] != "":
		p.Checksum = "md5:" + s["MD5sum"]
	}
	p.Depends = append(pkg.ParseDepList(s["Pre-Depends"]), pkg.ParseDepList(s["Depends"])...)
	p.Provides = pkg.ParseAtomList(s["Provides"])
	p.Conflicts = append(pkg.ParseAtomList(s["Conflicts"]), pkg.ParseAtomList(s["Breaks"])...)
	p.Replaces = pkg.ParseAtomList(s["Replaces"])
	return p
}

// infoFiles are the control members dpkg keeps in /var/lib/dpkg/info.
var infoFiles = []string{"preinst", "postinst", "prerm", "postrm", "config", "templates", "triggers", "shlibs", "symbols"}

// InfoName is the name dpkg gives a package's files in /var/lib/dpkg/info:
// the package name, with ":arch" for Multi-Arch: same packages.
func InfoName(p *pkg.Package) string {
	if p.MultiArch == "same" && p.Arch != "" {
		return p.Name + ":" + p.Arch
	}
	return p.Name
}

// Extract unpacks a .deb into root.
func (Backend) Extract(env *backend.Env, src *config.Source, p *pkg.Package, file, root string) (*backend.Extracted, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	x := &archive.Extractor{Root: root}
	ex := &backend.Extracted{}
	var ctrl map[string][]byte
	gotData := false
	err = archive.ReadAr(f, func(e *archive.ArEntry) error {
		switch {
		case strings.HasPrefix(e.Name, "control.tar"):
			c, err := archive.ReadTarFiles(e.Data, func(string) bool { return true })
			if err != nil {
				return fmt.Errorf("control: %w", err)
			}
			ctrl = c
		case strings.HasPrefix(e.Name, "data.tar"):
			gotData = true
			if err := x.Tar(e.Data, nil); err != nil {
				return fmt.Errorf("data: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p.NV(), err)
	}
	if !gotData {
		return nil, fmt.Errorf("%s: no data member", p.NV())
	}
	// Keep the control files dpkg keeps in /var/lib/dpkg/info: debconf finds a
	// package's templates and config script next to its postinst there, and
	// maintainer scripts run from there (see store.debInfoScript).
	for _, name := range infoFiles {
		b, ok := ctrl[name]
		if !ok {
			continue
		}
		mode := fs.FileMode(0o644)
		if name != "templates" && name != "triggers" && name != "shlibs" && name != "symbols" {
			mode = 0o755
		}
		if err := x.Add("var/lib/dpkg/info/"+InfoName(p)+"."+name, mode, tar.TypeReg, "", bytes.NewReader(b)); err != nil {
			return nil, fmt.Errorf("%s: %s: %w", p.NV(), name, err)
		}
	}
	ex.Entries, ex.Skipped = x.Entries, x.Skipped
	scripts := []struct {
		file, phase string
		args        []string
	}{
		{"preinst", "pre-install", []string{"install"}},
		{"postinst", "post-install", []string{"configure", ""}},
		{"prerm", "pre-remove", []string{"remove"}},
		{"postrm", "post-remove", []string{"remove"}},
	}
	for _, s := range scripts {
		if b, ok := ctrl[s.file]; ok {
			ex.Scripts = append(ex.Scripts, backend.Script{Phase: s.phase, Body: string(b), Args: s.args})
		}
	}
	if c, ok := ctrl["conffiles"]; ok {
		for _, l := range strings.Split(string(c), "\n") {
			if l = strings.TrimSpace(l); l != "" {
				ex.Conffiles = append(ex.Conffiles, strings.TrimPrefix(l, "/"))
			}
		}
	}
	return ex, nil
}

// SyncFiles downloads the Contents indexes listed in the signed InRelease.
func (b Backend) SyncFiles(ctx context.Context, env *backend.Env, src *config.Source) ([]string, error) {
	files, urls, _, err := release(ctx, env, src)
	if err != nil {
		return nil, err
	}
	a := src.ArchName()
	pick := func(base string) *releaseFile {
		for _, ext := range []string{".gz", ".xz", ""} {
			if f, ok := files[base+ext]; ok {
				return &f
			}
		}
		return nil
	}
	var want []*releaseFile
	for _, comp := range src.Components {
		for _, n := range []string{comp + "/Contents-" + a, comp + "/Contents-all"} {
			if f := pick(n); f != nil {
				want = append(want, f)
			}
		}
	}
	if len(want) == 0 { // Ubuntu, Termux: one file at the top of the suite
		for _, n := range []string{"Contents-" + a, "Contents-all"} {
			if f := pick(n); f != nil {
				want = append(want, f)
			}
		}
	}
	if len(want) == 0 {
		return nil, errors.New("the repository publishes no Contents files")
	}
	var out []string
	for _, f := range want {
		dest := backend.HTTPCache(env.Paths, src.Name, f.path)
		if err := env.FetchMeta(ctx, urls(f.path), dest, fetch.Opts{Checksum: f.sum, Size: f.size, Label: src.Name + " " + f.path}); err != nil {
			return nil, err
		}
		out = append(out, dest)
	}
	return out, nil
}

// ScanFiles streams Contents files: "path   section/pkg[,section/pkg…]".
func (b Backend) ScanFiles(src *config.Source, files []string, fn func(pkg, path string) bool) error {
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
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 64*1024), 1<<20)
		stop := false
		for sc.Scan() && !stop {
			line := sc.Text()
			i := strings.LastIndexAny(line, " \t")
			if i <= 0 {
				continue
			}
			file := strings.TrimRight(line[:i], " \t")
			locs := line[i+1:]
			if locs == "LOCATION" {
				continue
			}
			for _, loc := range strings.Split(locs, ",") {
				name := loc[strings.LastIndexByte(loc, '/')+1:]
				if !fn(name, "/"+strings.TrimPrefix(file, "/")) {
					stop = true
					break
				}
			}
		}
		err = sc.Err()
		r.Close()
		f.Close()
		if err != nil {
			return err
		}
		if stop {
			return nil
		}
	}
	return nil
}
