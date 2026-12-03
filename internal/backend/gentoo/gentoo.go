// Package gentoo implements Gentoo's official binary package hosts
// (binpkgs: a Packages index and GPKG archives).
package gentoo

import (
	"archive/tar"
	"bufio"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/IgorCielniak/lpm/internal/lazyre"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/IgorCielniak/lpm/internal/archive"
	"github.com/IgorCielniak/lpm/internal/backend"
	"github.com/IgorCielniak/lpm/internal/backend/deb"
	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/pkg"
	"github.com/IgorCielniak/lpm/internal/verify"
	"github.com/IgorCielniak/lpm/internal/version"
)

func init() { backend.Register(Backend{}) }

// Backend is the Gentoo binhost backend.
type Backend struct{}

func (Backend) Name() string { return "gentoo" }

// ParserRevision 2: blockers with USE dependencies are not conflicts.
func (Backend) ParserRevision() int { return 2 }

func (Backend) BaseSet(*config.Source) []string {
	// with the tools ebuild phases take for granted (Gentoo's @system has them)
	return []string{"sys-apps/baselayout", "sys-libs/glibc", "app-shells/bash", "sys-apps/coreutils", "app-misc/ca-certificates",
		"sys-apps/sed", "sys-apps/gawk", "sys-apps/findutils", "sys-apps/grep"}
}

func (b Backend) Sync(ctx context.Context, env *backend.Env, src *config.Source) (*pkg.Index, error) {
	base := src.Expand(src.URL, "")
	var urls []string
	for _, u := range src.BaseURLs() {
		urls = append(urls, src.Expand(u, "")+"/Packages")
	}
	dest := backend.HTTPCache(env.Paths, src.Name, "Packages")
	if err := env.FetchMeta(ctx, urls, dest, fetch.Opts{Conditional: true, Label: src.Name}); err != nil {
		return nil, err
	}
	if env.Unchanged() {
		return nil, backend.ErrUnchanged
	}
	f, err := os.Open(dest)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r, err := archive.Decompress(f)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	pkgs, err := ParsePackages(r)
	if err != nil {
		return nil, err
	}
	for _, p := range pkgs {
		p.Source, p.BaseURL = src.Name, base
	}
	ix := &pkg.Index{Source: src.Name, Backend: "gentoo", Flavor: src.Flavor, Arch: src.ArchName(), Updated: time.Now(), Packages: pkgs}
	if len(pkgs) == 0 {
		return nil, errors.New("empty Packages index")
	}
	return ix, nil
}

var cpvRe = lazyre.New(`^(.+?)-(\d[^-]*(?:-r\d+)?)$`)

// SplitCPV splits "app-misc/tmux-3.6a-r1" into ("app-misc/tmux", "3.6a-r1").
func SplitCPV(cpv string) (string, string) {
	if m := cpvRe().FindStringSubmatch(cpv); m != nil {
		return m[1], m[2]
	}
	return cpv, ""
}

