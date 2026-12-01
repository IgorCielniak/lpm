package cli

import "testing"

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
