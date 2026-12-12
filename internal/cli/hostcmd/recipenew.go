package hostcmd

import (
	"cmp"
	"crypto/md5"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/IgorCielniak/lpm/internal/cli"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/recipe"
	"github.com/IgorCielniak/lpm/internal/ui"
)

// The recipe assistant: lpm recipes new NAME URL writes an archive recipe
// for a download, and lpm recipes audit finds what existing recipes lack for
// verified automatic upgrades. Both look the file up by its hash in the
// distributions that publish checksums (Gentoo's Manifests, Fedora's
// sources, the BLFS book): a match verifies the download and gives the
// recipe its checksums (and a release source when the URL has none).

func init() {
	cli.RegisterValueFlags("version", "key", "file") // lpm recipes new --version V --file F (and self-update --version TAG)
}

// distroMatch is a distribution that lists a file.
type distroMatch struct {
	Checksums string // gentoo:CAT/PN, fedora:PKG, blfs:ID
	Upstream  string // a release source from the same place ("" for Fedora: no versions)
	How       string // what matched
}

// gentooSearch is packages.gentoo.org's search; LPM_GENTOO_SEARCH replaces it (tests).
func gentooSearch(name string) string {
	base := cmp.Or(os.Getenv("LPM_GENTOO_SEARCH"), "https://packages.gentoo.org/packages/search")
	return base + "?q=" + url.QueryEscape(name)
}

var gentooHitRE = regexp.MustCompile(`href="/packages/([a-z0-9][a-z0-9+_.-]*/[A-Za-z0-9][A-Za-z0-9+_.-]*)"`)