// ParsePackages parses a binhost Packages index. Several builds of the same
// version (different USE flags) are reduced to one: builds without SELinux
// preferred, then the newest build id.
func ParsePackages(r io.Reader) ([]*pkg.Package, error) {
	type build struct {
		p       *pkg.Package
		id      int
		selinux bool
	}
	best := map[string]*build{}
	var order []string
	err := deb.ParseStanzas(r, func(s deb.Stanza) {
		cpv := s["CPV"]
		if cpv == "" || s["PATH"] == "" {
			return // the header stanza
		}
		name, ver := SplitCPV(cpv)
		if ver == "" {
			return
		}
		id, _ := strconv.Atoi(s["BUILD_ID"])
		selinux := strings.Contains(" "+s["USE"]+" ", " selinux ")
		cur := best[cpv]
		if cur != nil && (cur.selinux == selinux && cur.id >= id || !cur.selinux && selinux) {
			return
		}
		p := &pkg.Package{Name: name, Version: ver, Arch: s["ARCH"], Filename: s["PATH"], License: s["LICENSE"],
			Section: strings.SplitN(name, "/", 2)[0], Origin: name}
		if _, short, ok := strings.Cut(name, "/"); ok {
			p.Provides = append(p.Provides, version.Constraint{Name: short, Op: version.EQ, Version: ver})
			p.Description = short + " (" + p.Section + ")"
		}
		p.Size, _ = strconv.ParseInt(s["SIZE"], 10, 64)
		if v := s["SHA1"]; v != "" {
			p.Checksum = "sha1:" + v
		} else if v := s["MD5"]; v != "" {
			p.Checksum = "md5:" + v
		}
		p.Depends, p.Conflicts = ParseDeps(s["RDEPEND"])
		for _, so := range sonames(s["PROVIDES"]) {
			p.Provides = append(p.Provides, version.Constraint{Name: "so:" + so})
		}
		if cur == nil {
			order = append(order, cpv)
		}
		best[cpv] = &build{p: p, id: id, selinux: selinux}
	})
	out := make([]*pkg.Package, 0, len(order))
	for _, cpv := range order {
		out = append(out, best[cpv].p)
	}
	return out, err
}

// sonames reads "x86_64: libfoo.so.1 libbar.so.2" lists.
func sonames(s string) []string {
	var out []string
	for _, f := range strings.Fields(s) {
		if !strings.HasSuffix(f, ":") {
			out = append(out, f)
		}
	}
	return out
}

var atomRe = lazyre.New(`^(!{0,2})(<=|>=|<|>|=|~)?([A-Za-z0-9+_.-]+/[A-Za-z0-9+_-]+?)(?:-(\d[^:\[]*?))?(\*)?(?::[^\[]*)?(?:\[.*\])?$`)

// ParseAtom converts a Gentoo dependency atom.
func ParseAtom(a string) (c version.Constraint, blocker bool, ok bool) {
	m := atomRe().FindStringSubmatch(a)
	if m == nil {
		return c, false, false
	}
	c.Name = m[3]
	if m[4] != "" {
		c.Version = m[4]
		switch {
		case m[2] == "=" && m[5] == "*":
			c.Op = version.Fuz
		case m[2] == "~":
			c.Op = version.Fuz
			if i := strings.LastIndex(c.Version, "-r"); i > 0 {
				c.Version = c.Version[:i]
			}
		default:
			c.Op = version.NormalizeOp(m[2])
		}
	}
	return c, m[1] != "", true
}

// ParseDeps parses an (already USE-reduced) RDEPEND string: atoms,
// "|| ( … )" alternatives and "!" blockers. Conditional groups "flag? ( … )"
// that may remain are skipped.
func ParseDeps(s string) (deps []pkg.Dep, conflicts []version.Constraint) {
	toks := strings.Fields(s)
	var parseGroup func(i int) (pkg.Dep, int)
	// parseGroup reads "( … )" starting at toks[i]=="(" and returns the
	// first atom of each member (an approximation for nested all-of groups).
	parseGroup = func(i int) (pkg.Dep, int) {
		var d pkg.Dep
		depth := 0
		for ; i < len(toks); i++ {
			switch t := toks[i]; {
			case t == "(":
				depth++
			case t == ")":
				depth--
				if depth == 0 {
					return d, i
				}
			case strings.HasSuffix(t, "?") || t == "||":
			default:
				if c, blk, ok := ParseAtom(t); ok && !blk && depth >= 1 {
					d = append(d, c)
				}
			}
		}
		return d, i
	}
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		switch {
		case t == "||" && i+1 < len(toks) && toks[i+1] == "(":
			d, end := parseGroup(i + 1)
			if len(d) > 0 {
				deps = append(deps, d)
			}
			i = end
		case strings.HasSuffix(t, "?") && i+1 < len(toks) && toks[i+1] == "(":
			_, end := parseGroup(i + 1) // unevaluated USE conditional: skip
			i = end
		case t == "(" || t == ")":
		default:
			c, blk, ok := ParseAtom(t)
			if !ok {
				continue
			}
			if blk {
				// a blocker with a USE dependency (!sys-libs/glibc[vanilla]) only
				// applies to builds with certain flags; the binhost's builds are
				// made to fit together, so it is not a conflict here
				if !strings.Contains(t, "[") {
					conflicts = append(conflicts, c)
				}
			} else {
				deps = append(deps, pkg.Dep{c})
			}
		}
	}
	return
}

