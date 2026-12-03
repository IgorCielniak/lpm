// Package solver resolves dependency closures inside one repository index.
//
// It is a backtracking resolver: dependencies are processed breadth-first,
// each one is satisfied by the best candidate (already chosen > installed >
// newest), and on a dead end the most recent choice is revisited.
package solver

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/IgorCielniak/getod/internal/pkg"
	"github.com/IgorCielniak/getod/internal/version"
)

// Options tune resolution.
type Options struct {
	// Installed packages currently in the store (by name).
	Installed map[string]*pkg.Package
	// PreferInstalled keeps installed versions when they satisfy deps.
	PreferInstalled bool
	// MaxSteps bounds backtracking (default 200000).
	MaxSteps int
	// Ignore lists dependency names to skip (e.g. provided by the host).
	Ignore map[string]bool
}

// Result is a resolved, dependency-ordered set.
type Result struct {
	// Packages in install order (dependencies first).
	Packages []*pkg.Package
	// Reason maps package name to the package that pulled it in ("" = requested).
	Reason map[string]string
}

type item struct {
	dep pkg.Dep
	by  *pkg.Package
}

type solver struct {
	ix       *pkg.Index
	s        version.Scheme
	opt      Options
	chosen   map[string]*pkg.Package
	provided map[string][]*pkg.Package
	reason   map[string]string
	steps    int
	fail     *failure
	depth    int
}

type failure struct {
	depth int
	msg   string
}

// ErrTooComplex is returned when MaxSteps is exceeded.
var ErrTooComplex = errors.New("dependency resolution exceeded step limit")

// Resolve computes the closure of reqs over ix.
func Resolve(ix *pkg.Index, s version.Scheme, reqs []version.Constraint, opt Options) (*Result, error) {
	if opt.MaxSteps == 0 {
		opt.MaxSteps = 200000
	}
	sv := &solver{ix: ix, s: s, opt: opt, chosen: map[string]*pkg.Package{},
		provided: map[string][]*pkg.Package{}, reason: map[string]string{}}
	var q []item
	for _, r := range reqs {
		q = append(q, item{dep: pkg.Dep{r}})
	}
	ok, err := sv.solve(q)
	if err != nil {
		return nil, err
	}
	if !ok {
		if sv.fail != nil {
			return nil, errors.New(sv.fail.msg)
		}
		return nil, errors.New("unsatisfiable request")
	}
	return &Result{Packages: sv.order(), Reason: sv.reason}, nil
}

func (sv *solver) satisfiedBy(c version.Constraint, p *pkg.Package) bool {
	if p.Name == c.Name && version.Satisfied(sv.s, p.Version, c.Op, c.Version) {
		return true
	}
	if c.Op == version.Any && strings.HasPrefix(c.Name, "/") && p.ProvidesFile(c.Name) {
		return true
	}
	for _, pr := range p.Provides {
		if pr.Name != c.Name {
			continue
		}
		if c.Op == version.Any {
			return true
		}
		if pr.Version != "" && version.Satisfied(sv.s, pr.Version, c.Op, c.Version) {
			return true
		}
	}
	return false
}

func (sv *solver) satisfied(d pkg.Dep) bool {
	for _, c := range d {
		if sv.opt.Ignore[c.Name] {
			return true
		}
		if p := sv.chosen[c.Name]; p != nil && sv.satisfiedBy(c, p) {
			return true
		}
		for _, p := range sv.provided[c.Name] {
			if sv.satisfiedBy(c, p) {
				return true
			}
		}
	}
	return false
}

