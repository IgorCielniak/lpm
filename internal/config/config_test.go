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

func TestPortableURLs(t *testing.T) {
	for _, c := range []struct {
		a            arch.Arch
		ubuntu, void string
		gentoo, suse string
	}{
		{arch.X86_64, "http://archive.ubuntu.com/ubuntu", "https://repo-default.voidlinux.org/current",
			"https://distfiles.gentoo.org/releases/amd64/binpackages/23.0/x86-64", "https://download.opensuse.org/tumbleweed/repo/oss"},
		{arch.AArch64, "http://ports.ubuntu.com/ubuntu-ports", "https://repo-default.voidlinux.org/current/aarch64",
			"https://distfiles.gentoo.org/releases/arm64/binpackages/23.0/arm64", "https://download.opensuse.org/ports/aarch64/tumbleweed/repo/oss"},
	} {
		t.Setenv("LPM_ARCH", string(c.a))
		got := map[string]string{}
		for _, s := range DefaultSources(c.a, false) {
			got[s.Name] = s.Expand(s.URL, "")
		}
		if got["ubuntu"] != c.ubuntu || got["void"] != c.void || got["gentoo"] != c.gentoo || got["opensuse"] != c.suse {
			t.Errorf("%s: %v", c.a, got)
		}
	}
}

func TestTOMLMultiline(t *testing.T) {
	src := "a = \"\"\"\nline \"one\" # not a comment\n\\tescaped\n\"\"\"  # comment\n" +
		"b = '''\nraw \\n stays\n  indented\n'''\n" +
		"c = \"\"\"inline\"\"\"\nd = '''x\ny'''\n[t]\ne = 1\n"
	tabs, err := ParseTOML(src)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"a": "line \"one\" # not a comment\n\tescaped\n", "b": "raw \\n stays\n  indented\n", "c": "inline", "d": "x\ny"}
	for k, v := range want {
		if tabs[""][k] != v {
			t.Errorf("%s = %q, want %q", k, tabs[""][k], v)
		}
	}
	if tabs["t"]["e"] != int64(1) {
		t.Errorf("table after strings: %v", tabs["t"])
	}
	if _, err := ParseTOML("a = \"\"\"\nnever closed\n"); err == nil {
		t.Error("unterminated string accepted")
	}
}
