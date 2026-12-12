package hostcmd

import (
	"bufio"
	"cmp"
	"crypto/md5"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/kernel"
	"github.com/IgorCielniak/lpm/internal/recipe"
	"github.com/ProtonMail/go-crypto/openpgp"
)

// Distributions that publish the checksums of the upstream files they
// package, for checksums = "gentoo:CAT/PN" | "fedora:PKG" | "blfs:ID": a new
// release is verified when the distribution lists a file with its hash.
//
//   gentoo  the package's Manifest (SHA512 and size)
//   fedora  the package's sources file in Fedora's dist-git, rawhide branch
//           (SHA512; https://src.fedoraproject.org/rpms/PKG/raw/rawhide/f/sources)
//   blfs    the BLFS book's MD5 for the package (lpm blfs update fetches the book)

// distFile is one file a distribution lists.
type distFile struct {
	Name string
	Size int64 // 0: not given
	Algo string
	Hex  string
}

// fedoraSources is the dist-git address; LPM_FEDORA_SRC replaces it (tests).
func fedoraSources(pkg string) string { return fedoraSourcesAt(pkg, "rawhide") }

func fedoraBase() string {
	return strings.TrimSuffix(cmp.Or(os.Getenv("LPM_FEDORA_SRC"), "https://src.fedoraproject.org/rpms"), "/")
}

// fedoraSourcesAt is a branch's sources file (rawhide, f43…).
func fedoraSourcesAt(pkg, branch string) string {
	return fedoraBase() + "/" + pkg + "/raw/" + branch + "/f/sources"
}

// fedoraBranchesURL is dist-git's list of a package's branches.
func fedoraBranchesURL(pkg string) string {
	base := fedoraBase()
	if b, ok := strings.CutSuffix(base, "/rpms"); ok {
		return b + "/api/0/rpms/" + pkg + "/git/branches"
	}
	return base + "/api/0/rpms/" + pkg + "/git/branches"
}

// fedoraReleaseBranches is how many of the newest release branches are
// looked in when rawhide does not list a file.
const fedoraReleaseBranches = 5

// fedoraBranchMatch looks for file in the sources of Fedora's newest
// release branches (an older release, gone from rawhide, is still in the
// branch of the Fedora that ships it): the branch and the entry, or "".
func (a app) fedoraBranchMatch(pkg, file string) (string, *distFile) {
	b, err := a.Env.Fetch.Get(a.Ctx, fedoraBranchesURL(pkg), nil)
	if err != nil {
		a.Env.Logf("Fedora's branches of %s: %v", pkg, err)
		return "", nil
	}
	var list struct {
		Branches []string `json:"branches"`
	}
	if json.Unmarshal(b, &list) != nil {
		return "", nil
	}
	var rel []int
	for _, br := range list.Branches {
		if n, err := strconv.Atoi(strings.TrimPrefix(br, "f")); err == nil && strings.HasPrefix(br, "f") {
			rel = append(rel, n)
		}
	}
	sort.Sort(sort.Reverse(sort.IntSlice(rel)))
	if len(rel) > fedoraReleaseBranches {
		rel = rel[:fedoraReleaseBranches]
	}
	for _, n := range rel {
		br := "f" + strconv.Itoa(n)
		s, err := a.Env.Fetch.Get(a.Ctx, fedoraSourcesAt(pkg, br), nil)
		if err != nil {
			continue
		}
		if d, err := matchDistFile(parseFedoraSources(string(s)), file); err == nil {
			return br, d
		}
	}
	return "", nil
}

