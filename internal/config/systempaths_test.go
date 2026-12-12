package config

import (
	"os"
	"path/filepath"
	"testing"
)

// TestSystemPaths: the machine's locations whoever runs lpm; with LPM_ROOT
// (tests, portable installs) the default ones.
func TestSystemPaths(t *testing.T) {
	t.Setenv("LPM_ROOT", "")
	t.Setenv("LPM_FAKE_TERMUX", "")
	t.Setenv("TERMUX_VERSION", "")
	t.Setenv("PREFIX", "")
	p := SystemPaths()
	if p.Config != "/etc/lpm" || p.Data != "/var/lib/lpm" || p.Cache != "/var/cache/lpm" || !p.Root {
		t.Errorf("SystemPaths = %+v", p)
	}
	if os.Geteuid() != 0 && DefaultPaths().Data == p.Data {
		t.Error("a user's default data directory is the system's: the test shows nothing")
	}
	r := t.TempDir()
	t.Setenv("LPM_ROOT", r)
	if p := SystemPaths(); p.Data != filepath.Join(r, "data") {
		t.Errorf("with LPM_ROOT: %+v", p)
	}
}
