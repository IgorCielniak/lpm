package config

import (
	"os"
	"testing"
)

// TestSystemPathsEnv: LPM_SYSTEM=1 (set by the shims of root's exports) makes
// any user's lpm use the system's locations, where those packages are.
func TestSystemPathsEnv(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root uses the system paths anyway")
	}
	t.Setenv("LPM_ROOT", "")
	t.Setenv("LPM_SYSTEM", "1")
	if p := pathsFor("lpm"); p.Data != "/var/lib/lpm" || !p.Root {
		t.Errorf("LPM_SYSTEM=1: %+v", p)
	}
	t.Setenv("LPM_SYSTEM", "")
	if p := pathsFor("lpm"); p.Data == "/var/lib/lpm" {
		t.Errorf("without LPM_SYSTEM: %+v", p)
	}
}
