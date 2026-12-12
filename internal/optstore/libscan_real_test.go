package optstore

import (
	"os"
	"testing"
	"time"
)

// TestRealSystemLibs runs the library check on this machine's /opt when
// LPM_REAL_LIBCHECK is set (a manual check, like TestRealBook).
func TestRealSystemLibs(t *testing.T) {
	if os.Getenv("LPM_REAL_LIBCHECK") == "" {
		t.Skip("LPM_REAL_LIBCHECK not set")
	}
	l := &Layout{Opt: "/opt", Local: "/usr/local", DB: "/var/lib/optlink"}
	start := time.Now()
	ms, err := l.MissingLibs()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d missing in %s", len(ms), time.Since(start))
	for i, m := range ms {
		if i < 40 {
			t.Logf("%s: %s needs %s", m.Package, m.File, m.Lib)
		}
	}
}
