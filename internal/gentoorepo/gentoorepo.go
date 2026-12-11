// Package gentoorepo uses Gentoo's ebuild repository as a source of build
// recipes: package versions, download URLs, distfile checksums, dependencies,
// the build system (INHERIT) and Gentoo's patches.
//
// The repository comes as the daily snapshot tarball, verified against
// Gentoo's ebuild repository signing key (the signature covers every Manifest,
// so the distfile checksums inherit that trust). It is indexed once per sync:
// metadata/md5-cache gives each ebuild's evaluated variables without running
// bash, the Manifests give sizes and BLAKE2B/SHA512 sums of the distfiles.
package gentoorepo

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha512"
	"encoding/gob"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/ulikunitz/xz"
	"golang.org/x/crypto/blake2b"

	"github.com/IgorCielniak/lpm/internal/version"
)

// pvs orders Gentoo versions (PMS ordering, as apk's).
var pvs version.Scheme = version.APK{}

// SnapshotURL is the daily snapshot; SnapshotURL+".gpgsig" its signature.
const SnapshotURL = "https://distfiles.gentoo.org/snapshots/gentoo-latest.tar.xz"

// DistfilesMirror serves every distfile Gentoo mirrors.
const DistfilesMirror = "https://distfiles.gentoo.org/distfiles"

// Ebuild is one version of a package (from metadata/md5-cache).
type Ebuild struct {
	PV, EAPI, Slot, Keywords, IUSE, Inherit    string
	SrcURI, Depend, BDepend, RDepend, Restrict string
}

// Dist is a distfile entry of a Manifest.
type Dist struct {
	Name            string
	Size            int64
	BLAKE2B, SHA512 string
}

// Package is CATEGORY/PN with its versions.
type Package struct {
	Cat, PN                 string
	Desc, Homepage, License string // of the newest ebuild
	Ebuilds                 []Ebuild
	Dist                    map[string]Dist
}

// Atom is CATEGORY/PN.
func (p *Package) Atom() string { return p.Cat + "/" + p.PN }

// Index is the indexed snapshot.
type Index struct {
	Timestamp string // metadata/timestamp.chk
	Top       string // top directory of the tarball, e.g. gentoo-20261210
	Mirrors   map[string][]string
	Pkgs      map[string]*Package // by atom
}

// openTar returns a tar reader of an xz-compressed (or plain) tarball,
// decompressing with xz(1) when installed (much faster).
// The closer, given complete=false, stops early (killing xz(1)).
func openTar(path string) (*tar.Reader, func(complete bool) error, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	magic := make([]byte, 6)
	io.ReadFull(f, magic)
	f.Seek(0, io.SeekStart)
	if !bytes.Equal(magic, []byte{0xFD, '7', 'z', 'X', 'Z', 0}) {
		return tar.NewReader(bufio.NewReaderSize(f, 1<<20)), func(bool) error { return f.Close() }, nil
	}
	if xzBin, err := exec.LookPath("xz"); err == nil {
		cmd := exec.Command(xzBin, "-dc")
		cmd.Stdin = f
		out, err := cmd.StdoutPipe()
		if err != nil {
			f.Close()
			return nil, nil, err
		}
		if err := cmd.Start(); err != nil {
			f.Close()
			return nil, nil, err
		}
		closer := func(complete bool) error {
			defer f.Close()
			if !complete {
				cmd.Process.Kill()
				cmd.Wait()
				return nil
			}
			io.Copy(io.Discard, out)
			return cmd.Wait()
		}
		return tar.NewReader(bufio.NewReaderSize(out, 1<<20)), closer, nil
	}
	zr, err := xz.NewReader(bufio.NewReaderSize(f, 1<<20))
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return tar.NewReader(zr), func(bool) error { return f.Close() }, nil
}

