package config

import (
	"os"
	"reflect"
	"testing"

	"github.com/IgorCielniak/lpm/internal/arch"
)

func TestRoundTrip(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LPM_ROOT", dir)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	c.Route.ForceNative = []string{"foo", "bar*"}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	c2, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.Settings, c2.Settings) || !reflect.DeepEqual(c.Route, c2.Route) {
		t.Fatalf("settings mismatch:\n%+v\n%+v", c, c2)
	}
	if len(c.Sources) != len(c2.Sources) {
		t.Fatal("source count mismatch")
	}
	for i := range c.Sources {
		if !reflect.DeepEqual(c.Sources[i], c2.Sources[i]) {
			t.Errorf("source %d mismatch:\n%+v\n%+v", i, c.Sources[i], c2.Sources[i])
		}
	}
}

func TestTOML(t *testing.T) {
	doc, err := parseTOML(`
# comment
top = 1
[settings]
a = "x # not comment"
b = true
l = [
  "one", # c
  'two',
]
[[source]]
name = "s1"
[[source]]
name = "s2"
`)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Tables["settings"]["a"] != "x # not comment" || doc.Tables["settings"]["b"] != true {
		t.Fatalf("%v", doc.Tables)
	}
	if l := doc.Tables["settings"]["l"].([]any); len(l) != 2 || l[1] != "two" {
		t.Fatalf("list %v", l)
	}
	if len(doc.Arrays["source"]) != 2 || doc.Arrays["source"][1]["name"] != "s2" {
		t.Fatalf("arrays %v", doc.Arrays)
	}
}

func TestDefaultsPerArch(t *testing.T) {
	en := func(a arch.Arch, termux bool) map[string]bool {
		m := map[string]bool{}
		for _, s := range DefaultSources(a, termux) {
			m[s.Name] = s.Enabled
		}
		return m
	}
	x := en(arch.X86_64, false)
	if !x["arch"] || x["archarm"] || x["termux"] || !x["fedora"] {
		t.Errorf("x86_64: %v", x)
	}
	a := en(arch.AArch64, false)
	if a["arch"] || !a["archarm"] {
		t.Errorf("aarch64: %v", a)
	}
	tm := en(arch.AArch64, true)
	if !tm["termux"] {
		t.Errorf("termux: %v", tm)
	}
	_ = os.Getenv
}
