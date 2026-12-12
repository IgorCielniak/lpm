package hostcmd

import (
	"crypto/md5"
	"crypto/sha256"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/IgorCielniak/lpm/internal/blfs"
	"github.com/IgorCielniak/lpm/internal/cli"
	"github.com/IgorCielniak/lpm/internal/recipe"
	"github.com/IgorCielniak/lpm/internal/sysstore"
	"github.com/IgorCielniak/lpm/internal/ui"
)

// adoptOutcome is what happened to one package of a batch.
type adoptOutcome struct {
	name, what string
	failed     bool
}

// adoptJob is one package of lpm sys adopt --from.
type adoptJob struct {
	name     string
	kind, id string        // its book page ("" when it has none)
	p        *blfs.Package // that page
	ver      string        // the installed version
	verHow   []string      // the evidence of it (lpm sys versions)
	recVer   string        // the version of its recipe ("" without one)
	rec      swRecord      // --from records: its install record
}

// sysAdopt adopts software installed before lpm without building it (lpm
// sys adopt --from book|records NAME...): for each a system recipe (written
// from the book when there is none), then its files, from the books' lists
// (less what another installed package's lists or an install record name
// too) or from the record the software made when it was installed (Python
// RECORD, Perl .packlist). Packages that are system packages already are
// skipped, so a batch can be run again after a failure; nothing on disk
// changes.
func (a app) sysAdopt(from string, names []string) error {
	s := a.sysStore()
	lb, lerr := a.lfsIndex()
	bb, berr := a.blfsIndex()
	useBook, useArchive, useRecords := false, false, false
	for _, m := range strings.Split(from, "+") {
		switch m {
		case "book":
			useBook = true
		case "archive":
			useArchive = true
		case "records":
			useRecords = true
		}
	}
	if useBook && lerr != nil && berr != nil {
		return fmt.Errorf("no book: %v; %v", lerr, berr)
	}
	verOpt := a.Opts.Value("version")
	if verOpt != "" && (len(names) != 1 || from == "records") {
		return fmt.Errorf("--version names the installed version of one package (a record has its version)")
	}
	x := newSysIndex(s.Root)
	var jobs []adoptJob
	var out []adoptOutcome
	extra := map[string]bool{}
	for _, n := range names {
		n = sysNameFor(strings.TrimPrefix(n, "sys:"))
		given := n                  // its install record's name (Class::Inspector)
		if !sysstore.ValidName(n) { // a module's name: the package is its book page's (perl-class-inspector)
			for _, b := range []*blfs.Book{bb, lb} {
				if b == nil {
					continue
				}
				if p, err := b.Find(n); err == nil && sysstore.ValidName(sysNameFor(p.ID)) {
					n = sysNameFor(p.ID)
					break
				}
			}
			if !sysstore.ValidName(n) {
				out = append(out, adoptOutcome{n, "not a system package name, and no book page names it (lowercase letters, digits, + . _ -)", true})
				continue
			}
		}
		if s.Installed(n) && !a.Opts.Bool("again") {
			out = append(out, adoptOutcome{n, "a system package already (skipped; --again adopts it again)", false})
			continue
		}
		j := adoptJob{name: n}
		if rec, err := a.findRecipe(n); err == nil {
			if rec.Target != "system" {
				out = append(out, adoptOutcome{n, "its recipe builds into /opt (target = \"system\" is a system package)", true})
				continue
			}
			if k, id, ok := strings.Cut(rec.Upstream, ":"); ok && (k == "lfs" || k == "blfs") {
				j.kind, j.id = k, id
			}
			j.ver, j.recVer = rec.Version, rec.Version
		}
		if j.kind == "" { // by ID, then by name (procps-ng is the LFS book's procps)
			for _, bk := range []struct {
				kind string
				b    *blfs.Book
			}{{"lfs", lb}, {"blfs", bb}} {
				if bk.b == nil {
					continue
				}
				if p, err := bk.b.Find(n); err == nil {
					j.kind, j.id = bk.kind, p.ID
					break
				}
			}
		}
		if j.kind == "lfs" && lb != nil {
			j.p = lb.Pkgs[j.id]
		} else if j.kind == "blfs" && bb != nil {
			j.p = bb.Pkgs[j.id]
		}
		switch {
		case useBook:
			if j.p == nil {
				out = append(out, adoptOutcome{n, "in neither book (a recipe with upstream = \"lfs:ID\" or \"blfs:ID\" names its page)", true})
				continue
			}
			if why := a.adoptVersion(x, &j, verOpt); why != "" {
				out = append(out, adoptOutcome{n, why, true})
				continue
			}
			if !useArchive && len(j.p.Programs)+len(j.p.Libraries)+len(j.p.Directories)+len(j.p.Paths) == 0 {
				out = append(out, adoptOutcome{n, "the book lists no programs, libraries or directories of it (--from book+archive adds its source archive's files; lpm sys adopt --from records " + n + ", or from a build: lpm sys adopt " + n + ")", true})
				continue
			}
			extra[j.id] = true
		case useArchive:
			if j.ver == "" && j.p == nil {
				out = append(out, adoptOutcome{n, "neither a recipe nor a book page: its archive is not known", true})
				continue
			}
			if j.p != nil {
				if why := a.adoptVersion(x, &j, verOpt); why != "" {
					out = append(out, adoptOutcome{n, why, true})
					continue
				}
			}
		case useRecords:
			r, ok := x.findRecord(given)
			if !ok && j.p != nil {
				if r, ok = x.findRecord(j.id); !ok {
					r, ok = x.findRecord(j.p.Name)
				}
			}
			if !ok {
				out = append(out, adoptOutcome{n, "no install record of it (a Python RECORD or Perl .packlist)", true})
				continue
			}
			j.rec = r
			if r.version == "" {
				out = append(out, adoptOutcome{n, "its install record does not say its version", true})
				continue
			}
			j.ver = r.version
		}
		jobs = append(jobs, j)
	}
	if len(jobs) == 0 {
		return reportAdopt(out, a.Dry())
	}
	release, err := a.LockState()
	if err != nil {
		return err
	}
	defer release()
	var claims map[string][]string
	if useBook {
		vers := map[string]string{}
		for _, j := range jobs {
			vers[j.id] = j.ver
		}
		claims = x.bookClaims([]*blfs.Book{lb, bb}, extra, func(id string) string { return vers[id] })
	}
	verbose := a.Opts.Bool("v", "verbose")
	recorded := 0
	memo, contested := a.archiveClaims(x, jobs, useArchive)
	var own map[string]string // for the dry run's count
	for _, j := range jobs {
		label := j.name + " " + j.ver
		var mine []string
		note, how, source := "", "", ""
		var hows []string
		have := map[string]bool{}
		bookPaths := 0
		failed := ""
		if useBook {
			var sharedPaths []string
			recorded := 0
			key := softwareKey(j.p)
			paths, later, older := x.bookPaths(j.p, j.ver)
			// an older file below its directories is its own when its source archive has it
			var notInArchive []string
			if len(older) > 0 {
				sums, why := map[string]bool{}, ""
				switch files, err := a.adoptArchives(j); {
				case err != nil:
					why = err.Error()
				case len(files) == 0:
					why = "its source archive is not known before its recipe is written"
				default:
					for _, file := range files {
						more, err := archiveSums(file)
						if err != nil {
							why = filepath.Base(file) + ": " + err.Error()
							break
						}
						for k := range more {
							sums[k] = true
						}
					}
				}
				for _, o := range older {
					if sum, err := fileHash(filepath.Join(x.root, o), sha256.New()); err == nil && sums[sum] {
						paths = append(paths, o)
					} else {
						notInArchive = append(notInArchive, o)
					}
				}
				if why != "" {
					note += fmt.Sprintf("; %s below its directories older than its files not checked (%s), left out", ui.NOf(len(older), "path"), why)
					notInArchive = nil
				}
			}
			for _, path := range paths {
				c := claims[path]
				switch {
				case len(c) == 1 && c[0] == key:
					if !have[path] {
						have[path] = true
						mine = append(mine, path)
						bookPaths++
					}
				case len(c) > 1:
					sharedPaths = append(sharedPaths, path+" ("+strings.Join(c, ", ")+")")
					for _, k := range c {
						if strings.HasPrefix(k, "rec:") {
							recorded++
							break
						}
					}
				}
			}
			if verbose {
				for _, sp := range sharedPaths {
					fmt.Printf("    %s %s %s\n", j.name, ui.Dim("left out, claimed by"), sp)
				}
				for _, l := range later {
					fmt.Printf("    %s %s %s\n", j.name, ui.Dim("left out, installed later than its files:"), l)
				}
				for _, o := range notInArchive {
					fmt.Printf("    %s %s %s\n", j.name, ui.Dim("left out, older than its files and not in its source archive:"), o)
				}
			}
			if bookPaths == 0 && !useArchive {
				failed = "none of the files the book lists are on this system"
				if recorded > 0 && recorded == len(sharedPaths) {
					failed = "its files are in an install record: lpm sys adopt --from records " + j.name
				}
			}
			if len(sharedPaths) > 0 {
				note += fmt.Sprintf("; %s the lists of other installed software name too, left out", ui.NOf(len(sharedPaths), "path"))
			}
			if len(notInArchive) > 0 {
				note += fmt.Sprintf("; %s below its directories older than its files and not in its source archive, left out", ui.NOf(len(notInArchive), "path"))
			}
			if len(later) > 0 {
				note += fmt.Sprintf("; %s below its directories installed later than its files (other software's), left out", ui.NOf(len(later), "path"))
			}
			if bookPaths > 0 {
				hows = append(hows, fmt.Sprintf("the %s book's lists (%d)", strings.ToUpper(j.kind), bookPaths))
				source = sysstore.SourceBook
			}
		}
		if useArchive && failed == "" {
			file, err := a.adoptArchive(j)
			switch {
			case err != nil:
				failed = err.Error()
			case file == "": // -n: the recipe is to be written first
				ui.Info("would write the recipe %s from the %s book (%s:%s); its archive then tells its files", j.name, strings.ToUpper(j.kind), j.kind, j.id)
				hows = append(hows, "its archive's files (known once the recipe is written)")
			default:
				read, ok := memo[file]
				matches, total, err := read.matches, read.total, error(nil)
				if !ok {
					matches, total, err = x.archiveFiles(file)
				}
				if err != nil {
					failed = filepath.Base(file) + ": " + err.Error()
					break
				}
				stamped, added, others := 0, 0, 0
				for _, m := range matches {
					if o := contested[m.path]; o != "" && o != j.name {
						others++
						if verbose && a.Dry() {
							fmt.Printf("    %s %s %s\n", m.member, ui.Dim("is, but another package's archive has it too:"), m.path)
						}
						continue
					}
					if !have[m.path] {
						have[m.path] = true
						mine = append(mine, m.path)
						added++
					}
					if m.changed > 0 {
						stamped++
					}
					if verbose && a.Dry() {
						extra := ""
						if m.changed > 0 {
							extra = ui.Dim(fmt.Sprintf(" (%d line(s) changed at install)", m.changed))
						}
						fmt.Printf("    %s %s %s%s\n", m.member, ui.Dim("is"), m.path, extra)
					}
				}
				if len(matches) == 0 && !useBook {
					failed = fmt.Sprintf("none of the %d files of %s are on this system (another version installed?)", total, filepath.Base(file))
					break
				}
				hows = append(hows, fmt.Sprintf("its archive (%d of its %d files: %d the same, %d with a few lines changed at install)", len(matches)-others, total, len(matches)-others-stamped, stamped))
				if others > 0 {
					note += fmt.Sprintf("; %s other packages' archives have too, left out", ui.NOf(others, "path"))
				}
				if source == "" {
					source = sysstore.SourceArchive
				}
			}
		}
		if useBook && useArchive && failed == "" && len(mine) == 0 && !a.Dry() {
			failed = "neither the book's lists nor its archive name a file on this system"
		}
		if useRecords {
			mine = j.rec.paths
			what := "RECORD"
			if j.rec.kind == "perl" {
				what = ".packlist"
			}
			hows, source = []string{"its " + what + " (" + j.rec.name + ")"}, sysstore.SourceRecords
		}
		if failed != "" {
			out = append(out, adoptOutcome{label, failed, true})
			continue
		}
		how = strings.Join(hows, " and ")
		if j.p != nil && j.ver != j.p.Version && len(j.verHow) > 0 {
			note += fmt.Sprintf("; the book has %s, this system %s (%s)", j.p.Version, j.ver, j.verHow[0])
		}
		if a.Dry() {
			if j.recVer == "" && j.p != nil {
				at := ""
				if j.ver != j.p.Version {
					at = " and point it at " + j.ver + " (as lpm recipes bump: downloaded and verified)"
				}
				ui.Info("would write the recipe %s from the %s book (%s:%s)%s", j.name, strings.ToUpper(j.kind), j.kind, j.id, at)
			}
			// as the adoption will: each path once, not another package's, not a trigger's
			if own == nil {
				own, _ = s.Owners()
			}
			var kept []string
			skipped, seenC := 0, map[string]bool{}
			for _, m := range mine {
				c, err := s.Canonical(m)
				if err != nil {
					c = m
				}
				if seenC[c] {
					continue
				}
				seenC[c] = true
				if o := own[c]; (o != "" && o != j.name) || (s.Others != nil && s.Others(c) != "") || sysstore.Generated(c) != nil {
					skipped++
					continue
				}
				kept = append(kept, m)
			}
			mine = kept
			if skipped > 0 {
				note += fmt.Sprintf("; %s other packages own or a trigger makes, left out", ui.NOf(skipped, "path"))
			}
			out = append(out, adoptOutcome{label, fmt.Sprintf("would record %s from %s%s", ui.NOf(len(mine), "path"), how, note), false})
			if verbose {
				for _, m := range mine {
					fmt.Println("    " + m)
				}
			}
			continue
		}
		origin, verified := "", ""
		rec, err := a.ensureRecipe(j)
		if err != nil && j.p != nil {
			out = append(out, adoptOutcome{label, err.Error(), true})
			continue
		}
		switch {
		case err == nil && rec.Version != j.ver:
			out = append(out, adoptOutcome{label, fmt.Sprintf("its recipe is version %s, the installed one %s (set the recipe to the installed version first)", rec.Version, j.ver), true})
			continue
		case err == nil:
			origin, verified = "recipe:"+j.name, rec.Verified
		case useRecords: // no recipe and no book page: tracked, not upgradable yet
			origin = j.rec.kind + ":" + j.rec.name
			note += "; no recipe yet: lpm upgrade cannot upgrade it until one is written"
		default:
			out = append(out, adoptOutcome{label, err.Error(), true})
			continue
		}
		pkg := &sysstore.Package{Name: j.name, Version: j.ver, Origin: origin, Verified: verified, Source: source}
		rep, tx, err := s.AdoptList(pkg, mine)
		if err != nil {
			out = append(out, adoptOutcome{label, err.Error(), true})
			continue
		}
		if len(rep.Owned) > 0 {
			note += fmt.Sprintf("; %s other packages own, left out", ui.NOf(len(rep.Owned), "path"))
		}
		if len(rep.Generated) > 0 {
			note += fmt.Sprintf("; %s a trigger makes, left out", ui.NOf(len(rep.Generated), "path"))
		}
		out = append(out, adoptOutcome{label, fmt.Sprintf("recorded %s from %s%s (transaction %s)", ui.NOf(rep.Recorded, "path"), how, note, tx.ID), false})
		recorded++
	}
	err = reportAdopt(out, a.Dry())
	if recorded > 0 {
		a.autoPushRecipes() // the recipes written for them, now installed
	}
	return err
}

