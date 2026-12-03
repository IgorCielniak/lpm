package solver

import (
	"strings"
	"testing"

	"github.com/IgorCielniak/getod/internal/pkg"
	"github.com/IgorCielniak/getod/internal/version"
)

// mk builds a package: "name ver; dep1, dep2; prov1; conf1".
func mk(spec string) *pkg.Package {
	parts := strings.Split(spec, ";")
	nv := strings.Fields(parts[0])
	p := &pkg.Package{Name: nv[0], Version: nv[1]}
	if len(parts) > 1 {
		p.Depends = pkg.ParseDepList(parts[1])
	}
	if len(parts) > 2 {
		p.Provides = pkg.ParseAtomList(parts[2])
	}
	if len(parts) > 3 {
		p.Conflicts = pkg.ParseAtomList(parts[3])
	}
	return p
}

func index(specs ...string) *pkg.Index {
	ix := &pkg.Index{Backend: "deb"}
	for _, s := range specs {
		ix.Packages = append(ix.Packages, mk(s))
	}
	ix.Build()
	return ix
}

func names(r *Result) string {
	var n []string
	for _, p := range r.Packages {
		n = append(n, p.Name+"="+p.Version)
	}
	return strings.Join(n, " ")
}

func resolve(t *testing.T, ix *pkg.Index, reqs ...string) (*Result, error) {
	t.Helper()
	var cs []version.Constraint
	for _, r := range reqs {
		cs = append(cs, version.ParseAtom(r))
	}
	return Resolve(ix, version.Dpkg{}, cs, Options{})
}

func TestDiamond(t *testing.T) {
	ix := index("app 1;liba, libb", "liba 1;libc (>= 2)", "libb 1;libc", "libc 1", "libc 2", "libc 3")
	r, err := resolve(t, ix, "app")
	if err != nil {
		t.Fatal(err)
	}
	if got := names(r); got != "libc=3 liba=1 libb=1 app=1" {
		t.Fatalf("got %s", got)
	}
}

func TestBacktrackVersion(t *testing.T) {
	// newest libc conflicts with app's other dep -> must pick libc 2
	ix := index("app 1;libc, old", "old 1;libc (<< 3)", "libc 2", "libc 3")
	r, err := resolve(t, ix, "app")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(names(r), "libc=2") {
		t.Fatalf("got %s", names(r))
	}
}

func TestAlternativesAndVirtual(t *testing.T) {
	ix := index("app 1;mail-transport-agent", "postfix 3;;mail-transport-agent", "exim 4;;mail-transport-agent",
		"web 1;nonexistent | curl", "curl 8")
	r, err := resolve(t, ix, "app", "web")
	if err != nil {
		t.Fatal(err)
	}
	got := names(r)
	if !strings.Contains(got, "exim=4") && !strings.Contains(got, "postfix=3") {
		t.Fatalf("virtual not resolved: %s", got)
	}
	if !strings.Contains(got, "curl=8") {
		t.Fatalf("alternative not resolved: %s", got)
	}
}

func TestConflict(t *testing.T) {
	ix := index("a 1;x", "b 1;y", "x 1;;;y", "y 1")
	if _, err := resolve(t, ix, "a", "b"); err == nil {
		t.Fatal("expected conflict error")
	} else if !strings.Contains(err.Error(), "conflict") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestConflictAvoidedByAlternative(t *testing.T) {
	ix := index("a 1;x | z", "b 1;y", "x 1;;;y", "y 1", "z 1")
	r, err := resolve(t, ix, "a", "b")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(names(r), "z=1") {
		t.Fatalf("got %s", names(r))
	}
}

func TestCycle(t *testing.T) {
	ix := index("a 1;b", "b 1;a")
	r, err := resolve(t, ix, "a")
	if err != nil || len(r.Packages) != 2 {
		t.Fatalf("%v %v", r, err)
	}
}

func TestMissing(t *testing.T) {
	ix := index("a 1;nope")
	_, err := resolve(t, ix, "a")
	if err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("got %v", err)
	}
}

func TestVersionedProvides(t *testing.T) {
	ix := index("app 1;libfoo (>= 2)", "foo-impl 1;;libfoo (= 2.5)", "old-impl 1;;libfoo")
	r, err := resolve(t, ix, "app")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(names(r), "foo-impl") || strings.Contains(names(r), "old-impl") {
		t.Fatalf("got %s", names(r))
	}
}

func TestPreferInstalled(t *testing.T) {
	ix := index("app 1;lib", "lib 1", "lib 2")
	inst := map[string]*pkg.Package{"lib": ix.Lookup("lib")[1]}
	r, err := Resolve(ix, version.Dpkg{}, []version.Constraint{{Name: "app"}}, Options{Installed: inst, PreferInstalled: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(names(r), "lib=1") {
		t.Fatalf("got %s", names(r))
	}
}

func TestReverseAndReachable(t *testing.T) {
	ix := index("app 1;lib", "lib 1", "orphan 1")
	inst := map[string]*pkg.Package{}
	for _, p := range ix.Packages {
		inst[p.Name] = p
	}
	br := ReverseDeps(version.Dpkg{}, inst, map[string]bool{"lib": true})
	if len(br["lib"]) != 1 || br["lib"][0] != "app" {
		t.Fatalf("reverse deps: %v", br)
	}
	reach := Reachable(version.Dpkg{}, inst, []string{"app"})
	if !reach["lib"] || reach["orphan"] {
		t.Fatalf("reachable: %v", reach)
	}
}

func TestInstalledConflictDetected(t *testing.T) {
	// y (installed) needs lib << 2; x needs lib >= 2 -> must fail, not break y
	ix := index("x 1;lib (>= 2)", "y 1;lib (<< 2)", "lib 1", "lib 2")
	inst := map[string]*pkg.Package{"y": ix.Lookup("y")[0], "lib": ix.Lookup("lib")[1]}
	_, err := Resolve(ix, version.Dpkg{}, []version.Constraint{{Name: "x"}, {Name: "y"}},
		Options{Installed: inst, PreferInstalled: true})
	if err == nil {
		t.Fatal("expected a conflict between x and the installed y")
	}
}

func TestVanishedInstalledPackageKept(t *testing.T) {
	ix := index("app 2;lib", "lib 1")
	gone := mk("oldtool 1;lib")
	inst := map[string]*pkg.Package{"oldtool": gone, "lib": ix.Lookup("lib")[0]}
	r, err := Resolve(ix, version.Dpkg{}, []version.Constraint{{Name: "app"}, {Name: "oldtool"}},
		Options{Installed: inst})
	if err != nil {
		t.Fatalf("installed package missing from the repo must be kept: %v", err)
	}
	if !strings.Contains(names(r), "oldtool=1") {
		t.Fatalf("got %s", names(r))
	}
}
