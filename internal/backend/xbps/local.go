package xbps

import (
	"archive/tar"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/IgorCielniak/getod/internal/archive"
	"github.com/IgorCielniak/getod/internal/pkg"
	"github.com/IgorCielniak/getod/internal/version"
)

// pkgFromProps builds a package from a package dictionary: an index.plist
// entry or a package file's props.plist (which has the same keys).
func pkgFromProps(name string, m map[string]any) *pkg.Package {
	pv := str(m, "pkgver")
	n, ver := SplitPkgver(pv)
	if name == "" {
		name = str(m, "pkgname")
		if name == "" {
			name = n
		}
	}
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
		p.Provides = append(p.Provides, pattern(d))
	}
	for _, d := range strs(m, "conflicts") {
		p.Conflicts = append(p.Conflicts, pattern(d))
	}
	for _, d := range strs(m, "replaces") {
		p.Replaces = append(p.Replaces, pattern(d))
	}
	return p
}

// ReadPackage reads props.plist from an .xbps.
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
		if strings.TrimPrefix(h.Name, "./") != "props.plist" {
			continue
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		v, err := DecodePlist(b)
		if err != nil {
			return nil, fmt.Errorf("%s: props.plist: %w", file, err)
		}
		m, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s: props.plist is not a dictionary", file)
		}
		p := pkgFromProps("", m)
		if p.Name == "" || p.Version == "" {
			return nil, fmt.Errorf("%s: incomplete props.plist", file)
		}
		p.Filename = filepath.Base(file)
		if fi, err := os.Stat(file); err == nil {
			p.Size = fi.Size()
		}
		return p, nil
	}
	return nil, fmt.Errorf("%s: no props.plist (not an xbps package?)", file)
}