// Build indexes a snapshot tarball.
func Build(tarball string) (*Index, error) {
	tr, closer, err := openTar(tarball)
	if err != nil {
		return nil, err
	}
	ix := &Index{Mirrors: map[string][]string{}, Pkgs: map[string]*Package{}}
	pkgOf := func(cat, pn string) *Package {
		k := cat + "/" + pn
		p := ix.Pkgs[k]
		if p == nil {
			p = &Package{Cat: cat, PN: pn, Dist: map[string]Dist{}}
			ix.Pkgs[k] = p
		}
		return p
	}
	type cacheEntry struct {
		cat, pf string
		vars    map[string]string
	}
	var cache []cacheEntry
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			closer(false)
			return nil, err
		}
		top, rest, _ := strings.Cut(h.Name, "/")
		if ix.Top == "" && top != "" {
			ix.Top = top
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		parts := strings.Split(rest, "/")
		switch {
		case len(parts) == 4 && parts[0] == "metadata" && parts[1] == "md5-cache":
			data, err := io.ReadAll(tr)
			if err != nil {
				closer(false)
				return nil, err
			}
			cache = append(cache, cacheEntry{parts[2], parts[3], parseVars(data)})
		case len(parts) == 3 && parts[2] == "Manifest" && !strings.HasPrefix(parts[0], "metadata"):
			sc := bufio.NewScanner(tr)
			sc.Buffer(make([]byte, 64<<10), 4<<20)
			for sc.Scan() {
				if d, ok := parseDist(sc.Text()); ok {
					pkgOf(parts[0], parts[1]).Dist[d.Name] = d
				}
			}
		case rest == "profiles/thirdpartymirrors":
			sc := bufio.NewScanner(tr)
			for sc.Scan() {
				f := strings.Fields(sc.Text())
				if len(f) >= 2 && !strings.HasPrefix(f[0], "#") {
					ix.Mirrors[f[0]] = f[1:]
				}
			}
		case rest == "metadata/timestamp.chk":
			b, _ := io.ReadAll(tr)
			ix.Timestamp = strings.TrimSpace(string(b))
		}
	}
	if err := closer(true); err != nil {
		return nil, fmt.Errorf("decompressing %s: %w", tarball, err)
	}
	newest := map[*Package]string{}
	for _, c := range cache {
		pn, pv, ok := splitPF(c.pf)
		if !ok {
			continue
		}
		p := pkgOf(c.cat, pn)
		v := c.vars
		p.Ebuilds = append(p.Ebuilds, Ebuild{PV: pv, EAPI: v["EAPI"], Slot: v["SLOT"], Keywords: v["KEYWORDS"],
			IUSE: v["IUSE"], Inherit: v["INHERIT"], SrcURI: v["SRC_URI"], Depend: v["DEPEND"], BDepend: v["BDEPEND"],
			RDepend: v["RDEPEND"], Restrict: v["RESTRICT"]})
		if nv := newest[p]; nv == "" || pvs.Compare(pv, nv) >= 0 {
			newest[p] = pv
			p.Desc, p.Homepage, p.License = v["DESCRIPTION"], v["HOMEPAGE"], v["LICENSE"]
		}
	}
	for k, p := range ix.Pkgs {
		if len(p.Ebuilds) == 0 {
			delete(ix.Pkgs, k)
			continue
		}
		sort.Slice(p.Ebuilds, func(i, j int) bool {
			return pvs.Compare(p.Ebuilds[i].PV, p.Ebuilds[j].PV) < 0
		})
	}
	if len(ix.Pkgs) == 0 {
		return nil, errors.New("the snapshot has no metadata/md5-cache")
	}
	return ix, nil
}

func parseVars(data []byte) map[string]string {
	m := map[string]string{}
	for _, l := range strings.Split(string(data), "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			m[k] = v
		}
	}
	return m
}

// pfRE splits PF (PN-PV[-rN]) the way Gentoo does: PV starts at the last
// "-" followed by a digit and a valid version.
var pfRE = regexp.MustCompile(`^(.+?)-(\d[\w.]*(?:_(?:alpha|beta|pre|rc|p)\d*)*(?:-r\d+)?)$`)

