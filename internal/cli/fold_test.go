package cli

import (
	"strings"
	"testing"
)

func TestContainsFold(t *testing.T) {
	ref := func(s, q string) bool { return strings.Contains(strings.ToLower(s), q) }
	cases := []string{"", "a", "A", "ripgrep", "RipGrep tool", "xxRIPGREPxx", "rip", "grep", "Ripgre", "a fast GREP",
		"Recursively searches directories", "λ unicode Grep", "ripgrepripgrep", "rrrrrripgrep", "R"}
	qs := []string{"", "r", "rip", "ripgrep", "grep", "p", "xx", "recursively", "zz", "rr", "1"}
	for _, s := range cases {
		for _, q := range qs {
			if got, want := containsFold(s, q), ref(s, q); got != want {
				t.Errorf("containsFold(%q, %q) = %v, want %v", s, q, got, want)
			}
		}
	}
}

func BenchmarkContainsFold(b *testing.B) {
	s := strings.Repeat("A tool that does many things in a Reasonably fast way, ", 3)
	for i := 0; i < b.N; i++ {
		containsFold(s, "ripgrep")
	}
}