// reportAdopt prints the outcome of a batch; an error when something failed.
func reportAdopt(out []adoptOutcome, dry bool) error {
	failed := 0
	for _, o := range out {
		mark := ui.Mark(!o.failed)
		fmt.Printf("  %s %-28s %s\n", mark, o.name, o.what)
		if o.failed {
			failed++
		}
	}
	if len(out) > 1 {
		verb := "adopted"
		if dry {
			verb = "would adopt"
		}
		ui.Info("%s %d of %d (%d failed)", verb, len(out)-failed, len(out), failed)
	}
	if failed > 0 {
		return &cli.ExitError{Code: 1}
	}
	return nil
}

// adoptArchive returns a verified copy of the source archive of a package
// adopted --from archive: its recipe's (written from the book first when
// there is none), or with -n and no recipe the copy of the book's archive
// in /sources when its MD5 is the book's ("" when there is none: the
// recipe would have to be written to know).
func (a app) adoptArchive(j adoptJob) (string, error) {
	if _, err := a.findRecipe(j.name); err != nil && j.p != nil && a.Dry() {
		local := filepath.Join(lfsSourcesDir(), filepath.Base(j.p.URL))
		if s, err := fileHash(local, md5.New()); err == nil && j.p.MD5 != "" && s == j.p.MD5 && j.ver == j.p.Version {
			return local, nil
		}
		return "", nil
	}
	rec, err := a.ensureRecipe(j)
	if err != nil {
		return "", err
	}
	if rec.Archive.SHA256 == "" {
		return "", fmt.Errorf("its recipe has no source archive")
	}
	return a.recipeArchive(rec.Archive)
}