func splitPF(pf string) (pn, pv string, ok bool) {
	m := pfRE.FindStringSubmatch(pf)
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

func parseDist(line string) (Dist, bool) {
	f := strings.Fields(line)
	if len(f) < 3 || f[0] != "DIST" {
		return Dist{}, false
	}
	d := Dist{Name: f[1]}
	fmt.Sscan(f[2], &d.Size)
	for i := 3; i+1 < len(f); i += 2 {
		switch f[i] {
		case "BLAKE2B":
			d.BLAKE2B = f[i+1]
		case "SHA512":
			d.SHA512 = f[i+1]
		}
	}
	return d, d.BLAKE2B != "" || d.SHA512 != ""
}

// Save writes the index (gob, gzip).
func (ix *Index) Save(path string) error {
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	zw := gzip.NewWriter(f)
	if err := gob.NewEncoder(zw).Encode(ix); err != nil {
		f.Close()
		return err
	}
	if err := zw.Close(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Load reads an index written by Save.
func Load(path string) (*Index, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	zr, err := gzip.NewReader(bufio.NewReaderSize(f, 1<<20))
	if err != nil {
		return nil, err
	}
	ix := &Index{}
	return ix, gob.NewDecoder(zr).Decode(ix)
}

// Find returns a package by atom (cat/pn) or by PN when that is unique.
func (ix *Index) Find(name string) (*Package, error) {
	if p := ix.Pkgs[name]; p != nil {
		return p, nil
	}
	if strings.Contains(name, "/") {
		return nil, fmt.Errorf("no package %s in the Gentoo repository", name)
	}
	var found []string
	for k, p := range ix.Pkgs {
		if p.PN == name {
			found = append(found, k)
		}
	}
	sort.Strings(found)
	switch len(found) {
	case 0:
		return nil, fmt.Errorf("no package %s in the Gentoo repository (lpm gentoo search %s)", name, name)
	case 1:
		return ix.Pkgs[found[0]], nil
	}
	return nil, fmt.Errorf("%s is ambiguous: %s", name, strings.Join(found, ", "))
}

// Search finds packages whose atom or description contains every term.
func (ix *Index) Search(terms []string) []*Package {
	var out []*Package
	for _, p := range ix.Pkgs {
		hay := strings.ToLower(p.Atom() + " " + p.Desc)
		all := true
		for _, t := range terms {
			if !strings.Contains(hay, strings.ToLower(t)) {
				all = false
				break
			}
		}
		if all {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Atom() < out[j].Atom() })
	return out
}

// Status of a version for an architecture keyword: "stable", "testing" or "".
func (e *Ebuild) Status(arch string) string {
	for _, k := range strings.Fields(e.Keywords) {
		switch k {
		case arch:
			return "stable"
		case "~" + arch:
			return "testing"
		}
	}
	return ""
}

// Best returns the newest version that is stable for arch (or testing, when
// testing is true); a version asked for by PV is returned whatever its status.
func (p *Package) Best(arch, pv string, testing bool) (*Ebuild, error) {
	for i := len(p.Ebuilds) - 1; i >= 0; i-- {
		e := &p.Ebuilds[i]
		if pv != "" {
			if e.PV == pv {
				return e, nil
			}
			continue
		}
		if s := e.Status(arch); s == "stable" || (testing && s == "testing") {
			return e, nil
		}
	}
	if pv != "" {
		return nil, fmt.Errorf("%s has no version %s (lpm gentoo info %s)", p.Atom(), pv, p.Atom())
	}
	what := "stable"
	if testing {
		what = "stable or testing"
	}
	return nil, fmt.Errorf("%s has no version marked %s for %s (--testing allows ~%s; @VERSION picks one)", p.Atom(), what, arch, arch)
}

// Source is one distfile of an ebuild: where to get it and what it is.
type Source struct {
	Name string   // distfile name
	URLs []string // upstream first, Gentoo's mirror last
	Dist Dist
}

// Enabled are the USE flags SRC_URI conditionals are evaluated with: the
// ebuild's default-on flags (+flag in IUSE) and the architecture.
func (e *Ebuild) Enabled(arch string) map[string]bool {
	on := map[string]bool{arch: true}
	for _, f := range strings.Fields(e.IUSE) {
		if strings.HasPrefix(f, "+") {
			on[f[1:]] = true
		}
	}
	return on
}

// Sources evaluates SRC_URI: USE conditionals with enabled flags,
// "URL -> name" renames, mirror:// URLs.
func (ix *Index) Sources(p *Package, e *Ebuild, enabled map[string]bool) ([]Source, error) {
	toks := strings.Fields(e.SrcURI)
	var out []Source
	var stack []bool // whether each open group is taken
	taken := func() bool {
		for _, t := range stack {
			if !t {
				return false
			}
		}
		return true
	}
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		switch {
		case strings.HasSuffix(t, "?") && i+1 < len(toks) && toks[i+1] == "(":
			flag := strings.TrimSuffix(t, "?")
			on := enabled[strings.TrimPrefix(flag, "!")]
			if strings.HasPrefix(flag, "!") {
				on = !on
			}
			stack = append(stack, on)
			i++
		case t == "(":
			stack = append(stack, true)
		case t == ")":
			if len(stack) == 0 {
				return nil, fmt.Errorf("SRC_URI of %s-%s: unbalanced parentheses", p.Atom(), e.PV)
			}
			stack = stack[:len(stack)-1]
		case t == "||" || t == "^^":
		default:
			name := t[strings.LastIndexByte(t, '/')+1:]
			if i+2 < len(toks) && toks[i+1] == "->" {
				name = toks[i+2]
				i += 2
			}
			if !taken() {
				continue
			}
			d, ok := p.Dist[name]
			if !ok {
				return nil, fmt.Errorf("%s is not in the Manifest of %s", name, p.Atom())
			}
			out = append(out, Source{Name: name, URLs: append(ix.expand(t), MirrorURL(name)), Dist: d})
		}
	}
	return out, nil
}

// expand turns mirror://name/path into the mirror's URLs.
func (ix *Index) expand(u string) []string {
	rest, ok := strings.CutPrefix(u, "mirror://")
	if !ok {
		if strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "ftp://") {
			return []string{u}
		}
		return nil
	}
	name, path, _ := strings.Cut(rest, "/")
	var out []string
	for _, m := range ix.Mirrors[name] {
		out = append(out, strings.TrimRight(m, "/")+"/"+path)
	}
	return out
}

// MirrorURL is a distfile's place on Gentoo's mirror: the layout is
// "filename-hash BLAKE2B 8" (a directory named by the first byte of the
// BLAKE2B hash of the file name).
func MirrorURL(name string) string {
	h := blake2b.Sum512([]byte(name))
	return fmt.Sprintf("%s/%02x/%s", DistfilesMirror, h[0], name)
}

// VerifyDist checks a downloaded distfile's size and checksums.
func VerifyDist(path string, d Dist) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	b2, _ := blake2b.New512(nil)
	s5 := sha512.New()
	n, err := io.Copy(io.MultiWriter(b2, s5), f)
	if err != nil {
		return err
	}
	if n != d.Size {
		return fmt.Errorf("%s: size %d, the Manifest says %d", d.Name, n, d.Size)
	}
	if d.BLAKE2B != "" && hex.EncodeToString(b2.Sum(nil)) != d.BLAKE2B {
		return fmt.Errorf("%s: BLAKE2B checksum mismatch", d.Name)
	}
	if d.SHA512 != "" && hex.EncodeToString(s5.Sum(nil)) != d.SHA512 {
		return fmt.Errorf("%s: SHA512 checksum mismatch", d.Name)
	}
	return nil
}

