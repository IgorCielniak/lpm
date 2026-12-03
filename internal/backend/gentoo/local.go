package gentoo

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/IgorCielniak/getod/internal/archive"
	"github.com/IgorCielniak/getod/internal/pkg"
	"github.com/IgorCielniak/getod/internal/version"
)

var errStop = errors.New("stop")

// ReadPackage reads the metadata member of a GPKG (.gpkg.tar).
func (Backend) ReadPackage(file string) (*pkg.Package, error) {
	var md map[string][]byte
	err := walk(file, func(name string, r io.Reader) error {
		if !strings.HasPrefix(name, "metadata.tar") || strings.HasSuffix(name, ".sig") {
			return nil
		}
		var err error
		md, err = archive.ReadTarFiles(r, func(n string) bool { return strings.HasPrefix(n, "metadata/") })
		if err != nil {
			return err
		}
		return errStop
	})
	if err != nil && !errors.Is(err, errStop) {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	get := func(k string) string { return strings.TrimSpace(string(md["metadata/"+k])) }
	cat, pf := get("CATEGORY"), get("PF")
	if cat == "" || pf == "" {
		return nil, fmt.Errorf("%s: no CATEGORY/PF metadata (not a GPKG?)", file)
	}
	name, ver := SplitCPV(cat + "/" + pf)
	if ver == "" {
		return nil, fmt.Errorf("%s: cannot parse %s/%s", file, cat, pf)
	}
	p := &pkg.Package{Name: name, Version: ver, Arch: get("ARCH"), Filename: filepath.Base(file),
		License: get("LICENSE"), URL: get("HOMEPAGE"), Section: cat, Origin: name}
	p.InstalledSize, _ = strconv.ParseInt(get("SIZE"), 10, 64)
	_, short, _ := strings.Cut(name, "/")
	p.Provides = append(p.Provides, version.Constraint{Name: short, Op: version.EQ, Version: ver})
	if d := get("DESCRIPTION"); d != "" {
		p.Description = d
	} else {
		p.Description = short + " (" + cat + ")"
	}
	p.Depends, p.Conflicts = ParseDeps(get("RDEPEND"))
	for _, so := range sonames(get("PROVIDES")) {
		p.Provides = append(p.Provides, version.Constraint{Name: "so:" + so})
	}
	if fi, err := os.Stat(file); err == nil {
		p.Size = fi.Size()
	}
	return p, nil
}