// adoptArchives returns adoptArchive's archive and, when the package has a
// recipe, those of its [extra] table (Tcl's documentation is a tarball of
// its own); none with -n before the recipe is written.
func (a app) adoptArchives(j adoptJob) ([]string, error) {
	file, err := a.adoptArchive(j)
	if err != nil || file == "" {
		return nil, err
	}
	files := []string{file}
	if rec, err := a.findRecipe(j.name); err == nil {
		for _, x := range rec.Extra {
			f, err := a.recipeArchive(x)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", x.Name, err)
			}
			files = append(files, f)
		}
	}
	return files, nil
}

// adoptVersion settles the installed version of a book package to adopt:
// --version, else what the system shows (lpm sys versions), else its
// recipe's. It returns why it cannot: the evidence disagrees, or disagrees
// with the recipe, or there is none and no recipe.
func (a app) adoptVersion(x *sysIndex, j *adoptJob, verOpt string) string {
	if verOpt != "" {
		j.ver = verOpt
		return ""
	}
	if len(j.p.Parts) > 0 && j.recVer == "" {
		return "a page of several packages, each with its own version: adopt them one by one (" + partsHint(j.p.Parts) + ")"
	}
	if j.p.Version == "" && j.recVer == "" {
		return "the book gives no version of it: give it with --version"
	}
	det, how, conflict := installedVersion(x.versionHints(j.p), j.p.Version)
	switch {
	case len(conflict) > 0:
		return "what the system shows of its version disagrees: " + strings.Join(conflict, "; ") + " (say which with --version)"
	case det != "" && j.recVer != "" && det != j.recVer:
		return fmt.Sprintf("its recipe is version %s, the system has %s (%s): set the recipe to %s first (lpm recipes bump %s %s), or --version",
			j.recVer, det, strings.Join(how, ", "), det, j.name, det)
	case det != "":
		j.ver, j.verHow = det, how
	case j.recVer != "":
		j.ver = j.recVer
	default:
		return "nothing on the system shows its version (no .pc, versioned doc directory or file in /sources): give it with --version"
	}
	return ""
}