// findDistroMatches looks file up in Gentoo (packages called one of names),
// Fedora (package names) and the BLFS book (any package, by MD5). Lookup
// failures are logged: a distribution that cannot be reached matches nothing.
// candidates are packages that list other releases of the file (same name
// before the version) but not this one: unconfirmed, a new release would be
// checked against them.
func (a app) findDistroMatches(names []string, file, fileName string) (out, candidates []distroMatch) {
	stem := ""
	if m := archiveVersionRE.FindStringSubmatch(fileName); m != nil {
		stem = strings.ToLower(m[1])
	}
	tried := map[string]bool{}
	try := func(rec *recipe.Recipe, upstream string) {
		if tried[rec.Checksums] {
			return
		}
		tried[rec.Checksums] = true
		where, files, _, err := a.distroFiles(rec, versionFromFile(fileName))
		if err != nil {
			a.Env.Logf("%s: %v", where, err)
			return
		}
		if d, err := matchDistFile(files, file); err == nil {
			how := d.Algo + " in " + where + " (as " + d.Name + ")"
			if d.Algo == "MD5" {
				how += " (MD5: a weak hash)"
			}
			out = append(out, distroMatch{Checksums: rec.Checksums, Upstream: upstream, How: how})
			return
		}
		var other []string
		for _, d := range files {
			if m := archiveVersionRE.FindStringSubmatch(d.Name); m != nil && stem != "" && strings.ToLower(m[1]) == stem {
				other = append(other, d.Name)
			}
		}
		if len(other) > 0 {
			candidates = append(candidates, distroMatch{Checksums: rec.Checksums, Upstream: upstream,
				How: where + " lists " + strings.Join(other, ", ") + ", not this file"})
		}
	}
	for _, name := range names {
		// Gentoo: the search is fuzzy; only packages called name (any category)
		if b, err := a.Env.Fetch.Get(a.Ctx, gentooSearch(name), nil); err == nil {
			for _, m := range gentooHitRE.FindAllStringSubmatch(string(b), -1) {
				if atom := m[1]; strings.EqualFold(path.Base(atom), name) {
					try(&recipe.Recipe{Checksums: "gentoo:" + atom}, "gentoo:"+atom)
				}
			}
		} else {
			a.Env.Logf("Gentoo search: %v", err)
		}
		for _, pkg := range uniq([]string{name, strings.ToLower(name)}) {
			try(&recipe.Recipe{Checksums: "fedora:" + pkg}, "")
		}
	}
	if book, err := a.blfsIndex(); err == nil {
		sum, err := fileHash(file, md5.New())
		if err == nil {
			ids := make([]string, 0, len(book.Pkgs))
			for id := range book.Pkgs {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			for _, id := range ids {
				if p := book.Pkgs[id]; p.MD5 != "" && strings.EqualFold(p.MD5, sum) {
					out = append(out, distroMatch{Checksums: "blfs:" + id, Upstream: "blfs:" + id,
						How: "MD5 in the BLFS " + book.Release + " book (" + id + ") (as " + filepath.Base(p.URL) + ") (MD5: a weak hash)"})
				}
			}
		}
	}
	// the strongest first: the first match becomes the recipe's checksums
	sort.SliceStable(out, func(i, j int) bool {
		return !strings.Contains(out[i].How, "weak hash") && strings.Contains(out[j].How, "weak hash")
	})
	return out, candidates
}

// lookupNames are the package names to look a recipe up by: its own, and the
// name in its source file (harfbuzz-gir builds harfbuzz-15.1.0.tar.xz); a
// Perl module's also as perl-DIST, as Fedora names them (perl-XML-Parser).
func lookupNames(name, fileName string) []string {
	names := []string{name}
	if m := archiveVersionRE.FindStringSubmatch(fileName); m != nil && m[1] != "" {
		names = append(names, m[1])
		if strings.HasPrefix(name, "perl-") && !strings.HasPrefix(m[1], "perl-") {
			names = append(names, "perl-"+m[1])
		}
	}
	return uniq(names)
}

func uniq(s []string) []string {
	var out []string
	for _, x := range s {
		if !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}

// archiveVersionRE finds the version in an archive's file name.
// (name-1.2, name_1.2, v1.2, or LVM2.2.03.44: a dot before the version)
var archiveVersionRE = regexp.MustCompile(`^(.*?)(?:[-_]v?|\.)([0-9][0-9A-Za-z.+_~]*?)\.(tar\.(gz|xz|bz2|zst|lz|lzma)|tgz|tbz2|txz|zip|crate)$`)

// versionFromFile returns the version in an archive name (bluez-5.88.tar.xz: 5.88).
func versionFromFile(base string) string {
	if m := archiveVersionRE.FindStringSubmatch(base); m != nil {
		return m[2]
	}
	return ""
}

// recipeNew writes a recipe for an archive (lpm recipes new NAME URL).
func (a app) recipeNew(args []string) error {
	if from := a.Opts.Value("from"); from != "" {
		if len(args) != 1 {
			return errors.New("usage: lpm recipes new NAME --from lfs:PACKAGE|blfs:PACKAGE [-n]")
		}
		if err := checkRecipeName(args[0]); err != nil {
			return err
		}
		return a.recipeFromBook(args[0], from, true)
	}
	if len(args) != 2 {
		return errors.New("usage: lpm recipes new NAME URL [--version V] [--file LOCAL] [--unverified] [-n] | NAME --from lfs:PACKAGE|blfs:PACKAGE")
	}
	name, src := args[0], args[1]
	if err := checkRecipeName(name); err != nil {
		return err
	}
	if u, err := url.Parse(src); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return fmt.Errorf("%q: want the archive's http(s) URL", src)
	}
	dir := filepath.Join(a.recipeRoot(), name)
	if _, err := os.Stat(dir); err == nil {
		return fmt.Errorf("%s exists: lpm recipes show %s", dir, name)
	}
	base := path.Base(src)
	ver := cmp.Or(a.Opts.Value("version"), versionFromFile(base))
	if ver == "" {
		return fmt.Errorf("no version in %s: give it with --version", base)
	}
	dry := a.Dry()
	cache := filepath.Join(a.Cfg.Paths.Cache, "recipes", name, base)
	keep := false
	if local := a.Opts.Value("file"); local != "" {
		// the copy this machine has (the one its build was made from): verified
		// like a download, and the recipe's cache; nothing is downloaded
		abs, err := filepath.Abs(local)
		if err != nil {
			return err
		}
		if fi, err := os.Stat(abs); err != nil || !fi.Mode().IsRegular() {
			return fmt.Errorf("--file %s: not a file", local)
		}
		if filepath.Base(abs) != base {
			return fmt.Errorf("--file %s is not %s (the URL's file)", filepath.Base(abs), base)
		}
		cache, keep = abs, true
	} else {
		if err := os.MkdirAll(filepath.Dir(cache), 0o755); err != nil {
			return err
		}
		if _, err := a.Env.Fetch.Fetch(a.Ctx, []string{src}, cache, fetch.Opts{Label: base}); err != nil {
			return err
		}
		defer func() {
			if !keep {
				os.Remove(cache)
			}
		}()
	}
	sum, err := fileHash(cache, sha256.New())
	if err != nil {
		return err
	}
	matches, candidates := a.findDistroMatches(lookupNames(name, base), cache, base)
	for _, c := range candidates {
		ui.Info("%s (unconfirmed): %s", c.Checksums, c.How)
	}
	for _, m := range matches {
		ui.Info("%s: %s", m.Checksums, m.How)
	}
	rec := &recipe.Recipe{Name: name, Version: ver, Archive: recipe.Archive{URL: src}}
	var lines [][2]string
	lines = append(lines, [2]string{"version", ver}, [2]string{"source", src}, [2]string{"sha256", sum})
	verified := ""
	if len(matches) > 0 {
		verified = matches[0].How + " (" + time.Now().Format("2006-01-02") + ")"
		lines = append(lines, [2]string{"verified", verified})
	} else if !a.Opts.Bool("unverified") {
		return fmt.Errorf("no distribution (Gentoo, Fedora, the BLFS book) lists %s with this hash: check the download yourself "+
			"(sha256 %s) and run again with --unverified; the recipe then needs checksums or a signature for automatic upgrades", base, sum)
	} else {
		ui.Warn("%s is not verified by any distribution (--unverified): sha256 %s", base, sum)
	}
	lines = append(lines, [2]string{"cache", cache})
	upstream := ""
	if rec.ReleaseSource() == "" { // the URL is not on a forge lpm reads releases from
		for _, m := range matches {
			if m.Upstream != "" {
				upstream = m.Upstream
				break
			}
		}
	}
	if upstream != "" {
		lines = append(lines, [2]string{"upstream", upstream})
	}
	if len(matches) > 0 {
		lines = append(lines, [2]string{"checksums", matches[0].Checksums})
	}
	text := "# written by lpm recipes new on " + time.Now().Format("2006-01-02") + "\n"
	for _, l := range lines {
		text += l[0] + " = " + recipe.Quote(l[1]) + "\n"
	}
	if _, err := recipe.Parse(name, text); err != nil {
		return fmt.Errorf("the recipe would not parse: %w", err)
	}
	if rec.ReleaseSource() == "" && upstream == "" {
		ui.Warn("no release source found: lpm upgrade cannot report new releases (set upstream = …; lpm help recipes)")
	}
	fmt.Print(text)
	if dry {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "recipe.toml"), []byte(text), 0o644); err != nil {
		return err
	}
	stub := "# how this machine builds " + name + " (lpm help build): system = \"meson\", options = [...],\n" +
		"# env, or steps = \"\"\"...\"\"\". Empty: lpm detects the build system and uses its defaults.\n"
	if err := os.WriteFile(filepath.Join(dir, "build.toml"), []byte(stub), 0o644); err != nil {
		return err
	}
	keep = true
	ui.Info("wrote %s and an empty build.toml (build it: sudo lpm build --native recipe:%s)", filepath.Join(dir, "recipe.toml"), name)
	if recipe.Changed != nil {
		recipe.Changed(dir, name, "new recipe, version "+ver)
	}
	return nil
}

var recipeNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9+_.-]*$`)

func checkRecipeName(n string) error {
	if !recipeNameRE.MatchString(n) {
		return fmt.Errorf("%q is not a recipe name (letters, digits, + _ . -)", n)
	}
	return nil
}

// recipeAudit reports archive recipes that cannot be upgraded automatically
// (no verification, no release source) and what the distributions offer
// for them; with --apply it adds the lines (lpm recipes audit).
func (a app) recipeAudit(names []string) error {
	recs, errs := a.listRecipes()
	for _, e := range errs {
		ui.Error("%v", e)
	}
	dry := a.Dry()
	apply := a.Opts.Bool("apply") && !dry
	fine, fixable, open := 0, 0, 0
	for _, rec := range recs {
		if len(names) > 0 && !slices.Contains(names, rec.Name) {
			continue
		}
		if rec.Git != "" {
			continue // git recipes follow a branch; nothing to verify
		}
		noCheck := rec.Checksums == "" && rec.Signature == ""
		noSource := rec.ReleaseSource() == "" && rec.Follows == "" // a follower moves with what it follows
		if !noCheck && !noSource {
			fine++
			continue
		}
		var lacks []string
		if noCheck {
			lacks = append(lacks, "no checksums or signature (new releases cannot be verified)")
		}
		if noSource {
			lacks = append(lacks, "no release source (new releases are not found)")
		}
		fmt.Printf("%s %s %s: %s\n", ui.Mark(false), rec.Name, rec.Version, strings.Join(lacks, "; "))
		file, err := a.recipeArchive(rec.Archive)
		if err != nil {
			fmt.Printf("    cannot look it up: %v\n", err)
			open++
			continue
		}
		srcName := path.Base(rec.Archive.URL)
		matches, candidates := a.findDistroMatches(lookupNames(rec.Name, srcName), file, srcName)
		var add [][2]string
		if noSource {
			for _, m := range matches {
				if m.Upstream != "" {
					add = append(add, [2]string{"upstream", m.Upstream})
					break
				}
			}
		}
		if noCheck && len(matches) > 0 {
			add = append(add, [2]string{"checksums", matches[0].Checksums})
		}
		for _, m := range matches {
			fmt.Printf("    %s: %s\n", m.Checksums, m.How)
		}
		if len(add) == 0 {
			fmt.Println("    no distribution lists this file")
			for _, c := range candidates {
				fmt.Printf("    %s (unconfirmed): %s; a new release would be checked against it:\n      checksums = %s  (add by hand if it is the same project)\n",
					c.Checksums, c.How, recipe.Quote(c.Checksums))
			}
			if len(candidates) == 0 {
				fmt.Println("    add checksums/signature (or upstream) by hand (lpm help recipes)")
			}
			open++
			continue
		}
		fixable++
		for _, x := range add {
			fmt.Printf("    + %s = %s\n", x[0], recipe.Quote(x[1]))
		}
		if apply {
			if err := rec.AddKeys(add); err != nil {
				ui.Error("%s: %v", rec.Name, err)
				continue
			}
			ui.Info("%s: added to %s", rec.Name, filepath.Join(rec.Dir, "recipe.toml"))
		}
	}
	verb := "can be fixed (lpm recipes audit --apply)"
	if dry && a.Opts.Bool("apply") {
		verb = "would be fixed (dry run: nothing written)"
	} else if apply {
		verb = "fixed"
	}
	ui.Info("%d recipe(s) ready for verified upgrades; %d %s; %d need a hand", fine, fixable, verb, open)
	if open > 0 || (fixable > 0 && !apply) {
		return &cli.ExitError{Code: 1}
	}
	return nil
}
