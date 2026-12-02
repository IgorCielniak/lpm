package pkg

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/IgorCielniak/lpm/internal/version"
)

func TestLixRoundTrip(t *testing.T) {
	ix := &Index{Source: "s", Backend: "deb", Flavor: "debian", Arch: "amd64", Updated: time.Unix(1700000000, 0)}
	ix.Packages = []*Package{
		{Name: "jq", Version: "1.6-1", Description: "old", Depends: []Dep{{{Name: "libc6", Op: version.GE, Version: "2.3"}}}},
		{Name: "jq", Version: "1.7-1", Description: "new json", Filename: "pool/jq.deb", Checksum: "sha256:ab", Size: 42,
			Depends:  []Dep{{{Name: "libjq1", Op: version.EQ, Version: "1.7-1"}}, {{Name: "a"}, {Name: "b", Arch: "any"}}},
			Provides: []version.Constraint{{Name: "json-tool", Op: version.EQ, Version: "1"}}, Groups: []string{"g"},
			Files: []string{"/usr/bin/jq"}, Essential: true, MultiArch: "foreign", Signature: "sig"},
		{Name: "base-files", Version: "13", Essential: true},
		{Name: "libjq1", Version: "1.7-1", Conflicts: []version.Constraint{{Name: "x", Op: version.LT, Version: "2"}}},
	}
	path := filepath.Join(t.TempDir(), "s.lix")
	if err := WriteLix(ix, path); err != nil {
		t.Fatal(err)
	}
	lx, err := OpenLix(path)
	if err != nil {
		t.Fatal(err)
	}
	if lx.Source != "s" || lx.Backend != "deb" || lx.Arch != "amd64" || !lx.Updated.Equal(ix.Updated) || lx.Len() != 4 {
		t.Fatalf("header %+v", lx)
	}
	l := lx.Lookup("jq")
	if len(l) != 2 || l[0].Version != "1.7-1" || l[1].Version != "1.6-1" {
		t.Fatalf("lookup %v", l)
	}
	if !reflect.DeepEqual(*l[0], *ix.Packages[1]) {
		t.Fatalf("record mismatch:\n%+v\n%+v", *l[0], *ix.Packages[1])
	}
	if lx.Lookup("jq")[0] != l[0] {
		t.Fatal("decoded records must keep pointer identity")
	}
	if p := lx.Providers("json-tool"); len(p) != 1 || p[0] != l[0] {
		t.Fatalf("providers %v", p)
	}
	if p := lx.Providers("/usr/bin/jq"); len(p) != 1 {
		t.Fatalf("file provides %v", p)
	}
	if lx.Lookup("nope") != nil || lx.Providers("nope") != nil || lx.HasName("nope") || !lx.HasName("libjq1") {
		t.Fatal("misses")
	}
	var ess []string
	for _, p := range lx.Essentials() {
		ess = append(ess, p.Name)
	}
	if !reflect.DeepEqual(ess, []string{"base-files", "jq"}) {
		t.Fatalf("essentials %v", ess)
	}
	var names []string
	lx.EachName(func(n, v, d string) bool { names = append(names, n+"="+v+":"+d); return true })
	if !reflect.DeepEqual(names, []string{"base-files=13:", "jq=1.7-1:new json", "libjq1=1.7-1:"}) {
		t.Fatalf("names %v", names)
	}
	if len(lx.All()) != 4 {
		t.Fatal("All")
	}
}