// ensureRecipe returns the recipe of a package to adopt: its own, or one
// written from its book page, pointed at the installed version when that
// is not the book's (downloaded and verified as lpm recipes bump does; when
// that fails, the recipe just written is removed again). The book lists only
// its own release: a distribution that lists releases of the same file
// (Fedora, Gentoo) verifies the installed one, and becomes the recipe's
// checksums.
func (a app) ensureRecipe(j adoptJob) (*recipe.Recipe, error) {
	rec, err := a.findRecipe(j.name)
	if err == nil || j.p == nil {
		return rec, err
	}
	if err := a.recipeFromBook(j.name, j.kind+":"+j.id, false); err != nil {
		return nil, fmt.Errorf("writing its recipe: %w", err)
	}
	if rec, err = a.findRecipe(j.name); err != nil {
		return nil, err
	}
	if rec.Version != j.ver {
		_, err := a.applyBump(rec, j.ver)
		for _, c := range a.otherDistros(rec) {
			if err == nil {
				break
			}
			ui.Info("%s: the book lists only %s; trying %s (%s)", j.name, rec.Version, c.Checksums, c.How)
			try := *rec
			try.Checksums = c.Checksums
			if _, e := a.applyBump(&try, j.ver); e == nil {
				err = rec.SetChecksums(c.Checksums)
			} else {
				err = fmt.Errorf("%w; %s: %v", err, c.Checksums, e)
			}
		}
		if err != nil {
			os.RemoveAll(rec.Dir)
			commitRecipe(rec.Dir, rec.Name, "removed again: it could not be pointed at the installed "+j.ver)
			return nil, fmt.Errorf("pointing its new recipe at the installed %s: %w (the recipe was removed again)", j.ver, err)
		}
		return a.findRecipe(j.name)
	}
	return rec, nil
}