// ExtractPackage copies CAT/PN (ebuilds, files/) out of the snapshot into dest.
func ExtractPackage(tarball, top, atom, dest string) error {
	tr, closer, err := openTar(tarball)
	if err != nil {
		return err
	}
	prefix := top + "/" + atom + "/"
	found := false
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			closer(false)
			return err
		}
		rel, ok := strings.CutPrefix(h.Name, prefix)
		if !ok {
			if found {
				break // a package's files are contiguous in the tarball
			}
			continue
		}
		if rel == "" || strings.Contains(rel, "..") {
			continue
		}
		found = true
		p := filepath.Join(dest, rel)
		switch h.Typeflag {
		case tar.TypeDir:
			os.MkdirAll(p, 0o755)
		case tar.TypeReg:
			os.MkdirAll(filepath.Dir(p), 0o755)
			out, err := os.Create(p)
			if err != nil {
				closer(false)
				return err
			}
			_, err = io.Copy(out, tr)
			out.Close()
			if err != nil {
				closer(false)
				return err
			}
		}
	}
	closer(false)
	if !found {
		return fmt.Errorf("%s is not in the snapshot", atom)
	}
	return nil
}

var (
	patchesRE = regexp.MustCompile(`(?s)PATCHES=\(\s*(.*?)\)`)
	eapplyRE  = regexp.MustCompile(`(?m)^\s*eapply\s+([^\n;&|]+)`)
	// patches applied only under a condition: lpm cannot tell, so it reports them
	condRE = regexp.MustCompile(`(?s)(?:&&\s*eapply\s+([^\n;&|]+))|(?:PATCHES\+=\(\s*(.*?)\))`)
	varRE  = regexp.MustCompile(`\$\{?(FILESDIR|PN|PV|P|PF|PR|PVR)\}?`)
)

