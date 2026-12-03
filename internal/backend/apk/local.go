package apk

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/IgorCielniak/getod/internal/pkg"
)

// ReadPackage reads .PKGINFO from an .apk's control member.
func (Backend) ReadPackage(file string) (*pkg.Package, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	af, err := openAPK(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	raw, ok := af.ctrlFiles[".PKGINFO"]
	if !ok {
		return nil, fmt.Errorf("%s: no .PKGINFO", file)
	}
	p := pkgFromInfo(parsePkgInfo(raw))
	if p.Name == "" || p.Version == "" {
		return nil, fmt.Errorf("%s: incomplete .PKGINFO", file)
	}
	// the index identifies a package by the SHA-1 of its control member;
	// Extract checks it, so the file cannot change between planning and install
	sum := sha1.Sum(af.control)
	p.Checksum = "apkq1:" + hex.EncodeToString(sum[:])
	p.Filename = p.Name + "-" + p.Version + ".apk"
	if fi, err := os.Stat(file); err == nil {
		p.Size = fi.Size()
	}
	return p, nil
}

// pkgFromInfo maps .PKGINFO fields onto the index model (APKINDEX letters in
// comments).
func pkgFromInfo(m map[string][]string) *pkg.Package {
	one := func(k string) string {
		if v := m[k]; len(v) > 0 {
			return strings.TrimSpace(v[0])
		}
		return ""
	}
	p := &pkg.Package{
		Name: one("pkgname"), Version: one("pkgver"), Arch: one("arch"), // P V A
		Description: one("pkgdesc"), URL: one("url"), License: one("license"), // T U L
		Origin: one("origin"), Maintainer: one("maintainer"), // o m
	}
	p.InstalledSize, _ = strconv.ParseInt(one("size"), 10, 64) // I
	for _, v := range m["depend"] {                            // D
		for _, a := range strings.Fields(v) {
			if strings.HasPrefix(a, "!") {
				p.Conflicts = append(p.Conflicts, parseAtom(a[1:]))
			} else {
				p.Depends = append(p.Depends, pkg.Dep{parseAtom(a)})
			}
		}
	}
	for _, v := range m["provides"] { // p
		for _, a := range strings.Fields(v) {
			p.Provides = append(p.Provides, parseAtom(a))
		}
	}
	for _, v := range m["replaces"] {
		for _, a := range strings.Fields(v) {
			p.Replaces = append(p.Replaces, parseAtom(a))
		}
	}
	return p
}