// otherDistros are the distributions other than the recipe's checksums that
// list its archive or other releases of it (strong hashes first).
func (a app) otherDistros(rec *recipe.Recipe) []distroMatch {
	file, err := a.recipeArchive(rec.Archive)
	if err != nil {
		return nil
	}
	base := path.Base(rec.Archive.URL)
	matches, candidates := a.findDistroMatches(lookupNames(rec.Name, base), file, base)
	var out []distroMatch
	for _, m := range append(matches, candidates...) {
		if m.Checksums != rec.Checksums && !strings.HasPrefix(m.Checksums, "blfs:") && !strings.HasPrefix(m.Checksums, "lfs:") {
			out = append(out, m)
		}
	}
	// Arch's PKGBUILDs keep each release's checksums (looked up by version, at the bump)
	var archNames []string
	for _, n := range lookupNames(rec.Name, base) { // libx11 for libX11-1.8.12.tar.xz
		archNames = append(archNames, strings.ToLower(n))
	}
	for _, n := range uniq(archNames) {
		if c := "arch:" + n; c != rec.Checksums && recipe.ValidArchName(n) {
			out = append(out, distroMatch{Checksums: c, How: "Arch's PKGBUILD of " + n})
		}
	}
	return out
}

// partsHint names the parts of a group page, shortened.
func partsHint(parts []string) string {
	if len(parts) > 8 {
		return strings.Join(parts[:8], ", ") + fmt.Sprintf(" and %d more", len(parts)-8)
	}
	return strings.Join(parts, ", ")
}