// Patches lists the patches from files/ an ebuild applies (PATCHES arrays and
// eapply lines), relative to files/. Entries lpm cannot resolve (other
// variables, globs, patches applied only under a USE flag it cannot tell) are
// returned in skipped.
func Patches(ebuild, pn, pv string) (patches, skipped []string) {
	pvNoRev, rev, _ := strings.Cut(pv, "-r")
	vars := map[string]string{"FILESDIR": "@FILES@", "PN": pn, "PV": pvNoRev, "P": pn + "-" + pvNoRev,
		"PF": pn + "-" + pv, "PR": "r0", "PVR": pv}
	if rev != "" {
		vars["PR"] = "r" + rev
	}
	var items []string
	for _, m := range patchesRE.FindAllStringSubmatch(ebuild, -1) {
		for _, l := range strings.Split(m[1], "\n") {
			if i := strings.IndexByte(l, '#'); i >= 0 {
				l = l[:i]
			}
			items = append(items, strings.Fields(l)...)
		}
	}
	for _, m := range eapplyRE.FindAllStringSubmatch(ebuild, -1) {
		items = append(items, strings.Fields(m[1])...)
	}
	for _, m := range condRE.FindAllStringSubmatch(ebuild, -1) {
		for _, f := range strings.Fields(m[1] + " " + m[2]) {
			if f = strings.Trim(f, `"'`); f != "" && !strings.HasPrefix(f, "#") && !strings.HasPrefix(f, "-") {
				skipped = append(skipped, f)
			}
		}
	}
	seen := map[string]bool{}
	for _, it := range items {
		it = strings.ReplaceAll(it, `"`, "")
		it = strings.ReplaceAll(it, `'`, "")
		if strings.HasPrefix(it, "-") || it == "" {
			continue // eapply options
		}
		exp := varRE.ReplaceAllStringFunc(it, func(s string) string {
			return vars[strings.Trim(s, "${}")]
		})
		rel, ok := strings.CutPrefix(exp, "@FILES@/")
		if !ok || strings.ContainsAny(rel, "$*?[") || strings.Contains(rel, "..") {
			if strings.Contains(it, "FILESDIR") || strings.HasSuffix(it, ".patch") || strings.HasSuffix(it, ".diff") {
				skipped = append(skipped, it)
			}
			continue
		}
		if !seen[rel] {
			seen[rel] = true
			patches = append(patches, rel)
		}
	}
	return patches, skipped
}

// System names the build system an ebuild's eclasses use.
func (e *Ebuild) System() string {
	for _, c := range strings.Fields(e.Inherit) {
		switch c {
		case "meson":
			return "meson"
		case "cmake", "cmake-multilib":
			return "cmake"
		case "cargo":
			return "cargo"
		case "go-module":
			return "go"
		case "distutils-r1":
			return "python"
		case "autotools":
			return "autotools"
		}
	}
	return ""
}

// Deps lists the package atoms of an ebuild's DEPEND, BDEPEND and RDEPEND
// (without versions, USE conditionals or blockers), sorted and unique.
func (e *Ebuild) Deps() []string {
	seen := map[string]bool{}
	for _, t := range strings.Fields(e.Depend + " " + e.BDepend + " " + e.RDepend) {
		if strings.HasPrefix(t, "!") || !strings.Contains(t, "/") {
			continue
		}
		versioned := strings.ContainsAny(t[:1], "<>=~")
		t = strings.TrimLeft(t, "<>=~")
		if i := strings.IndexAny(t, ":["); i >= 0 {
			t = t[:i]
		}
		cat, rest, _ := strings.Cut(t, "/")
		if pn, _, ok := splitPF(strings.TrimSuffix(rest, "*")); ok && versioned {
			rest = pn
		}
		seen[cat+"/"+rest] = true
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
