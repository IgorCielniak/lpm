// Package hostindex reads the host package manager's own repository metadata
// (apt lists, pacman sync dbs, apk/dnf/zypper/xbps caches) with lpm's
// parsers, so native packages can be searched like any lpm source.
package hostindex

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/IgorCielniak/lpm/internal/archive"
	"github.com/IgorCielniak/lpm/internal/backend/apk"
	"github.com/IgorCielniak/lpm/internal/backend/deb"
	"github.com/IgorCielniak/lpm/internal/backend/pacman"
	"github.com/IgorCielniak/lpm/internal/backend/rpm"
	"github.com/IgorCielniak/lpm/internal/backend/xbps"
	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/native"
	"github.com/IgorCielniak/lpm/internal/pkg"
)

// ErrUnsupported means the manager keeps no metadata lpm can read.
var ErrUnsupported = errors.New("native metadata not readable")

// Files returns the metadata files of manager m (root "" or the Termux prefix).
func Files(m *native.Manager, root string) []string {
	home, _ := os.UserHomeDir()
	var globs []string
	switch m.Name {
	case "apt", "pkg":
		globs = []string{root + "/var/lib/apt/lists/*_Packages", root + "/var/lib/apt/lists/*_Packages.gz",
			root + "/var/lib/apt/lists/*_Packages.xz", root + "/var/lib/apt/lists/*_Packages.zst"}
	case "pacman":
		globs = []string{root + "/var/lib/pacman/sync/*.db"}
	case "apk":
		globs = []string{root + "/var/cache/apk/APKINDEX.*.tar.gz", root + "/etc/apk/cache/APKINDEX.*.tar.gz"}
	case "dnf", "yum", "rpm-ostree":
		globs = []string{root + "/var/cache/libdnf5/*/repodata/*primary.xml*", root + "/var/cache/dnf/*/repodata/*primary.xml*",
			root + "/var/cache/yum/*/*/repodata/*primary.xml*", home + "/.cache/libdnf5/*/repodata/*primary.xml*"}
	case "zypper":
		globs = []string{root + "/var/cache/zypp/raw/*/repodata/*primary.xml*"}
	case "xbps":
		globs = []string{root + "/var/db/xbps/*/*-repodata"}
	}
	var out []string
	for _, g := range globs {
		m, _ := filepath.Glob(g)
		out = append(out, m...)
	}
	sort.Strings(out)
	return out
}

func fingerprint(files []string) string {
	h := sha256.New()
	for _, f := range files {
		if fi, err := os.Stat(f); err == nil {
			fmt.Fprintf(h, "%s:%d:%d\n", f, fi.Size(), fi.ModTime().UnixNano())
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Summary returns a summary of the native repositories, cached in the lpm
// index directory and rebuilt when the host metadata changes.
func Summary(m *native.Manager, p config.Paths) (*pkg.Summary, error) {
	root := ""
	if m.Name == "pkg" {
		root = p.TermuxPrefix
	}
	files := Files(m, root)
	if len(files) == 0 {
		return nil, ErrUnsupported
	}
	fp := fingerprint(files)
	sumPath := filepath.Join(p.IndexDir(), "native-"+m.Name+".sum")
	fpPath := sumPath + ".fp"
	if old, err := os.ReadFile(fpPath); err == nil && string(old) == fp {
		if sm, err := pkg.LoadSummary(sumPath); err == nil {
			return sm, nil
		}
	}
	ix := &pkg.Index{Source: "native", Backend: m.Family}
	if ix.Backend == "other" {
		ix.Backend = "deb"
	}
	for _, f := range files {
		ps, err := parse(m, f)
		if err != nil {
			continue // one unreadable list should not hide the rest
		}
		ix.Packages = append(ix.Packages, ps...)
	}
	if len(ix.Packages) == 0 {
		return nil, ErrUnsupported
	}
	ix.Build()
	sm := ix.Summarize()
	if err := pkg.SaveGob(sumPath, sm); err == nil {
		os.WriteFile(fpPath, []byte(fp), 0o644)
	}
	return sm, nil
}

func parse(m *native.Manager, path string) ([]*pkg.Package, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	switch m.Name {
	case "apt", "pkg":
		r, err := archive.Decompress(f)
		if err != nil {
			return nil, err
		}
		defer r.Close()
		return deb.ParsePackages(r)
	case "pacman":
		return pacman.ParseDB(f)
	case "apk":
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		return apk.ParseIndex(data, false)
	case "dnf", "yum", "rpm-ostree", "zypper":
		r, err := archive.Decompress(f)
		if err != nil {
			return nil, err
		}
		defer r.Close()
		return rpm.ParsePrimary(r, nil)
	case "xbps":
		files, err := archive.ReadTarFiles(f, func(n string) bool { return n == "index.plist" })
		if err != nil || files["index.plist"] == nil {
			return nil, fmt.Errorf("bad repodata %s", path)
		}
		return xbps.ParseIndex(files["index.plist"])
	}
	return nil, ErrUnsupported
}

// Installed returns the set of natively installed package names.
func Installed(m *native.Manager) map[string]bool {
	names, err := m.ListInstalled()
	if err != nil {
		return nil
	}
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[strings.TrimSpace(n)] = true
	}
	return set
}
