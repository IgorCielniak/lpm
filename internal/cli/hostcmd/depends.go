package hostcmd

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/IgorCielniak/lpm/internal/optstore"
	"github.com/IgorCielniak/lpm/internal/recipe"
	"github.com/IgorCielniak/lpm/internal/ui"
)

// linkedRecipes lists the recipes whose builds the installed package name
// links (the libraries its programs and libraries need, found as the dynamic
// loader finds them, owned by an /opt build or a system package that has a
// recipe), itself left out.
func (a app) linkedRecipes(name string, system bool) ([]string, error) {
	l := a.OptLayout()
	s := a.sysStore()
	var elfs, own []string
	if system {
		p, err := s.Load(name)
		if err != nil {
			return nil, err
		}
		dirs := map[string]bool{}
		for _, e := range p.Entries {
			if e.Type != "f" || (e.Mode&0o111 == 0 && !strings.Contains(filepath.Base(e.Path), ".so")) {
				continue
			}
			f := filepath.Join(s.Root, e.Path)
			if optstore.IsELF(f) {
				elfs = append(elfs, f)
				if strings.Contains(filepath.Base(e.Path), ".so") {
					dirs[filepath.Dir(f)] = true
				}
			}
		}
		for d := range dirs {
			own = append(own, d)
		}
	} else {
		root, err := filepath.EvalSymlinks(filepath.Join(l.Opt, name, "current"))
		if err != nil {
			return nil, fmt.Errorf("%s has no current version in %s", name, l.Opt)
		}
		elfs, own = optstore.ELFFiles(root)
	}
	owners := map[string]bool{}
	for _, lib := range l.Linked(elfs, own) {
		if rest, ok := strings.CutPrefix(lib, l.Opt+"/"); ok {
			owners[strings.SplitN(rest, "/", 2)[0]] = true
			continue
		}
		sysPath := lib
		if s.Root != "/" {
			rel, err := filepath.Rel(s.Root, lib)
			if err != nil || strings.HasPrefix(rel, "..") {
				continue
			}
			sysPath = "/" + rel
		}
		if o, err := s.Owner(sysPath); err == nil && s.Installed(o) {
			owners[o] = true
		}
	}
	delete(owners, name)
	var out []string
	for o := range owners {
		if _, err := a.findRecipe(o); err == nil {
			out = append(out, o)
		}
	}
	sort.Strings(out)
	return out, nil
}

// missingDepends are the linked recipes rec's depends (and follows) do not
// name.
func missingDepends(rec *recipe.Recipe, linked []string) []string {
	var miss []string
	for _, l := range linked {
		if !slices.Contains(rec.Depends, l) && rec.Follows != l {
			miss = append(miss, l)
		}
	}
	return miss
}

// autoDepends adds to recipe name's depends the recipes its new build links
// and the recipe does not name yet (after a build: lpm upgrade then builds
// those first, and rebuilds name when one of them breaks it).
func (a app) autoDepends(name string, system bool) {
	if a.Dry() {
		return
	}
	rec, err := a.findRecipe(name)
	if err != nil {
		return
	}
	linked, err := a.linkedRecipes(name, system)
	if err != nil {
		a.Env.Logf("depends of %s: %v", name, err)
		return
	}
	miss := missingDepends(rec, linked)
	if len(miss) == 0 {
		return
	}
	if err := rec.SetDepends(append(slices.Clone(rec.Depends), miss...)); err != nil {
		ui.Warn("recipe %s links %s, which its depends does not list: %v", name, strings.Join(miss, ", "), err)
		return
	}
	ui.Info("recipe %s: depends now also lists %s (libraries the build links)", name, strings.Join(miss, ", "))
}

// recipeDepends is lpm recipes depends [NAME...] [--apply]: what the
// installed builds of recipes link, against their depends.
func (a app) recipeDepends(names []string) error {
	recs, errs := a.listRecipes()
	for _, e := range errs {
		ui.Error("%v", e)
	}
	apply := a.Opts.Bool("apply") && !a.Dry()
	s := a.sysStore()
	l := a.OptLayout()
	changed, missingTotal := 0, 0
	for _, rec := range recs {
		if len(names) > 0 && !slices.Contains(names, rec.Name) {
			continue
		}
		system := rec.Target == "system"
		if system && !s.Installed(rec.Name) {
			continue
		}
		if !system {
			if _, err := os.Stat(filepath.Join(l.Opt, rec.Name, "current")); err != nil {
				continue
			}
		}
		linked, err := a.linkedRecipes(rec.Name, system)
		if err != nil {
			ui.Error("%s: %v", rec.Name, err)
			continue
		}
		miss := missingDepends(rec, linked)
		var extra []string
		for _, d := range rec.Depends {
			if !slices.Contains(linked, d) {
				extra = append(extra, d)
			}
		}
		if len(miss) == 0 && len(extra) == 0 && len(names) == 0 {
			continue
		}
		fmt.Printf("%s: links %s\n", ui.Bold(rec.Name), orNone(linked))
		if len(miss) > 0 {
			missingTotal += len(miss)
			fmt.Printf("    + depends: %s (linked, not listed)\n", strings.Join(miss, ", "))
		}
		if len(extra) > 0 {
			fmt.Printf("    listed, not linked: %s %s\n", strings.Join(extra, ", "), ui.Dim("(kept: a dependency at build or run time can be one)"))
		}
		if apply && len(miss) > 0 {
			if err := rec.SetDepends(append(slices.Clone(rec.Depends), miss...)); err != nil {
				ui.Error("%s: %v", rec.Name, err)
				continue
			}
			changed++
		}
	}
	switch {
	case apply:
		ui.Info("%s changed", ui.NOf(changed, "recipe"))
	case missingTotal > 0 && a.Opts.Bool("apply"):
		ui.Info("would add %s (dry run: nothing written)", ui.NOf(missingTotal, "dependency"))
	case missingTotal > 0:
		ui.Info("%s missing (lpm recipes depends --apply adds them)", ui.NOf(missingTotal, "dependency"))
	default:
		ui.Info("every installed recipe build lists what it links")
	}
	return nil
}

func orNone(l []string) string {
	if len(l) == 0 {
		return "no other recipe's build"
	}
	return strings.Join(l, ", ")
}