// distroFiles returns what the recipe's checksum distribution lists for it;
// ok is false when the recipe does not use one.
func (a app) distroFiles(rec *recipe.Recipe, version string) (where string, files []distFile, ok bool, err error) {
	kind, id := rec.DistroChecksums()
	switch kind {
	case "kernel.org":
		where = "kernel.org's signed sha256sums.asc"
		major, _, _ := strings.Cut(version, ".")
		if major == "" {
			return where, nil, true, errors.New("no version to look up")
		}
		u := strings.TrimSuffix(cmp.Or(os.Getenv("LPM_KERNEL_CDN"), kernel.CDN), "/") + "/v" + major + ".x/sha256sums.asc"
		asc, err := a.Env.Fetch.Get(a.Ctx, u, nil)
		if err != nil {
			return where, nil, true, err
		}
		ring, err := a.kernelOrgKey()
		if err != nil {
			return where, nil, true, err
		}
		sums, err := kernel.VerifiedSums(ring, asc)
		if err != nil {
			return where, nil, true, err
		}
		for name, h := range sums {
			files = append(files, distFile{Name: name, Algo: "SHA256", Hex: strings.ToLower(h)})
		}
		sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
		return where, files, true, nil
	case "arch":
		where = "Arch's PKGBUILD of " + id
		if version == "" {
			return where, nil, true, errors.New("no version to look up")
		}
		// the packaging repository tags each release VERSION-PKGREL
		var lastErr error
		for rel := 1; rel <= 3; rel++ {
			tag := version + "-" + strconv.Itoa(rel)
			b, err := a.Env.Fetch.Get(a.Ctx, archPKGBUILD(id, tag), nil)
			if err != nil {
				lastErr = err
				continue
			}
			files = parseArchSums(string(b), id+"-"+version)
			where += " (" + tag + ")"
			if len(files) == 0 {
				return where, nil, true, errors.New("its PKGBUILD has no sha256sums or sha512sums")
			}
			return where, files, true, nil
		}
		if errors.Is(lastErr, fetch.ErrNotFound) {
			return where, nil, true, nil // no such release in Arch: lists nothing
		}
		return where, nil, true, lastErr
	case "gentoo":
		where = "Gentoo's Manifest for " + id
		dists, err := a.gentooManifest(id)
		if err != nil {
			return where, nil, true, err
		}
		for _, d := range dists {
			files = append(files, distFile{Name: d.Name, Size: d.Size, Algo: "SHA512", Hex: d.SHA512})
		}
		return where, files, true, nil
	case "fedora":
		where = "Fedora's sources for " + id
		b, err := a.Env.Fetch.Get(a.Ctx, fedoraSources(id), nil)
		if err != nil {
			return where, nil, true, err
		}
		files = parseFedoraSources(string(b))
		if len(files) == 0 {
			return where, nil, true, fmt.Errorf("%s lists no files", fedoraSources(id))
		}
		return where, files, true, nil
	case "blfs", "lfs":
		load, title := a.blfsIndex, "BLFS"
		if kind == "lfs" {
			load, title = a.lfsIndex, "LFS"
		}
		book, err := load()
		if err != nil {
			return "the " + title + " book", nil, true, fmt.Errorf("no %s book (sudo lpm %s sync): %w", title, kind, err)
		}
		where = "the " + title + " " + book.Release + " book (" + id + ")"
		p := book.Pkgs[id]
		if p == nil {
			return where, nil, true, fmt.Errorf("the %s %s book has no package %s", title, book.Release, id)
		}
		if p.MD5 != "" && p.URL != "" {
			files = append(files, distFile{Name: filepath.Base(p.URL), Algo: "MD5", Hex: p.MD5})
		}
		return where, files, true, nil
	}
	return "", nil, false, nil
}

// archPKGBUILD is a PKGBUILD at a tag of Arch's packaging repository;
// LPM_ARCH_PKG replaces the base (tests).
func archPKGBUILD(pkg, tag string) string {
	base := strings.TrimSuffix(cmp.Or(os.Getenv("LPM_ARCH_PKG"), "https://gitlab.archlinux.org/archlinux/packaging/packages"), "/")
	return base + "/" + pkg + "/-/raw/" + tag + "/PKGBUILD"
}