// ---------------------------------------------------------------- packages

// members walks the outer GPKG tar, calling fn for each member.
func walk(file string, fn func(name string, r io.Reader) error) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	tr := tar.NewReader(bufio.NewReaderSize(f, 1<<20))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := h.Name
		if i := strings.IndexByte(name, '/'); i >= 0 {
			name = name[i+1:]
		}
		if err := fn(name, tr); err != nil {
			return err
		}
	}
}

// VerifyPackage checks the GPKG's signed Manifest and every member's SHA-512.
func (Backend) VerifyPackage(ctx context.Context, env *backend.Env, src *config.Source, p *pkg.Package, file string) error {
	ring, err := verify.Keyring("gentoo", src.Keys...)
	if err != nil {
		return err
	}
	sums := map[string]string{}
	got := map[string]string{}
	err = walk(file, func(name string, r io.Reader) error {
		if name == "Manifest" {
			raw, err := io.ReadAll(r)
			if err != nil {
				return err
			}
			body, err := verify.ClearSigned(ring, raw)
			if err != nil {
				return err
			}
			for _, line := range strings.Split(string(body), "\n") {
				f := strings.Fields(line)
				if len(f) >= 4 && f[0] == "DATA" {
					for i := 3; i+1 < len(f); i += 2 {
						if f[i] == "SHA512" {
							sums[f[1]] = f[i+1]
						}
					}
				}
			}
			return nil
		}
		h := sha512.New()
		if _, err := io.Copy(h, r); err != nil {
			return err
		}
		got[name] = hex.EncodeToString(h.Sum(nil))
		return nil
	})
	if err != nil {
		return err
	}
	if len(sums) == 0 {
		return errors.New("package has no signed Manifest")
	}
	for name, want := range sums {
		if got[name] != want {
			return fmt.Errorf("%s: SHA-512 mismatch", name)
		}
	}
	for name := range got {
		if _, ok := sums[name]; !ok {
			return fmt.Errorf("%s is not covered by the Manifest", name)
		}
	}
	return nil
}

// Extract unpacks the image member (stripping its "image/" prefix), writes
// the package's /var/db/pkg entry and returns its ebuild phases as scripts.
func (Backend) Extract(env *backend.Env, src *config.Source, p *pkg.Package, file, root string) (*backend.Extracted, error) {
	x := &archive.Extractor{Root: root}
	x.Map = func(rel string) string {
		if rel == "image" {
			return ""
		}
		return strings.TrimPrefix(rel, "image/")
	}
	found := false
	var md map[string][]byte
	err := walk(file, func(name string, r io.Reader) error {
		if strings.HasSuffix(name, ".sig") {
			return nil
		}
		if strings.HasPrefix(name, "metadata.tar") {
			var err error
			md, err = archive.ReadTarFiles(r, func(n string) bool { return strings.HasPrefix(n, "metadata/") })
			return err
		}
		if !strings.HasPrefix(name, "image.tar") {
			return nil
		}
		found = true
		return x.Tar(r, nil)
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p.NV(), err)
	}
	if !found {
		return nil, fmt.Errorf("%s: no image in package", p.NV())
	}
	ex := &backend.Extracted{Entries: x.Entries, Skipped: x.Skipped}
	if md != nil {
		vdb, err := writeVDB(root, md, x.Entries)
		if err != nil {
			return nil, fmt.Errorf("%s: /var/db/pkg: %w", p.NV(), err)
		}
		ex.Entries = append(ex.Entries, vdb...)
		ex.Scripts = ebuildScripts(md)
	}
	return ex, nil
}
