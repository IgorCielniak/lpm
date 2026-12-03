// Package trace prints phase timings when GETOD_TRACE is set.
package trace

import (
	"fmt"
	"os"
	"sync"
	"time"
)

var (
	on    = os.Getenv("GETOD_TRACE") != ""
	mu    sync.Mutex
	start = time.Now()
)

// Enabled reports whether tracing is on.
func Enabled() bool { return on }

// Span starts a timed phase; call the returned func to end it.
func Span(name string) func() {
	if !on {
		return func() {}
	}
	t := time.Now()
	return func() {
		mu.Lock()
		fmt.Fprintf(os.Stderr, "trace %8.1fms %-40s %8.1fms\n", float64(time.Since(start).Microseconds())/1000, name, float64(time.Since(t).Microseconds())/1000)
		mu.Unlock()
	}
}
