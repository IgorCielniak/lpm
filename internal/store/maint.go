package store

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"

	"github.com/IgorCielniak/lpm/internal/backend"
	"github.com/IgorCielniak/lpm/internal/pkg"
)

// GenerationPath is the snapshot file of generation n.
func (s *Store) GenerationPath(n int) string {
	return filepath.Join(s.Dir, "generations", strconv.Itoa(n)+".json")
}

// PrunableGenerations returns the saved generations beyond the newest keep
// (the current generation is always kept).
func (s *Store) PrunableGenerations(keep int) []int {
	gens := s.Generations() // ascending
	if keep < 1 {
		keep = 1
	}
	var out []int
	for i, g := range gens {
		if i >= len(gens)-keep || g == s.State.Generation {
			continue
		}
		out = append(out, g)
	}
	return out
}

// CacheRefs adds to refs the package cache files the store needs: those of
// its current packages and of every saved generation not in skip (rollback
// and undo re-extract from the cache).
func (s *Store) CacheRefs(refs map[string]bool, skip map[int]bool) {
	add := func(p *pkg.Package) {
		if p != nil && p.Filename != "" {
			refs[backend.CacheFile(s.Env.Paths, s.Src.Name, p)] = true
		}
	}
	for _, i := range s.State.Packages {
		add(i.Pkg)
	}
	for _, g := range s.Generations() {
		if skip[g] {
			continue
		}
		st, err := s.LoadGeneration(g)
		if err != nil {
			continue
		}
		for _, i := range st.Packages {
			add(i.Pkg)
		}
	}
}

// PlanReinstall re-extracts the named packages at their installed versions
// (downloading them again when no longer cached).
func (s *Store) PlanReinstall(names []string) (*Plan, error) {
	plan := &Plan{Explicit: map[string]bool{}, Base: map[string]bool{}}
	var pkgs []*pkg.Package
	for _, n := range names {
		i := s.State.Packages[n]
		if i == nil {
			return nil, fmt.Errorf("%s is not installed in %s", n, s.Src.Name)
		}
		if i.IsBuilt() {
			return nil, fmt.Errorf("%s was built from source; rebuild it with `lpm build %s`", n, n)
		}
		pkgs = append(pkgs, i.Pkg)
		plan.Explicit[n] = i.Explicit
		plan.Base[n] = i.Base
	}
	sort.Slice(pkgs, func(i, j int) bool { return pkgs[i].Name < pkgs[j].Name })
	plan.Install = orderPackages(s.Scheme, s.Src.Backend, s.State.Packages, pkgs)
	return plan, nil
}

// SetExplicit marks installed packages as explicitly requested (or as
// dependencies) and saves the state. It returns the names that changed.
func (s *Store) SetExplicit(names []string, explicit bool) ([]string, error) {
	var changed []string
	for _, n := range names {
		i := s.State.Packages[n]
		if i == nil {
			return nil, fmt.Errorf("%s is not installed in %s", n, s.Src.Name)
		}
		if i.Explicit != explicit {
			i.Explicit = explicit
			changed = append(changed, n)
		}
	}
	if len(changed) == 0 {
		return nil, nil
	}
	return changed, s.Save()
}

// RemoveGeneration deletes a saved snapshot (never the current one).
func (s *Store) RemoveGeneration(n int) error {
	if n == s.State.Generation {
		return fmt.Errorf("generation %d is current", n)
	}
	if err := s.removeGenerationTree(n); err != nil {
		return err
	}
	return os.Remove(s.GenerationPath(n))
}
