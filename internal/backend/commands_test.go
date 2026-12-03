package backend

import (
	"reflect"
	"testing"

	"github.com/IgorCielniak/getod/internal/config"
)

func TestCommandIndexLookup(t *testing.T) {
	p := config.Paths{Cache: t.TempDir()}
	c := Commands{"rg": {"ripgrep"}, "python3": {"python3-minimal", "python3"}, "a": {"x"}, "zz": {"z"}, "bad\tname": {"q"}}
	if err := SaveCommands(p, "s", c); err != nil {
		t.Fatal(err)
	}
	for cmd, want := range map[string][]string{"rg": {"ripgrep"}, "python3": {"python3", "python3-minimal"}, "a": {"x"}, "zz": {"z"}, "nope": nil, "": nil, "r": nil, "zzz": nil} {
		got, ok := LookupCommand(p, "s", cmd)
		if !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("LookupCommand(%q) = %v %v, want %v", cmd, got, ok, want)
		}
	}
	if _, ok := LookupCommand(p, "missing", "rg"); ok {
		t.Fatal("missing index must report !ok")
	}
	if all := LoadCommands(p, "s"); len(all) != 4 || !HasCommands(p, "s") {
		t.Fatalf("LoadCommands: %v", all)
	}
	// many keys: every one must be found
	big := Commands{}
	for i := 0; i < 2000; i++ {
		big[string(rune('a'+i%26))+string(rune('a'+i/26%26))+string(rune('a'+i/676))] = []string{"p"}
	}
	SaveCommands(p, "big", big)
	for k := range big {
		if got, _ := LookupCommand(p, "big", k); len(got) != 1 {
			t.Fatalf("lost %q", k)
		}
	}
}