var archSumsRE = regexp.MustCompile(`(?s)\b(sha256|sha512)sums(?:_[A-Za-z0-9_]+)?=\(([^)]*)\)`)
var archHexRE = regexp.MustCompile(`['"]?([0-9a-fA-F]{128}|[0-9a-fA-F]{64})['"]?`)

// parseArchSums reads the sha256sums/sha512sums arrays of a PKGBUILD (the
// files are matched by hash; name labels them).
func parseArchSums(s, name string) []distFile {
	var out []distFile
	for _, m := range archSumsRE.FindAllStringSubmatch(s, -1) {
		algo := strings.ToUpper(m[1])
		for _, h := range archHexRE.FindAllStringSubmatch(m[2], -1) {
			if (algo == "SHA256") != (len(h[1]) == 64) {
				continue
			}
			out = append(out, distFile{Name: name, Algo: algo, Hex: strings.ToLower(h[1])})
		}
	}
	return out
}

var (
	fedoraNewRE = regexp.MustCompile(`^(SHA512|SHA256|MD5) \(([^)]+)\) = ([0-9a-fA-F]+)$`)
	fedoraOldRE = regexp.MustCompile(`^([0-9a-fA-F]{32})\s+(\S+)$`)
)

// parseFedoraSources reads a dist-git sources file: "SHA512 (NAME) = HEX"
// lines, or the old "MD5HEX  NAME".
func parseFedoraSources(s string) []distFile {
	var out []distFile
	sc := bufio.NewScanner(strings.NewReader(s))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if m := fedoraNewRE.FindStringSubmatch(line); m != nil {
			out = append(out, distFile{Name: m[2], Algo: m[1], Hex: strings.ToLower(m[3])})
		} else if m := fedoraOldRE.FindStringSubmatch(line); m != nil {
			out = append(out, distFile{Name: m[2], Algo: "MD5", Hex: strings.ToLower(m[1])})
		}
	}
	return out
}

// matchDistFile finds the listed file with file's hash (and size, when listed).
func matchDistFile(files []distFile, file string) (*distFile, error) {
	fi, err := os.Stat(file)
	if err != nil {
		return nil, err
	}
	sums := map[string]string{}
	for i := range files {
		d := &files[i]
		if d.Size != 0 && d.Size != fi.Size() {
			continue
		}
		if _, done := sums[d.Algo]; !done {
			var h hash.Hash
			switch d.Algo {
			case "SHA512":
				h = sha512.New()
			case "SHA256":
				h = sha256.New()
			case "MD5":
				h = md5.New()
			default:
				continue
			}
			if sums[d.Algo], err = fileHash(file, h); err != nil {
				return nil, err
			}
		}
		if sums[d.Algo] == d.Hex {
			return d, nil
		}
	}
	return nil, errors.New("no file with this hash")
}

// distLists reports whether a distribution lists a file of version v.
func distLists(files []distFile, v string) bool {
	for _, d := range files {
		if strings.Contains(d.Name, v) {
			return true
		}
	}
	return false
}

func distFileNames(files []distFile) string {
	var n []string
	for _, d := range files {
		n = append(n, d.Name)
	}
	return strings.Join(n, ", ")
}

// kernelOrgKey is kernel.org's checksum autosigner key (pinned to its
// fingerprint): lpm kernel's copy, else from its Web Key Directory.
func (a app) kernelOrgKey() (openpgp.EntityList, error) {
	s := kernel.Autosigner
	if b, err := os.ReadFile(filepath.Join(config.SystemPaths().Data, "kernel", "keys", s.Local()+".pgp")); err == nil {
		if ring, err := kernel.PinnedKey(b, s.Fingerprint); err == nil {
			return ring, nil
		}
	}
	b, err := a.Env.Fetch.GetBytes(a.Ctx, kernel.WKDURLs(s.Email))
	if err != nil {
		return nil, fmt.Errorf("key of %s: %w", s.Email, err)
	}
	return kernel.PinnedKey(b, s.Fingerprint)
}
