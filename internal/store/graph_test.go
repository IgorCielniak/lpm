package store

import (
	"fmt"
	"strings"
	"testing"

	"github.com/IgorCielniak/getod/internal/config"
	"github.com/IgorCielniak/getod/internal/pkg"
	"github.com/IgorCielniak/getod/internal/version"
)

// memStore builds an in-memory store: "name deps" entries, explicit names
// prefixed with "!", base packages with "^".
func memStore(entries ...string) *Store {
	st := &Store{Src: &config.Source{Name: "t"}, Scheme: version.Dpkg{},
		State: &State{Packages: map[string]*Installed{}}}
	for _, e := range entries {
		name, deps, _ := strings.Cut(e, " ")
		i := &Installed{}
		switch name[0] {
		case '!':
			name, i.Explicit = name[1:], true
		case '^':
			name, i.Base = name[1:], true
		}
		p := &pkg.Package{Name: name, Version: "1", Depends: pkg.ParseDepList(deps)}
		if n, prov, ok := strings.Cut(name, "="); ok { // "name=provided" provides a virtual name
			p.Name, p.Provides = n, pkg.ParseAtomList(prov)
			name = n
		}
		i.Pkg = p
		st.State.Packages[name] = i
	}
	return st
}

func TestWhyChains(t *testing.T) {
	st := memStore(
		"!app lib, tool",
		"!other lib",
		"tool lib",
		"lib libc",
		"libc",
		"^base libc",
		"stray",
		"onig=so:libonig.so.5 libc",
		"!jq so:libonig.so.5",
	)
	got := fmt.Sprint(st.WhyChains("lib"))
	if got != "[[lib app] [lib other]]" {
		t.Errorf("why lib = %s", got)
	}
	got = fmt.Sprint(st.WhyChains("libc"))
	if got != "[[libc base] [libc lib app] [libc onig jq] [libc lib other]]" {
		t.Errorf("why libc = %s", got)
	}
	if got := fmt.Sprint(st.WhyChains("app")); got != "[[app]]" {
		t.Errorf("why app = %s", got)
	}
	if got := st.WhyChains("stray"); len(got) != 0 {
		t.Errorf("why stray = %v", got)
	}
	if got := st.WhyChains("missing"); got != nil {
		t.Errorf("why missing = %v", got)
	}
}

func TestLeavesOrphansClosure(t *testing.T) {
	st := memStore(
		"!app lib",
		"!lib",
		"!top app",
		"dep",
		"used libc",
		"libc",
		"!user used",
	)
	if got := fmt.Sprint(st.Leaves()); got != "[top user]" {
		t.Errorf("leaves = %s", got)
	}
	orph, err := st.Orphans()
	if err != nil || fmt.Sprint(orph) != "[dep]" {
		t.Errorf("orphans = %v, %v", orph, err)
	}
	g := st.DepGraph(false)
	if c := Closure(g, "top"); len(c) != 3 || !c["lib"] || c["dep"] {
		t.Errorf("closure = %v", c)
	}
	rev := Reverse(g)
	if fmt.Sprint(rev["lib"]) != "[app]" || fmt.Sprint(rev["libc"]) != "[used]" {
		t.Errorf("reverse = %v", rev)
	}
}
