package hostcmd

import (
	"bufio"
	"cmp"
	"crypto/md5"
	"crypto/sha256"
	"crypto/sha512"
	"errors"
	"fmt"
	"hash"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/IgorCielniak/lpm/internal/recipe"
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
func fedoraSources(pkg string) string {
	base := strings.TrimSuffix(cmp.Or(os.Getenv("LPM_FEDORA_SRC"), "https://src.fedoraproject.org/rpms"), "/")
	return base + "/" + pkg + "/raw/rawhide/f/sources"
}

// distroFiles returns what the recipe's checksum distribution lists for it;
// ok is false when the recipe does not use one.
func (a app) distroFiles(rec *recipe.Recipe) (where string, files []distFile, ok bool, err error) {
	kind, id := rec.DistroChecksums()
	switch kind {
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
