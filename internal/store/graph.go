package store

import (
	"sort"

	"github.com/IgorCielniak/getod/internal/solver"
)

// DepGraph maps each installed package to the installed packages its
// dependencies resolve to. all=false resolves every dependency to one
// package, as autoremove does; all=true counts every installed package that
// satisfies an alternative.
func (s *Store) DepGraph(all bool) map[string][]string {
	return solver.DepEdges(s.Scheme, s.InstalledMap(), all)
}

// Reverse inverts a dependency graph: name -> packages depending on it.
func Reverse(g map[string][]string) map[string][]string {
	r := map[string][]string{}
	for n, deps := range g {
		for _, d := range deps {
			r[d] = append(r[d], n)
		}
	}
	for _, l := range r {
		sort.Strings(l)
	}
	return r
}

// isRoot reports whether a package is installed for its own sake.
func (s *Store) isRoot(n string) bool {
	i := s.State.Packages[n]
	return i != nil && (i.Explicit || i.Base)
}

// WhyChains returns, for every explicitly installed (or base) package that
// needs name, the shortest dependency chain from name up to it:
// [name, dependent, ..., root]. A root package itself yields [name].
// Chains are sorted by length, then by root name.
func (s *Store) WhyChains(name string) [][]string {
	if s.State.Packages[name] == nil {
		return nil
	}
	rev := Reverse(s.DepGraph(false))
	// breadth-first search from name along reverse edges; next[x] is the
	// neighbour of x one step closer to name
	next := map[string]string{name: ""}
	queue := []string{name}
	var roots []string
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		if s.isRoot(n) {
			roots = append(roots, n)
		}
		for _, d := range rev[n] {
			if _, seen := next[d]; !seen {
				next[d] = n
				queue = append(queue, d)
			}
		}
	}
	var chains [][]string
	for _, r := range roots {
		var c []string
		for x := r; x != ""; x = next[x] {
			c = append(c, x)
		}
		// c runs root..name: reverse it
		for i, j := 0, len(c)-1; i < j; i, j = i+1, j-1 {
			c[i], c[j] = c[j], c[i]
		}
		chains = append(chains, c)
	}
	sort.SliceStable(chains, func(i, j int) bool {
		if len(chains[i]) != len(chains[j]) {
			return len(chains[i]) < len(chains[j])
		}
		return chains[i][len(chains[i])-1] < chains[j][len(chains[j])-1]
	})
	return chains
}

// Leaves returns explicitly installed packages no other installed package
// depends on (sorted).
func (s *Store) Leaves() []string {
	rev := Reverse(s.DepGraph(true))
	var out []string
	for n, i := range s.State.Packages {
		if i.Explicit && len(rev[n]) == 0 {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// Orphans returns dependencies no explicitly installed package needs any
// more: what autoremove would remove.
func (s *Store) Orphans() ([]string, error) {
	plan, err := s.PlanRemove(nil, false, true)
	if err != nil {
		return nil, err
	}
	return plan.Remove, nil
}

// Closure returns name and everything it depends on in the store, using
// the dependency graph g.
func Closure(g map[string][]string, name string) map[string]bool {
	seen := map[string]bool{}
	var walk func(string)
	walk = func(n string) {
		if seen[n] {
			return
		}
		seen[n] = true
		for _, d := range g[n] {
			walk(d)
		}
	}
	walk(name)
	return seen
}
