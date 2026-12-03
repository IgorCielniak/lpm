package aur

import (
	"context"
	"encoding/json"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/IgorCielniak/getod/internal/version"
)

// fakeAUR answers info and provides searches from a fixed package set.
func fakeAUR(pkgs ...Package) *Client {
	by := map[string]Package{}
	for _, p := range pkgs {
		by[p.Name] = p
	}
	return &Client{Get: func(_ context.Context, u string) ([]byte, error) {
		pu, _ := url.Parse(u)
		var res []Package
		switch {
		case strings.HasSuffix(pu.Path, "/info"):
			for _, n := range pu.Query()["arg[]"] {
				if p, ok := by[n]; ok {
					res = append(res, p)
				}
			}
		case strings.Contains(pu.Path, "/search/"):
			q := pu.Path[strings.LastIndex(pu.Path, "/")+1:]
			for _, p := range pkgs {
				if pu.Query().Get("by") == "provides" && providesName(&p, q) {
					res = append(res, p)
				}
			}
		}
		return json.Marshal(rpcReply{Type: "multiinfo", ResultCount: len(res), Results: res})
	}}
}

func TestResolveOrdersAURDependencies(t *testing.T) {
	c := fakeAUR(
		Package{Name: "app", PackageBase: "app", Version: "1", Depends: []string{"libfoo>=2", "glibc"}, MakeDepends: []string{"cmake"}},
		Package{Name: "libfoo", PackageBase: "foo", Version: "2", Depends: []string{"virt-bar"}},
		Package{Name: "libfoo-docs", PackageBase: "foo", Version: "2"},
		Package{Name: "bar-impl", PackageBase: "bar", Version: "1", Provides: []string{"virt-bar=1"}},
	)
	repo := func(c version.Constraint) bool { return c.Name == "glibc" || c.Name == "cmake" }
	plan, err := c.Resolve(context.Background(), []string{"app"}, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, base := range plan.Build {
		order = append(order, base[0].PackageBase)
	}
	if !reflect.DeepEqual(order, []string{"bar", "foo", "app"}) {
		t.Fatalf("build order %v", order)
	}
	if !reflect.DeepEqual(plan.RepoDeps, []string{"cmake", "glibc"}) {
		t.Fatalf("repo deps %v", plan.RepoDeps)
	}
	if !plan.Explicit["app"] || plan.Explicit["libfoo"] {
		t.Fatalf("explicit %v", plan.Explicit)
	}
}

func TestResolveMissing(t *testing.T) {
	c := fakeAUR(Package{Name: "app", PackageBase: "app", Version: "1", Depends: []string{"nowhere"}})
	plan, err := c.Resolve(context.Background(), []string{"app"}, func(version.Constraint) bool { return false }, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Missing) != 1 || !strings.HasPrefix(plan.Missing[0], "nowhere") {
		t.Fatalf("missing %v", plan.Missing)
	}
	if _, err := c.Resolve(context.Background(), []string{"ghost"}, nil, false); err == nil {
		t.Fatal("a target missing from the AUR must be an error")
	}
}

func TestResolveCycle(t *testing.T) {
	c := fakeAUR(
		Package{Name: "a", PackageBase: "a", Version: "1", Depends: []string{"b"}},
		Package{Name: "b", PackageBase: "b", Version: "1", MakeDepends: []string{"a"}},
	)
	if _, err := c.Resolve(context.Background(), []string{"a"}, func(version.Constraint) bool { return false }, false); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("want a cycle error, got %v", err)
	}
}
