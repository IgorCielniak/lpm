package pacman

import (
	"archive/tar"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/IgorCielniak/getod/internal/archive"
	"github.com/IgorCielniak/getod/internal/pkg"
)

// ReadPackage reads .PKGINFO (the first member) of a .pkg.tar.*.
func (Backend) ReadPackage(file string) (*pkg.Package, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	dr, err := archive.Decompress(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	defer dr.Close()
	tr := tar.NewReader(dr)
	for i := 0; i < 8; i++ { // metadata members come first
		h, err := tr.Next()
		if err != nil {
			break
		}
		if strings.TrimPrefix(h.Name, "./") != ".PKGINFO" {
			continue
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		p := parsePkgInfo(string(b))
		if p.Name == "" || p.Version == "" {
			return nil, fmt.Errorf("%s: incomplete .PKGINFO", file)
		}
		p.Filename = filepath.Base(file)
		if fi, err := os.Stat(file); err == nil {
			p.Size = fi.Size()
		}
		return p, nil
	}
	return nil, fmt.Errorf("%s: no .PKGINFO (not a pacman package?)", file)
}

// parsePkgInfo maps .PKGINFO ("key = value" lines) onto the fields the sync
// database's desc files carry, then reuses applyDesc.
func parsePkgInfo(s string) *pkg.Package {
	keys := map[string]string{
		"pkgname": "NAME", "pkgver": "VERSION", "pkgdesc": "DESC", "url": "URL", "arch": "ARCH",
		"license": "LICENSE", "pkgbase": "BASE", "packager": "PACKAGER", "size": "ISIZE",
		"group": "GROUPS", "depend": "DEPENDS", "provides": "PROVIDES", "conflict": "CONFLICTS",
		"replaces": "REPLACES",
	}
	m := map[string][]string{}
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, " = ")
		if !ok {
			continue
		}
		if dk := keys[strings.TrimSpace(k)]; dk != "" {
			m[dk] = append(m[dk], strings.TrimSpace(v))
		}
	}
	p := &pkg.Package{}
	applyDesc(p, m)
	return p
}
