package solver

import (
	"fmt"
	"testing"

	"github.com/IgorCielniak/getod/internal/pkg"
	"github.com/IgorCielniak/getod/internal/version"
)

func installedSet(specs ...string) map[string]*pkg.Package {
	m := map[string]*pkg.Package{}
	for _, s := range specs {
		p := mk(s)
		m[p.Name] = p
	}
	return m
}

func TestDepEdges(t *testing.T) {
	inst := installedSet(
		"app 1;libfoo (>= 2), mta | sendmail, self",
		"libfoo 2",
		"exim 1;;mta",
		"postfix 1;;mta",
		"sendmail 1",
		"self 1;app",
	)
	got := DepEdges(version.Dpkg{}, inst, false)
	// mta resolves to one provider (exim sorts first); a cycle is kept
	if fmt.Sprint(got["app"]) != "[exim libfoo self]" {
		t.Errorf("resolved edges of app = %v", got["app"])
	}
	if fmt.Sprint(got["self"]) != "[app]" || len(got["libfoo"]) != 0 {
		t.Errorf("edges: %v", got)
	}
	all := DepEdges(version.Dpkg{}, inst, true)
	if fmt.Sprint(all["app"]) != "[exim libfoo postfix self sendmail]" {
		t.Errorf("all edges of app = %v", all["app"])
	}
	// an unsatisfied version constraint is no edge
	inst["libfoo"].Version = "1"
	if e := DepEdges(version.Dpkg{}, inst, true)["app"]; fmt.Sprint(e) != "[exim postfix self sendmail]" {
		t.Errorf("versioned dependency on too old libfoo: %v", e)
	}
	if u := Unresolved(version.Dpkg{}, inst, inst["app"]); len(u) != 1 || u[0].String() != "libfoo>=2" {
		t.Errorf("unresolved = %v", u)
	}
}

func TestCandidatesAndSatisfies(t *testing.T) {
	ix := index("a 1", "a 2", "b 1;;a", "c 1;;virt")
	c := Candidates(ix, version.Dpkg{}, pkg.ParseDepList("a")[0])
	if len(c) != 3 || c[0].Version != "2" || c[2].Name != "b" {
		t.Errorf("candidates: %v", c)
	}
	if c := Candidates(ix, version.Dpkg{}, pkg.ParseDepList("virt")[0]); len(c) != 1 || c[0].Name != "c" {
		t.Errorf("virtual candidates: %v", c)
	}
	if !Satisfies(version.Dpkg{}, version.ParseAtom("a>=2"), ix.Newest("a")) ||
		Satisfies(version.Dpkg{}, version.ParseAtom("a>=3"), ix.Newest("a")) {
		t.Error("Satisfies version check")
	}
}