// sysNameFor is the system package name of a book package: its id, in
// lower case when only its capitals keep it from being a name (BLFS's
// libXau is the package libxau).
func sysNameFor(id string) string {
	if !sysstore.ValidName(id) && sysstore.ValidName(strings.ToLower(id)) {
		return strings.ToLower(id)
	}
	return id
}

// archiveRead is what archiveFiles found in one archive.
type archiveRead struct {
	matches []archiveMatch
	total   int
}

// archiveClaims reads the archives of a batch's packages once: a file that
// more than one package's archive has (zlib.h in gcc's and binutils' too)
// is none of theirs, unless all but one have it in a directory named after
// that one (gcc-16/zlib/zlib.h: zlib's copy). contested maps such a file
// to its package ("-": none).
func (a app) archiveClaims(x *sysIndex, jobs []adoptJob, useArchive bool) (memo map[string]archiveRead, contested map[string]string) {
	memo, contested = map[string]archiveRead{}, map[string]string{}
	if !useArchive || len(jobs) < 2 {
		return
	}
	type claim struct{ job, member string }
	by := map[string][]claim{}
	for _, j := range jobs {
		rec, err := a.findRecipe(j.name)
		if err != nil {
			continue
		}
		file, err := a.recipeArchive(rec.Archive)
		if err != nil {
			continue
		}
		ms, total, err := x.archiveFiles(file)
		if err != nil {
			continue
		}
		memo[file] = archiveRead{ms, total}
		for _, m := range ms {
			by[m.path] = append(by[m.path], claim{j.name, m.member})
		}
	}
	for p, cs := range by {
		jobsOf := map[string]bool{}
		for _, c := range cs {
			jobsOf[c.job] = true
		}
		if len(jobsOf) < 2 {
			continue
		}
		owner := "-"
		for cand := range jobsOf { // the one whose copy the others bundle
			bundled := true
			for _, c := range cs {
				if c.job != cand && !slices.Contains(strings.Split(strings.ToLower(c.member), "/"), strings.ToLower(cand)) {
					bundled = false
				}
			}
			if bundled {
				owner = cand
			}
		}
		contested[p] = owner
	}
	return
}