// candidates returns packages that can satisfy d, best first.
func (sv *solver) candidates(d pkg.Dep) []*pkg.Package {
	var out []*pkg.Package
	seen := map[*pkg.Package]bool{}
	add := func(p *pkg.Package) {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, c := range d {
		var group []*pkg.Package
		for _, p := range sv.ix.Lookup(c.Name) {
			if version.Satisfied(sv.s, p.Version, c.Op, c.Version) {
				group = append(group, p)
			}
		}
		// An installed version the repository no longer carries stays a
		// candidate (last resort), so packages dropped upstream can be kept.
		if ip := sv.opt.Installed[c.Name]; ip != nil && !hasVersion(group, ip.Version) &&
			version.Satisfied(sv.s, ip.Version, c.Op, c.Version) && !hasVersion(sv.ix.Lookup(c.Name), ip.Version) {
			group = append(group, ip)
		}
		var provs []*pkg.Package
		for _, p := range sv.ix.Providers(c.Name) {
			if sv.satisfiedBy(c, p) {
				provs = append(provs, p)
			}
		}
		for _, ip := range sv.opt.Installed {
			if ip.Name != c.Name && !hasVersion(sv.ix.Lookup(ip.Name), ip.Version) && sv.satisfiedBy(c, ip) {
				provs = append(provs, ip)
			}
		}
		// Among providers prefer: installed, then name equal to an
		// already-installed package, then shortest name (usually the
		// canonical implementation), then newest.
		sort.SliceStable(provs, func(i, j int) bool {
			ii, ij := sv.isInstalled(provs[i]), sv.isInstalled(provs[j])
			if ii != ij {
				return ii
			}
			return len(provs[i].Name) < len(provs[j].Name)
		})
		group = append(group, provs...)
		if sv.opt.PreferInstalled {
			sort.SliceStable(group, func(i, j int) bool {
				return sv.isInstalled(group[i]) && !sv.isInstalled(group[j])
			})
		}
		for _, p := range group {
			add(p)
		}
	}
	return out
}

func hasVersion(l []*pkg.Package, v string) bool {
	for _, p := range l {
		if p.Version == v {
			return true
		}
	}
	return false
}

func (sv *solver) isInstalled(p *pkg.Package) bool {
	ip := sv.opt.Installed[p.Name]
	return ip != nil && ip.Version == p.Version
}

func (sv *solver) conflictsWith(a, b *pkg.Package) bool {
	for _, c := range a.Conflicts {
		if c.Name == a.Name {
			continue
		}
		if sv.satisfiedBy(c, b) && b.Name != a.Name {
			// "Conflicts: foo" where a itself provides foo is a self-replace idiom.
			return true
		}
	}
	return false
}

func (sv *solver) blocked(p *pkg.Package) string {
	if q := sv.chosen[p.Name]; q != nil && q != p {
		return fmt.Sprintf("%s %s already selected", q.Name, q.Version)
	}
	for _, q := range sv.chosen {
		if q == p {
			continue
		}
		if sv.conflictsWith(p, q) || sv.conflictsWith(q, p) {
			return fmt.Sprintf("conflicts with %s %s", q.Name, q.Version)
		}
	}
	return ""
}

func (sv *solver) add(p *pkg.Package, by *pkg.Package) {
	sv.chosen[p.Name] = p
	for _, k := range p.ProvideKeys() {
		sv.provided[k] = append(sv.provided[k], p)
	}
	if by != nil {
		sv.reason[p.Name] = by.Name
	} else {
		sv.reason[p.Name] = ""
	}
}

func (sv *solver) remove(p *pkg.Package) {
	delete(sv.chosen, p.Name)
	delete(sv.reason, p.Name)
	for _, k := range p.ProvideKeys() {
		l := sv.provided[k]
		for i, x := range l {
			if x == p {
				l = append(l[:i], l[i+1:]...)
				break
			}
		}
		if len(l) == 0 {
			delete(sv.provided, k)
		} else {
			sv.provided[k] = l
		}
	}
}

func (sv *solver) noteFailure(it item, why string) {
	by := "requested"
	if it.by != nil {
		by = "required by " + it.by.Name + " " + it.by.Version
	}
	msg := fmt.Sprintf("cannot satisfy %q (%s): %s", it.dep.String(), by, why)
	if sv.fail == nil || sv.depth >= sv.fail.depth {
		sv.fail = &failure{depth: sv.depth, msg: msg}
	}
}

func (sv *solver) solve(q []item) (bool, error) {
	for len(q) > 0 {
		it := q[0]
		q = q[1:]
		if sv.satisfied(it.dep) {
			continue
		}
		sv.steps++
		if sv.steps > sv.opt.MaxSteps {
			return false, ErrTooComplex
		}
		cands := sv.candidates(it.dep)
		if len(cands) == 0 {
			sv.noteFailure(it, "no package provides it")
			return false, nil
		}
		var reasons []string
		for _, c := range cands {
			if why := sv.blocked(c); why != "" {
				reasons = append(reasons, c.Name+" "+c.Version+": "+why)
				continue
			}
			sv.add(c, it.by)
			nq := make([]item, 0, len(q)+len(c.Depends))
			nq = append(nq, q...)
			for _, d := range c.Depends {
				nq = append(nq, item{dep: d, by: c})
			}
			sv.depth++
			ok, err := sv.solve(nq)
			sv.depth--
			if err != nil {
				return false, err
			}
			if ok {
				return true, nil
			}
			sv.remove(c)
		}
		if len(reasons) > 0 {
			sv.noteFailure(it, strings.Join(reasons, "; "))
		} else if sv.fail == nil {
			sv.noteFailure(it, "all candidates have unsatisfiable dependencies")
		}
		return false, nil
	}
	return true, nil
}

// order returns chosen packages with dependencies before dependents.
func (sv *solver) order() []*pkg.Package {
	names := make([]string, 0, len(sv.chosen))
	for n := range sv.chosen {
		names = append(names, n)
	}
	sort.Strings(names)
	state := map[string]int{}
	var out []*pkg.Package
	var visit func(n string)
	visit = func(n string) {
		if state[n] != 0 {
			return
		}
		state[n] = 1
		p := sv.chosen[n]
		for _, d := range p.Depends {
			for _, c := range d {
				if q := sv.chosen[c.Name]; q != nil && sv.satisfiedBy(c, q) {
					visit(q.Name)
					break
				}
				found := false
				for _, q := range sv.provided[c.Name] {
					if sv.satisfiedBy(c, q) {
						visit(q.Name)
						found = true
						break
					}
				}
				if found {
					break
				}
			}
		}
		state[n] = 2
		out = append(out, p)
	}
	for _, n := range names {
		visit(n)
	}
	return out
}

// ReverseDeps returns installed packages (other than those in removing)
// that would have an unsatisfied dependency if removing were removed.
func ReverseDeps(s version.Scheme, installed map[string]*pkg.Package, removing map[string]bool) map[string][]string {
	remaining := map[string]*pkg.Package{}
	for n, p := range installed {
		if !removing[n] {
			remaining[n] = p
		}
	}
	sv := &solver{s: s, chosen: remaining, provided: map[string][]*pkg.Package{}}
	for _, p := range remaining {
		for _, k := range p.ProvideKeys() {
			sv.provided[k] = append(sv.provided[k], p)
		}
	}
	broken := map[string][]string{}
	for n, p := range remaining {
		for _, d := range p.Depends {
			if !sv.satisfied(d) {
				// only report if a package being removed was satisfying it
				for _, c := range d {
					for rn := range removing {
						if rp := installed[rn]; rp != nil && sv.satisfiedBy(c, rp) {
							broken[rn] = append(broken[rn], n)
						}
					}
				}
			}
		}
	}
	return broken
}

// Reachable returns the names reachable from roots via dependencies within
// installed (used for autoremove).
func Reachable(s version.Scheme, installed map[string]*pkg.Package, roots []string) map[string]bool {
	sv := &solver{s: s, chosen: installed, provided: map[string][]*pkg.Package{}}
	for _, p := range installed {
		for _, k := range p.ProvideKeys() {
			sv.provided[k] = append(sv.provided[k], p)
		}
	}
	seen := map[string]bool{}
	var walk func(n string)
	walk = func(n string) {
		p := installed[n]
		if p == nil || seen[n] {
			return
		}
		seen[n] = true
		for _, d := range p.Depends {
			for _, c := range d {
				if q := installed[c.Name]; q != nil && sv.satisfiedBy(c, q) {
					walk(q.Name)
					break
				}
				hit := false
				for _, q := range sv.provided[c.Name] {
					if sv.satisfiedBy(c, q) {
						walk(q.Name)
						hit = true
						break
					}
				}
				if hit {
					break
				}
			}
		}
	}
	for _, r := range roots {
		walk(r)
	}
	return seen
}
