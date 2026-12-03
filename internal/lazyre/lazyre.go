// Package lazyre compiles regular expressions on first use, so that
// package initialization (paid by every getod command) stays cheap.
package lazyre

import (
	"regexp"
	"sync"
)

// New returns a function yielding the compiled expr (compiled once).
func New(expr string) func() *regexp.Regexp {
	return sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(expr) })
}
