// Package pacman implements Arch Linux style repositories (Arch, Arch Linux ARM, …).
package pacman

import (
	"archive/tar"
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"github.com/IgorCielniak/getod/internal/lazyre"
	"io"
	"os"
	"strconv"
	"strings"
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

// Backend is the pacman backend.
type Backend struct{}

func (Backend) Name() string { return "pacman" }

func (Backend) BaseSet(*config.Source) []string {
	return []string{"filesystem", "glibc", "bash", "coreutils", "ca-certificates", "ca-certificates-mozilla"}
}

func (b Backend) Sync(ctx context.Context, env *backend.Env, src *config.Source) (*pkg.Index, error) {
	ix := &pkg.Index{Source: src.Name, Backend: "pacman", Flavor: src.Flavor, Arch: src.ArchName(), Updated: time.Now()}
	repos := src.Components
	err := backend.ForEach(len(repos), func(i int) error {
		repo := repos[i]
		var urls []string
		for _, u := range src.BaseURLs() {
			urls = append(urls, src.Expand(u, repo)+"/"+repo+".db")
		}
		dest := backend.HTTPCache(env.Paths, src.Name, repo+".db")
		return env.FetchMeta(ctx, urls, dest, fetch.Opts{Conditional: true, Label: src.Name + "/" + repo})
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
		dest := backend.HTTPCache(env.Paths, src.Name, repo+".db")
		f, err := os.Open(dest)
		if err != nil {
			return err
		}
		pkgs, err := ParseDB(f)
		f.Close()
		if err != nil {
			os.Remove(dest + ".meta")
			return fmt.Errorf("%s/%s: %w", src.Name, repo, err)
		}
		base := src.Expand(src.URL, repo)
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

// ParseDB parses a repo .db (compressed tar of */desc files).
func ParseDB(r io.Reader) ([]*pkg.Package, error) {
	dr, err := archive.Decompress(r)
	if err != nil {
		return nil, err
	}
	defer dr.Close()
	tr := tar.NewReader(dr)
	byDir := map[string]*pkg.Package{}
	var order []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		dir, file, ok := strings.Cut(h.Name, "/")
		if !ok || (file != "desc" && file != "depends" && file != "files") {
			continue
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			return nil, err
		}
		p := byDir[dir]
		if p == nil {
			p = &pkg.Package{}
			byDir[dir] = p
			order = append(order, dir)
		}
		applyDesc(p, parseDesc(string(b)))
	}
	out := make([]*pkg.Package, 0, len(order))
	for _, d := range order {
		if p := byDir[d]; p.Name != "" {
			out = append(out, p)
		}
	}
	return out, nil
}

func parseDesc(s string) map[string][]string {
	m := map[string][]string{}
	var key string
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimRight(line, "\r")
		switch {
		case strings.HasPrefix(line, "%") && strings.HasSuffix(line, "%") && len(line) > 2:
			key = line[1 : len(line)-1]
		case line == "":
			key = ""
		case key != "":
			m[key] = append(m[key], line)
		}
	}
	return m
}

func first(m map[string][]string, k string) string {
	if v := m[k]; len(v) > 0 {
		return v[0]
	}
	return ""
}

func atoms(l []string) []version.Constraint {
	var out []version.Constraint
	for _, a := range l {
		if i := strings.Index(a, ": "); i > 0 { // optdepends description
			a = a[:i]
		}
		out = append(out, version.ParseAtom(a))
	}
	return out
}

func applyDesc(p *pkg.Package, m map[string][]string) {
	if v := first(m, "NAME"); v != "" {
		p.Name = v
	}
	if v := first(m, "VERSION"); v != "" {
		p.Version = v
	}
	if v := first(m, "FILENAME"); v != "" {
		p.Filename = v
	}
	if v := first(m, "DESC"); v != "" {
		p.Description = v
	}
	if v := first(m, "ARCH"); v != "" {
		p.Arch = v
	}
	if v := first(m, "URL"); v != "" {
		p.URL = v
	}
	if v := m["LICENSE"]; len(v) > 0 {
		p.License = strings.Join(v, " ")
	}
	if v := first(m, "BASE"); v != "" {
		p.Origin = v
	}
	if v := first(m, "PACKAGER"); v != "" {
		p.Maintainer = v
	}
	if v := first(m, "CSIZE"); v != "" {
		p.Size, _ = strconv.ParseInt(v, 10, 64)
	}
	if v := first(m, "ISIZE"); v != "" {
		p.InstalledSize, _ = strconv.ParseInt(v, 10, 64)
	}
	if v := first(m, "SHA256SUM"); v != "" {
		p.Checksum = "sha256:" + v
	} else if v := first(m, "MD5SUM"); v != "" && p.Checksum == "" {
		p.Checksum = "md5:" + v
	}
	if v := first(m, "PGPSIG"); v != "" {
		p.Signature = v
	}
	if v := m["GROUPS"]; len(v) > 0 {
		p.Groups = v
	}
	if v := m["DEPENDS"]; len(v) > 0 {
		p.Depends = pkg.Single(atoms(v))
	}
	if v := m["PROVIDES"]; len(v) > 0 {
		p.Provides = atoms(v)
	}
	if v := m["CONFLICTS"]; len(v) > 0 {
		p.Conflicts = atoms(v)
	}
	if v := m["REPLACES"]; len(v) > 0 {
		p.Replaces = atoms(v)
	}
	if v := m["FILES"]; len(v) > 0 {
		p.Files = v
	}
}

var fnRe = lazyre.New(`(?m)^\s*(pre_install|post_install|pre_upgrade|post_upgrade|pre_remove|post_remove)\s*\(\)`)

// Extract unpacks a .pkg.tar.* into root.
func (Backend) Extract(env *backend.Env, src *config.Source, p *pkg.Package, file, root string) (*backend.Extracted, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	x := &archive.Extractor{Root: root}
	x.Capture = func(rel string) bool { return rel == ".INSTALL" }
	x.Map = func(rel string) string {
		if strings.HasPrefix(rel, ".") && !strings.Contains(rel, "/") {
			return "" // .PKGINFO, .MTREE, .BUILDINFO
		}
		return rel
	}
	if err := x.Tar(f, nil); err != nil {
		return nil, fmt.Errorf("%s: %w", p.NV(), err)
	}
	install := x.Captured[".INSTALL"]
	ex := &backend.Extracted{Entries: x.Entries, Skipped: x.Skipped}
	if len(install) > 0 {
		phases := map[string]string{
			"pre_install": "pre-install", "post_install": "post-install",
			"pre_upgrade": "pre-upgrade", "post_upgrade": "post-upgrade",
			"pre_remove": "pre-remove", "post_remove": "post-remove",
		}
		for _, m := range fnRe().FindAllStringSubmatch(string(install), -1) {
			body := "#!/bin/sh\n" + string(install) + "\n" + m[1] + ` "$@"` + "\n"
			ex.Scripts = append(ex.Scripts, backend.Script{Phase: phases[m[1]], Body: body, Args: []string{p.Version}})
		}
	}
	return ex, nil
}

// VerifyPackage checks the package's OpenPGP signature (from the repo
// database's %PGPSIG%, or a .sig file next to the package).
func (Backend) VerifyPackage(ctx context.Context, env *backend.Env, src *config.Source, p *pkg.Package, file string) error {
	ring, err := verify.Keyring(src.Flavor, src.Keys...)
	if err != nil {
		return err
	}
	var sig []byte
	if p.Signature != "" {
		sig, err = base64.StdEncoding.DecodeString(p.Signature)
		if err != nil {
			return fmt.Errorf("bad PGPSIG: %w", err)
		}
	} else {
		var urls []string
		for _, u := range backend.PackageURLs(src, p) {
			urls = append(urls, u+".sig")
		}
		sig, err = env.Fetch.GetBytes(ctx, urls)
		if err != nil {
			return fmt.Errorf("package is not signed: %w", err)
		}
	}
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	return verify.DetachedReader(ring, f, sig)
}

// SyncFiles downloads the <repo>.files databases.
func (Backend) SyncFiles(ctx context.Context, env *backend.Env, src *config.Source) ([]string, error) {
	var out []string
	for _, repo := range src.Components {
		var urls []string
		for _, u := range src.BaseURLs() {
			urls = append(urls, src.Expand(u, repo)+"/"+repo+".files")
		}
		dest := backend.HTTPCache(env.Paths, src.Name, repo+".files")
		if err := env.FetchMeta(ctx, urls, dest, fetch.Opts{Conditional: true, Label: src.Name + " " + repo + ".files"}); err != nil {
			return nil, err
		}
		out = append(out, dest)
	}
	return out, nil
}

// pkgNameFromDir turns "name-ver-rel" into "name".
func pkgNameFromDir(dir string) string {
	for k := 0; k < 2; k++ {
		if i := strings.LastIndexByte(dir, '-'); i > 0 {
			dir = dir[:i]
		}
	}
	return dir
}

// ScanFiles streams the %FILES% sections of .files databases.
func (Backend) ScanFiles(src *config.Source, files []string, fn func(pkg, path string) bool) error {
	for _, path := range files {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		dr, err := archive.Decompress(f)
		if err != nil {
			f.Close()
			return err
		}
		tr := tar.NewReader(dr)
		stop := false
		for !stop {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				dr.Close()
				f.Close()
				return err
			}
			dir, file, ok := strings.Cut(h.Name, "/")
			if !ok || file != "files" {
				continue
			}
			name := pkgNameFromDir(dir)
			sc := bufio.NewScanner(tr)
			sc.Buffer(make([]byte, 64*1024), 1<<20)
			in := false
			for sc.Scan() {
				l := sc.Text()
				if strings.HasPrefix(l, "%") {
					in = l == "%FILES%"
					continue
				}
				if !in || l == "" || strings.HasSuffix(l, "/") {
					continue
				}
				if !fn(name, "/"+l) {
					stop = true
					break
				}
			}
		}
		dr.Close()
		f.Close()
		if stop {
			return nil
		}
	}
	return nil
}
