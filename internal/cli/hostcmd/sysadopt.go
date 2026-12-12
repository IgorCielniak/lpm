package hostcmd

import (
	"fmt"
	"strings"

	"github.com/IgorCielniak/lpm/internal/blfs"
	"github.com/IgorCielniak/lpm/internal/cli"
	"github.com/IgorCielniak/lpm/internal/sysstore"
	"github.com/IgorCielniak/lpm/internal/ui"
)

// adoptOutcome is what happened to one package of a batch.
type adoptOutcome struct {
	name, what string
	failed     bool
}

// sysAdoptBook adopts packages of the LFS and BLFS books from the books'
// lists, without building them (lpm sys adopt --from book NAME...): for each
// a system recipe (written from the book when there is none), then the
// files its lists name, less those another installed book package's lists
// name too. Packages that are system packages already are skipped, so a
// batch can be run again after a failure; nothing on disk changes.
func (a app) sysAdoptBook(names []string) error {
	s := a.sysStore()
	lb, lerr := a.lfsIndex()
	bb, berr := a.blfsIndex()
	if lerr != nil && berr != nil {
		return fmt.Errorf("no book: %v; %v", lerr, berr)
	}
	verOpt := a.Opts.Value("version")
	if verOpt != "" && len(names) != 1 {
		return fmt.Errorf("--version names the installed version of one package")
	}
	type job struct {
		name, kind, id string
		p              *blfs.Package
		ver            string
	}
	var jobs []job
	var out []adoptOutcome
	extra := map[string]bool{}
	for _, n := range names {
		n = strings.TrimPrefix(n, "sys:")
		if s.Installed(n) {
			out = append(out, adoptOutcome{n, "a system package already (skipped)", false})
			continue
		}
		j := job{name: n}
		rec, rerr := a.findRecipe(n)
		if rerr == nil {
			if rec.Target != "system" {
				out = append(out, adoptOutcome{n, "its recipe builds into /opt (target = \"system\" is a system package)", true})
				continue
			}
			if k, id, ok := strings.Cut(rec.Upstream, ":"); ok && (k == "lfs" || k == "blfs") {
				j.kind, j.id = k, id
			}
			j.ver = rec.Version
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
			if j.kind == "" {
				out = append(out, adoptOutcome{n, "in neither book (a recipe with upstream = \"lfs:ID\" or \"blfs:ID\" names its page)", true})
				continue
			}
		}
		if j.kind == "lfs" {
			j.p = lb.Pkgs[j.id]
		} else if bb != nil {
			j.p = bb.Pkgs[j.id]
		}
		if j.p == nil {
			out = append(out, adoptOutcome{n, "the book has no package " + j.id, true})
			continue
		}
		if verOpt != "" {
			j.ver = verOpt
		}
		if j.ver == "" {
			j.ver = j.p.Version
		}
		if len(j.p.Programs)+len(j.p.Libraries)+len(j.p.Directories)+len(j.p.Paths) == 0 {
			out = append(out, adoptOutcome{n, "the book lists no programs, libraries or directories of it (adopt it from a build: lpm sys adopt " + n + ")", true})
			continue
		}
		extra[j.id] = true
		jobs = append(jobs, j)
	}
	if len(jobs) > 0 {
		release, err := a.LockState()
		if err != nil {
			return err
		}
		defer release()
		x := newSysIndex(s.Root)
		vers := map[string]string{}
		for _, j := range jobs {
			vers[j.id] = j.ver
		}
		claims := x.bookClaims([]*blfs.Book{lb, bb}, extra, func(id string) string { return vers[id] })
		for _, j := range jobs {
			var mine, sharedPaths []string
			key := softwareKey(j.p)
			for _, f := range x.bookFiles(j.p, j.ver) {
				for _, path := range x.expand(f) {
					if c := claims[path]; len(c) == 1 && c[0] == key {
						mine = append(mine, path)
					} else if len(c) > 1 {
						sharedPaths = append(sharedPaths, path+" ("+strings.Join(c, ", ")+")")
					}
				}
			}
			shared := len(sharedPaths)
			if a.Opts.Bool("v", "verbose") {
				for _, sp := range sharedPaths {
					fmt.Printf("    %s %s %s\n", j.name, ui.Dim("left out, claimed by"), sp)
				}
			}
			label := j.name + " " + j.ver
			if len(mine) == 0 {
				out = append(out, adoptOutcome{label, "none of the files the book lists are on this system", true})
				continue
			}
			sharedNote := ""
			if shared > 0 {
				sharedNote = fmt.Sprintf("; %s the lists of other installed packages name too, left out", ui.NOf(shared, "path"))
			}
			if a.Dry() {
				if _, err := a.findRecipe(j.name); err != nil {
					ui.Info("would write the recipe %s from the %s book (%s:%s)", j.name, strings.ToUpper(j.kind), j.kind, j.id)
				}
				out = append(out, adoptOutcome{label, fmt.Sprintf("would record %s%s", ui.NOf(len(mine), "path"), sharedNote), false})
				if a.Opts.Bool("v", "verbose") {
					for _, m := range mine {
						fmt.Println("    " + m)
					}
				}
				continue
			}
			rec, err := a.findRecipe(j.name)
			if err != nil {
				if err := a.recipeFromBook(j.name, j.kind+":"+j.id, false); err != nil {
					out = append(out, adoptOutcome{label, "writing its recipe: " + err.Error(), true})
					continue
				}
				if rec, err = a.findRecipe(j.name); err != nil {
					out = append(out, adoptOutcome{label, err.Error(), true})
					continue
				}
			}
			if rec.Version != j.ver {
				out = append(out, adoptOutcome{label, fmt.Sprintf("its recipe is version %s (set the recipe to the installed version, or --version)", rec.Version), true})
				continue
			}
			pkg := &sysstore.Package{Name: j.name, Version: j.ver, Origin: "recipe:" + j.name, Verified: rec.Verified, Source: sysstore.SourceBook}
			rep, tx, err := s.AdoptList(pkg, mine)
			if err != nil {
				out = append(out, adoptOutcome{label, err.Error(), true})
				continue
			}
			note := ""
			if len(rep.Owned) > 0 {
				note = fmt.Sprintf("; %s other packages own, left out", ui.NOf(len(rep.Owned), "path"))
			}
			out = append(out, adoptOutcome{label, fmt.Sprintf("recorded %s from the %s book's lists%s%s (transaction %s)",
				ui.NOf(rep.Recorded, "path"), strings.ToUpper(j.kind), sharedNote, note, tx.ID), false})
		}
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
