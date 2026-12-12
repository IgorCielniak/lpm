package hostcmd

import (
	"crypto/md5"
	"fmt"
	"os"
	"path/filepath"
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
	if from == "book" && lerr != nil && berr != nil {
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
		n = strings.TrimPrefix(n, "sys:")
		if s.Installed(n) {
			out = append(out, adoptOutcome{n, "a system package already (skipped)", false})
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
		switch from {
		case "book":
			if j.p == nil {
				out = append(out, adoptOutcome{n, "in neither book (a recipe with upstream = \"lfs:ID\" or \"blfs:ID\" names its page)", true})
				continue
			}
			if why := a.adoptVersion(x, &j, verOpt); why != "" {
				out = append(out, adoptOutcome{n, why, true})
				continue
			}
			if len(j.p.Programs)+len(j.p.Libraries)+len(j.p.Directories)+len(j.p.Paths) == 0 {
				out = append(out, adoptOutcome{n, "the book lists no programs, libraries or directories of it (lpm sys adopt --from records " + n + ", or from a build: lpm sys adopt " + n + ")", true})
				continue
			}
			extra[j.id] = true
		case "archive":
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
		case "records":
			r, ok := x.findRecord(n)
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
	if from == "book" {
		vers := map[string]string{}
		for _, j := range jobs {
			vers[j.id] = j.ver
		}
		claims = x.bookClaims([]*blfs.Book{lb, bb}, extra, func(id string) string { return vers[id] })
	}
	verbose := a.Opts.Bool("v", "verbose")
	for _, j := range jobs {
		label := j.name + " " + j.ver
		var mine []string
		note, how, source := "", "", ""
		switch from {
		case "book":
			var sharedPaths []string
			recorded := 0
			key := softwareKey(j.p)
			for _, f := range x.bookFiles(j.p, j.ver) {
				for _, path := range x.expand(f) {
					c := claims[path]
					switch {
					case len(c) == 1 && c[0] == key:
						mine = append(mine, path)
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
			}
			if verbose {
				for _, sp := range sharedPaths {
					fmt.Printf("    %s %s %s\n", j.name, ui.Dim("left out, claimed by"), sp)
				}
			}
			if len(mine) == 0 {
				why := "none of the files the book lists are on this system"
				if recorded > 0 && recorded == len(sharedPaths) {
					why = "its files are in an install record: lpm sys adopt --from records " + j.name
				}
				out = append(out, adoptOutcome{label, why, true})
				continue
			}
			if len(sharedPaths) > 0 {
				note = fmt.Sprintf("; %s the lists of other installed software name too, left out", ui.NOf(len(sharedPaths), "path"))
			}
			how, source = "the "+strings.ToUpper(j.kind)+" book's lists", sysstore.SourceBook
		case "archive":
			file, err := a.adoptArchive(j)
			if err != nil {
				out = append(out, adoptOutcome{label, err.Error(), true})
				continue
			}
			if file == "" { // -n: the recipe is to be written first
				ui.Info("would write the recipe %s from the %s book (%s:%s); its archive then tells its files", j.name, strings.ToUpper(j.kind), j.kind, j.id)
				out = append(out, adoptOutcome{label, "would write its recipe, then record the files of its archive found on the system", false})
				continue
			}
			matches, total, err := x.archiveFiles(file)
			if err != nil {
				out = append(out, adoptOutcome{label, filepath.Base(file) + ": " + err.Error(), true})
				continue
			}
			if len(matches) == 0 {
				out = append(out, adoptOutcome{label, fmt.Sprintf("none of the %d files of %s are on this system (another version installed?)", total, filepath.Base(file)), true})
				continue
			}
			stamped := 0
			for _, m := range matches {
				mine = append(mine, m.path)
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
			how = fmt.Sprintf("its archive (%d of its %d files: %d the same, %d with a few lines changed at install)", len(matches), total, len(matches)-stamped, stamped)
			source = sysstore.SourceArchive
		case "records":
			mine = j.rec.paths
			what := "RECORD"
			if j.rec.kind == "perl" {
				what = ".packlist"
			}
			how, source = "its "+what+" ("+j.rec.name+")", sysstore.SourceRecords
		}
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
			out = append(out, adoptOutcome{label, fmt.Sprintf("would record %s from %s%s", ui.NOf(len(mine), "path"), how, note), false})
			if verbose && from != "archive" {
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
		case from == "records": // no recipe and no book page: tracked, not upgradable yet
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
		out = append(out, adoptOutcome{label, fmt.Sprintf("recorded %s from %s%s (transaction %s)", ui.NOf(rep.Recorded, "path"), how, note, tx.ID), false})
	}
	return reportAdopt(out, a.Dry())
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
		local := filepath.Join("/sources", filepath.Base(j.p.URL))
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

// adoptVersion settles the installed version of a book package to adopt:
// --version, else what the system shows (lpm sys versions), else its
// recipe's. It returns why it cannot: the evidence disagrees, or disagrees
// with the recipe, or there is none and no recipe.
func (a app) adoptVersion(x *sysIndex, j *adoptJob, verOpt string) string {
	if verOpt != "" {
		j.ver = verOpt
		return ""
	}
	if j.p.Version == "" && j.recVer == "" {
		return "the book's page lists several packages, each with its own version: adopt them one by one"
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
// that fails, the recipe just written is removed again).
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
		if _, err := a.applyBump(rec, j.ver); err != nil {
			os.RemoveAll(rec.Dir)
			return nil, fmt.Errorf("pointing its new recipe at the installed %s: %w (the recipe was removed again)", j.ver, err)
		}
		return a.findRecipe(j.name)
	}
	return rec, nil
}
