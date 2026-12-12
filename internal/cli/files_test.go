package cli

import (
	"testing"
)

func TestPathMatcher(t *testing.T) {
	cases := []struct {
		q, path string
		want    bool
	}{
		{"/usr/bin/rg", "/usr/bin/rg", true},
		{"/usr/bin/rg", "/usr/local/bin/rg", false},
		{"bin/rg", "/usr/local/bin/rg", true},
		{"bin/rg", "/usr/bin/rgx", false},
		{"*/libssl.so.3", "/usr/lib/x86_64-linux-gnu/libssl.so.3", true},
		{"libssl.so*", "/usr/lib64/libssl.so.3.5.1", true},
		{"/usr/share/man/man?/jq.1.gz", "/usr/share/man/man1/jq.1.gz", true},
		{"/usr/lib/lib[!x]*.so", "/usr/lib/libz.so", true},
		{"/usr/lib/lib[!x]*.so", "/usr/lib/libxz.so", false},
		{"*/a+b(c).so", "/usr/lib/a+b(c).so", true},
	}
	for _, c := range cases {
		if got := pathMatcher(c.q)(c.path); got != c.want {
			t.Errorf("pathMatcher(%q)(%q)=%v want %v", c.q, c.path, got, c.want)
		}
	}
}

func TestScoreEntry(t *testing.T) {
	cases := []struct {
		name, desc, q string
		want          int
	}{
		{"ripgrep", "", "ripgrep", 100},
		{"RipGrep", "", "ripgrep", 100},
		{"ripgrep-all", "", "ripgrep", 76},
		{"python-ripgrep", "", "ripgrep", 43},
		{"rg", "Recursively searches with RIPGREP speed", "ripgrep", 10},
		{"foo", "bar", "ripgrep", 0},
	}
	for _, c := range cases {
		if got := scoreEntry(c.name, c.desc, c.q); got != c.want {
			t.Errorf("scoreEntry(%q,%q,%q)=%d want %d", c.name, c.desc, c.q, got, c.want)
		}
	}
}

func TestScoreCategoryNames(t *testing.T) {
	if scoreEntry("app-misc/tmux", "", "tmux") != 100 {
		t.Error("category/name should match its short name exactly")
	}
	if scoreEntry("app-misc/tmux", "", "app-misc/tmux") != 100 {
		t.Error("full category/name query")
	}
}
