package cli

import (
	"reflect"
	"testing"

	"github.com/IgorCielniak/getod/internal/pkg"
	"github.com/IgorCielniak/getod/internal/store"
)

func TestOSADistance(t *testing.T) {
	var row []int
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"htop", "htop", 0},
		{"htpo", "htop", 1}, // transposition
		{"neovm", "neovim", 1},
		{"pyhton3", "python3", 1},
		{"firefx", "firefox", 1},
		{"git", "Git", 0}, // case-insensitive
		{"abc", "xyz", 3},
	} {
		if got := osaDistance(c.a, c.b, 9, &row); got != c.want {
			t.Errorf("osaDistance(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
	// early exit reports limit+1
	if got := osaDistance("aaaaaaa", "bbbbbbb", 2, &row); got != 3 {
		t.Errorf("bounded distance = %d", got)
	}
}

func eachOf(names ...string) func(func(name, version, desc string) bool) {
	return func(fn func(string, string, string) bool) {
		for _, n := range names {
			if !fn(n, "1", "") {
				return
			}
		}
	}
}

func TestSuggestNames(t *testing.T) {
	each := eachOf("bash", "fish", "htop", "neovide", "neovim", "neomutt", "nvim-qt", "python3", "python3-pip", "vim", "zsh")
	if got := suggestNames("neovm", each, 3); !reflect.DeepEqual(got, []string{"neovim"}) {
		t.Errorf("neovm: %v", got)
	}
	if got := suggestNames("bsh", each, 3); !reflect.DeepEqual(got, []string{"bash", "zsh"}) {
		t.Errorf("bsh: %v", got)
	}
	if got := suggestNames("neovid", each, 1); !reflect.DeepEqual(got, []string{"neovide"}) {
		t.Errorf("neovid: %v", got)
	}
	if got := suggestNames("htpo", each, 3); !reflect.DeepEqual(got, []string{"htop"}) {
		t.Errorf("htpo: %v", got)
	}
	if got := suggestNames("pyhton3", each, 1); !reflect.DeepEqual(got, []string{"python3"}) {
		t.Errorf("pyhton3: %v", got)
	}
	if got := suggestNames("qqqqqqqq", each, 3); len(got) != 0 {
		t.Errorf("no match expected: %v", got)
	}
	if got := formatSuggestions([]string{"a", "b", "c"}); got != "; did you mean a, b or c?" {
		t.Errorf("format: %q", got)
	}
	if got := formatSuggestions([]string{"a"}); got != "; did you mean a?" {
		t.Errorf("format: %q", got)
	}
}

func BenchmarkSuggestNames(b *testing.B) {
	// 60k pseudo-random names of realistic lengths (a Debian-sized index)
	names := make([]string, 0, 60000)
	x := uint32(1)
	for i := 0; i < 60000; i++ {
		n := make([]byte, 4+i%14)
		for j := range n {
			x = x*1664525 + 1013904223
			n[j] = "abcdefghijklmnopqrstuvwxyz-0123456789"[x>>24%37]
		}
		names = append(names, string(n))
	}
	each := eachOf(names...)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		suggestNames("libreofice-writer", each, 3)
	}
}

func TestSizeDelta(t *testing.T) {
	st := &store.Store{State: &store.State{Packages: map[string]*store.Installed{
		"a": {Pkg: &pkg.Package{Name: "a", Version: "1", InstalledSize: 1000}},
		"b": {Pkg: &pkg.Package{Name: "b", Version: "1", InstalledSize: 300}},
	}}}
	plan := &store.Plan{
		Install: []*pkg.Package{
			{Name: "a", Version: "2", InstalledSize: 1500}, // upgrade: +500
			{Name: "c", Version: "1", InstalledSize: 200},  // new: +200
		},
		Remove: []string{"b"}, // -300
	}
	if got := sizeDelta(st, plan); got != 400 {
		t.Fatalf("sizeDelta = %d, want 400", got)
	}
	if got := signedSize(-2048); got != "-2.0 KiB" {
		t.Errorf("signedSize = %q", got)
	}
	if diskNote(0) != "" {
		t.Error("no note for no change")
	}
}

func TestAddLocalOverlay(t *testing.T) {
	ix := &pkg.Index{Backend: "apk", Packages: []*pkg.Package{
		{Name: "foo", Version: "1.0-r0"}, {Name: "bar", Version: "1.0-r0"},
	}}
	ix.Build()
	local := &pkg.Package{Name: "foo", Version: "0.9-r0", Provides: nil}
	local.Provides = append(local.Provides, ix.Packages[1].Provides...)
	ix.AddLocal(local)
	if l := ix.Lookup("foo"); len(l) != 2 || l[0] != local {
		t.Fatalf("lookup: %v", l)
	}
	if ix.Newest("bar") == nil {
		t.Fatal("other names unaffected")
	}
}

func TestIsLocalFile(t *testing.T) {
	if isLocalFile("htop") || isLocalFile("alpine:htop") || isLocalFile("./does-not-exist.deb") {
		t.Fatal("package names are not files")
	}
	if !isLocalFile("./workflows_test.go") {
		t.Fatal("an existing path is a file")
	}
}

func TestXKeepIsASwitch(t *testing.T) {
	valueFlags["keep"] = true // as `getod gc --keep N` registers it
	x := findCommand("x")
	fl, err := parseFlags([]string{"--keep", "jq", "--version"}, x.stop, x.switches...)
	if err != nil {
		t.Fatal(err)
	}
	if !fl.Bool("keep") || !reflect.DeepEqual(fl.Pos, []string{"jq"}) || !reflect.DeepEqual(fl.Trailing, []string{"--version"}) {
		t.Fatalf("parsed %+v", fl)
	}
	gc := findCommand("gc")
	fl, err = parseFlags([]string{"--keep", "3"}, gc.stop, gc.switches...)
	if err != nil || fl.Value("keep") != "3" {
		t.Fatalf("gc --keep 3: %+v %v", fl, err)
	}
}

func TestCommandNamesUnique(t *testing.T) {
	seen := map[string]string{}
	for _, c := range commands {
		for _, n := range append([]string{c.name}, c.aliases...) {
			if prev, dup := seen[n]; dup {
				t.Errorf("%q is used by both %s and %s", n, prev, c.name)
			}
			seen[n] = c.name
		}
	}
}
