package solver

import (
	"sort"

	"github.com/IgorCielniak/getod/internal/pkg"
	"github.com/IgorCielniak/getod/internal/version"
)

// Satisfies reports whether p satisfies c by name, provides or file path.
func Satisfies(s version.Scheme, c version.Constraint, p *pkg.Package) bool {
	return (&solver{s: s}).satisfiedBy(c, p)
}

// Candidates returns the packages of ix that can satisfy d, best first (the
// order the resolver tries them in: real names newest first, then providers).
func Candidates(ix *pkg.Index, s version.Scheme, d pkg.Dep) []*pkg.Package {
	sv := &solver{ix: ix, s: s, chosen: map[string]*pkg.Package{}, provided: map[string][]*pkg.Package{}}
	return sv.candidates(d)
}

// installedSolver indexes installed packages by the names they provide, each
// list sorted by name so that choices are deterministic.
func installedSolver(s version.Scheme, installed map[string]*pkg.Package) *solver {
	sv := &solver{s: s, chosen: installed, provided: map[string][]*pkg.Package{}}
	for _, p := range installed {
		for _, k := range p.ProvideKeys() {
			sv.provided[k] = append(sv.provided[k], p)
		}
	}
	for _, l := range sv.provided {
		sort.Slice(l, func(i, j int) bool { return l[i].Name < l[j].Name })
	}
	return sv
}

// resolveInstalled returns the installed packages satisfying d. With all
// false only the first one, chosen like Reachable does (real names first, in
// alternative order); otherwise every installed package satisfying any
// alternative.
func (sv *solver) resolveInstalled(d pkg.Dep, all bool) []string {
	var out []string
	seen := map[string]bool{}
	add := func(n string) {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	for _, c := range d {
		if q := sv.chosen[c.Name]; q != nil && sv.satisfiedBy(c, q) {
			add(q.Name)
			if !all {
				return out
			}
		}
		for _, q := range sv.provided[c.Name] {
			if sv.satisfiedBy(c, q) {
				add(q.Name)
				if !all {
					return out
				}
			}
		}
	}
	return out
}

// DepEdges maps every installed package to the installed packages its
// dependencies resolve to (sorted, without self references). With all false
// each dependency counts once, resolved as autoremove does; with all true
// every installed package satisfying an alternative counts.
func DepEdges(s version.Scheme, installed map[string]*pkg.Package, all bool) map[string][]string {
	sv := installedSolver(s, installed)
	edges := make(map[string][]string, len(installed))
	for n, p := range installed {
		set := map[string]bool{}
		for _, d := range p.Depends {
			for _, q := range sv.resolveInstalled(d, all) {
				if q != n {
					set[q] = true
				}
			}
		}
		l := make([]string, 0, len(set))
		for q := range set {
			l = append(l, q)
		}
		sort.Strings(l)
		edges[n] = l
	}
	return edges
}

// Unresolved returns the dependencies of p that no installed package satisfies.
func Unresolved(s version.Scheme, installed map[string]*pkg.Package, p *pkg.Package) []pkg.Dep {
	sv := installedSolver(s, installed)
	var out []pkg.Dep
	for _, d := range p.Depends {
		if len(sv.resolveInstalled(d, false)) == 0 {
			out = append(out, d)
		}
	}
	return out
}
