package forge

import (
	"os"
	"path/filepath"
	"testing"
)

// TestGHAuthToken: without GITHUB_TOKEN/GH_TOKEN the GitHub CLI's token is
// used (gh auth token --hostname github.com); LPM_GH=0 turns that off, and a
// gh without a login (exit 1) gives none.
func TestGHAuthToken(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("as root gh runs as SUDO_UID")
	}
	dir := t.TempDir()
	gh := filepath.Join(dir, "gh")
	os.WriteFile(gh, []byte("#!/bin/sh\n[ \"$*\" = 'auth token --hostname github.com' ] && echo gho_test123\n"), 0o755)
	nologin := filepath.Join(dir, "gh-nologin")
	os.WriteFile(nologin, []byte("#!/bin/sh\necho 'not logged in' >&2\nexit 1\n"), 0o755)
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	for prog, want := range map[string]string{gh: "gho_test123", nologin: "", "0": "", filepath.Join(dir, "none"): ""} {
		t.Setenv("LPM_GH", prog)
		if got := ghAuthToken(); got != want {
			t.Errorf("LPM_GH=%s: %q, want %q", prog, got, want)
		}
	}
	// the environment wins over gh
	t.Setenv("LPM_GH", gh)
	t.Setenv("GITHUB_TOKEN", "env_tok")
	c := &Client{}
	if h := c.headers("github"); h["Authorization"] != "Bearer env_tok" {
		t.Errorf("GITHUB_TOKEN: %v", h)
	}
	t.Setenv("GITHUB_TOKEN", "")
	if h := c.headers("github"); h["Authorization"] != "Bearer gho_test123" {
		t.Errorf("gh: %v", h)
	}
}
