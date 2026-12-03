package solver

import (
	"sort"
	"strings"

	"github.com/IgorCielniak/getod/internal/pkg"
	"github.com/IgorCielniak/getod/internal/version"
)

// Unmet is a dependency of an installed package that no installed package
// satisfies.
type Unmet struct {
	Package string
	Dep     pkg.Dep
	// Near lists installed packages with a matching name whose version does
	// not satisfy the constraint ("libfoo 1.0").
	Near []string
}

// Conflict is a pair of installed packages where A declares a conflict with B.
type Conflict struct {
	A, B string
	With version.Constraint
}

// Check reports unmet dependencies and conflicts among installed packages.
// hasFile, if not nil, answers file dependencies ("/bin/sh") that no
// package's metadata provides (installed records carry no file lists).
func Check(s version.Scheme, installed map[string]*pkg.Package, hasFile func(string) bool) ([]Unmet, []Conflict) {
	sv := &solver{s: s, chosen: installed, provided: map[string][]*pkg.Package{}}
	for _, p := range installed {
		for _, k := range p.ProvideKeys() {
			sv.provided[k] = append(sv.provided[k], p)
		}
	}
	names := make([]string, 0, len(installed))
	for n := range installed {
		names = append(names, n)
	}
	sort.Strings(names)
	var unmet []Unmet
	var conflicts []Conflict
	for _, n := range names {
		p := installed[n]
		if p == nil {
			continue
		}
		for _, d := range p.Depends {
			if len(d) == 0 || sv.satisfied(d) || (hasFile != nil && fileDep(d, hasFile)) {
				continue
			}
			u := Unmet{Package: n, Dep: d}
			for _, c := range d {
				if q := installed[c.Name]; q != nil {
					u.Near = append(u.Near, q.Name+" "+q.Version)
				}
			}
			unmet = append(unmet, u)
		}
		for _, c := range p.Conflicts {
			if c.Name == n {
				continue
			}
			cands := append([]*pkg.Package{}, sv.provided[c.Name]...)
			if q := installed[c.Name]; q != nil {
				cands = append(cands, q)
			}
			seen := map[string]bool{}
			for _, q := range cands {
				if q.Name == n || seen[q.Name] || !sv.satisfiedBy(c, q) {
					continue
				}
				seen[q.Name] = true
				conflicts = append(conflicts, Conflict{A: n, B: q.Name, With: c})
			}
		}
	}
	return unmet, conflicts
}

func fileDep(d pkg.Dep, hasFile func(string) bool) bool {
	for _, c := range d {
		if strings.HasPrefix(c.Name, "/") && hasFile(c.Name) {
			return true
		}
	}
	return false
}
