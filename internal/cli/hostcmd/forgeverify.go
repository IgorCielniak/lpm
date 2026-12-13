package hostcmd

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/IgorCielniak/lpm/internal/forge"
	"github.com/IgorCielniak/lpm/internal/recipe"
	"github.com/IgorCielniak/lpm/internal/ui"
)

// tagVersionRE takes the version out of a release tag (v1.4.8, release-2.0).
var tagVersionRE = regexp.MustCompile(`^(?:[A-Za-z]+[-_]?)?v?([0-9][0-9A-Za-z.+_~-]*)$`)

// verifyForgeArchive checks a forge's release archive (lpm build --native
// github:owner/repo) against the distributions that package the project:
// Arch's PKGBUILD of that version, then Gentoo, Fedora and the BLFS book,
// by the archive's hash under the repository's name. It says how it was
// verified; when no distribution lists it the build stops, unless
// --unverified (a dry run only warns).
func (a app) verifyForgeArchive(r *forge.Ref, ref, file string) (string, error) {
	base := "the archive of " + ref + " from " + r.Host + " over HTTPS"
	name := strings.ToLower(r.Repo)
	version := ref
	if m := tagVersionRE.FindStringSubmatch(ref); m != nil {
		version = m[1]
	}
	ui.Info("checking the archive of %s %s against the distributions that package %s", r.Key(), ref, name)
	if recipe.ValidArchName(name) {
		where, files, _, err := a.distroFiles(&recipe.Recipe{Checksums: "arch:" + name}, version)
		if err != nil {
			a.Env.Logf("%s: %v", where, err)
		} else if d, err := matchDistFile(files, file); err == nil {
			ui.Info("verified: %s in %s", d.Algo, where)
			return base + "; " + d.Algo + " in " + where, nil
		}
	}
	fileName := name + "-" + version + ".tar.gz"
	matches, _ := a.findDistroMatches(lookupNames(name, fileName), file, fileName)
	for _, strong := range []bool{true, false} { // MD5 (the BLFS book) last
		for _, m := range matches {
			if strings.Contains(m.How, "MD5") != strong {
				ui.Info("verified: %s", m.How)
				return base + "; " + m.How, nil
			}
		}
	}
	sum, _ := fileHashSHA256(file)
	switch {
	case a.Opts.Bool("unverified"):
		ui.Warn("no distribution lists the archive of %s %s (sha256 %s); building it anyway (--unverified)", r.Key(), ref, sum)
		return base + "; no distribution lists it (sha256 " + sum + "), --unverified", nil
	case a.Dry():
		ui.Warn("no distribution lists the archive of %s %s (sha256 %s): the build would stop (--unverified builds it)", r.Key(), ref, sum)
		return base + "; not verified", nil
	}
	return "", fmt.Errorf("no distribution (Arch, Gentoo, Fedora, the BLFS book) lists the archive of %s %s with this hash (sha256 %s): "+
		"not built. Check it yourself and run again with --unverified, or write a recipe with a signature (lpm help recipes)", r.Key(), ref, sum)
}

func fileHashSHA256(file string) (string, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:]), nil
}

// treeDiffers reports the first file of the checked tree that the other
// lacks or has otherwise ("" when it has them all as they are; files the
// other has besides, such as submodules and .git, do not count).
func treeDiffers(checked, other string) string {
	diff := ""
	filepath.WalkDir(checked, func(p string, d fs.DirEntry, err error) error {
		if err != nil || diff != "" {
			return fs.SkipAll
		}
		rel, _ := filepath.Rel(checked, p)
		if rel == "." || d.IsDir() {
			return nil
		}
		o := filepath.Join(other, rel)
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			t1, _ := os.Readlink(p)
			if t2, err := os.Readlink(o); err != nil || t1 != t2 {
				diff = rel
			}
		case d.Type().IsRegular():
			b1, err1 := os.ReadFile(p)
			b2, err2 := os.ReadFile(o)
			if err1 != nil || err2 != nil || !bytes.Equal(b1, b2) {
				diff = rel
			}
		}
		return nil
	})
	return diff
}
