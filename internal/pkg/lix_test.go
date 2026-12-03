package pkg

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/IgorCielniak/getod/internal/version"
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

func TestEachMatch(t *testing.T) {
	ix := &Index{Source: "s", Backend: "apk"}
	ix.Packages = []*Package{
		{Name: "ripgrep", Version: "14", Description: "Recursively searches directories"},
		{Name: "ripgrep", Version: "13", Description: "old description with GREP"},
		{Name: "grep", Version: "3", Description: "GNU grep"},
		{Name: "jq", Version: "1.7", Description: "Command-line JSON processor"},
		{Name: "RipStop", Version: "1", Description: "multi\nline\x00desc"},
	}
	path := filepath.Join(t.TempDir(), "s.lix")
	if err := WriteLix(ix, path); err != nil {
		t.Fatal(err)
	}
	lx, err := OpenLix(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []*Index{lx, ix} { // lazy and in-memory paths
		got := func(q string) []string {
			var out []string
			x.EachMatch(q, func(n, v, d string) bool { out = append(out, n+"="+v); return true })
			return out
		}
		check := func(q string, want ...string) {
			t.Helper()
			g := got(q)
			if !reflect.DeepEqual(g, want) && !(len(g) == 0 && len(want) == 0) {
				t.Fatalf("%v: EachMatch(%q) = %v, want %v", x.view != nil, q, g, want)
			}
		}
		check("rip", "RipStop=1", "ripgrep=14")
		check("grep", "grep=3", "ripgrep=14")
		check("json", "jq=1.7")
		check("recursively", "ripgrep=14")
		check("line line") // newline is not a space match across entries... separators become spaces
		check("zzz")
		check("p\x00g")
	}
}

// An index written by the previous format version (no search section) must
// still open, and search must fall back to scanning entries.
func TestLixReadsVersion3(t *testing.T) {
	ix := &Index{Source: "s", Backend: "apk", Packages: []*Package{{Name: "ripgrep", Version: "1", Description: "Fast GREP"}}}
	path := filepath.Join(t.TempDir(), "s.lix")
	if err := WriteLix(ix, path); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	lx, _ := OpenLix(path)
	cut := len(data) - len(lx.view.search) - len(lx.view.searchOff)
	v3 := append([]byte(nil), data[:cut]...)
	v3[5] = 3
	os.WriteFile(path, v3, 0o644)
	old, err := OpenLix(path)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	old.EachMatch("grep", func(string, string, string) bool { n++; return true })
	if n != 1 || old.view.search != nil || !old.OldFormat() || lx.OldFormat() {
		t.Fatalf("v3 fallback: %d matches", n)
	}
	v3[5] = 9 // from the future
	os.WriteFile(path, v3, 0o644)
	if _, err := OpenLix(path); err == nil {
		t.Fatal("unknown future version must be rejected")
	}
}

func TestIndexAnchored(t *testing.T) {
	for _, s := range []string{"", "a", "ripgrep", "xxripgrepxx", "ripgreripgrep", "gggg", "zripgre", "pqz pqzz"} {
		for _, q := range []string{"a", "ripgrep", "rip", "grep", "gg", "z", "pqzz", "qz"} {
			if got, want := indexAnchored(s, q, rarestByte(q)), strings.Index(s, q); got != want {
				t.Errorf("indexAnchored(%q, %q) = %d, want %d", s, q, got, want)
			}
		}
	}
}

func TestEachPrefix(t *testing.T) {
	ix := &Index{}
	for _, n := range []string{"rip", "ripgrep", "ripgrep-all", "rpm", "abc", "ri"} {
		ix.Packages = append(ix.Packages, &Package{Name: n, Version: "1"})
	}
	path := filepath.Join(t.TempDir(), "x.lix")
	if err := WriteLix(ix, path); err != nil {
		t.Fatal(err)
	}
	lx, err := OpenLix(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []*Index{ix, lx} {
		var got []string
		c.EachPrefix("rip", func(n string) bool { got = append(got, n); return true })
		if strings.Join(got, ",") != "rip,ripgrep,ripgrep-all" {
			t.Fatalf("got %v", got)
		}
		got = nil
		c.EachPrefix("rip", func(n string) bool { got = append(got, n); return len(got) < 2 })
		if len(got) != 2 {
			t.Fatalf("early stop: %v", got)
		}
		got = nil
		c.EachPrefix("zz", func(n string) bool { got = append(got, n); return true })
		if got != nil {
			t.Fatalf("zz: %v", got)
		}
	}
}
