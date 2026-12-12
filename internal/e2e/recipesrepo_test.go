package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestRecipesRepo: lpm recipes repo init makes the recipes a git
// repository; every change lpm makes to a recipe is a commit (bump, new);
// undo reverts one (-n changes nothing); remote and sync push to a remote.
func TestRecipesRepo(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("needs git")
	}
	t10 := tgz(t, "tool-1.0", map[string]string{"v": "1.0\n"})
	t11 := tgz(t, "tool-1.1", map[string]string{"v": "1.1\n"})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dl/tool-1.0.tar.gz":
			w.Write(t10)
		case "/dl/tool-1.1.tar.gz":
			w.Write(t11)
		case "/fedora/tool/raw/rawhide/f/sources":
			fmt.Fprintf(w, "SHA512 (tool-1.0.tar.gz) = %s\nSHA512 (tool-1.1.tar.gz) = %s\n", sha512hex(t10), sha512hex(t11))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	e := newEnv(t, "LPM_FEDORA_SRC="+srv.URL+"/fedora", "LPM_GENTOO_SEARCH="+srv.URL+"/nothing")
	dir := filepath.Join(e.Root, "etc", "recipes")
	os.MkdirAll(filepath.Join(dir, "tool"), 0o755)
	sum := sha256.Sum256(t10)
	os.WriteFile(filepath.Join(dir, "tool", "recipe.toml"), []byte(`version = "1.0"
source = "`+srv.URL+`/dl/tool-1.0.tar.gz"
sha256 = "`+hex.EncodeToString(sum[:])+`"
checksums = "fedora:tool"
`), 0o644)
	os.WriteFile(filepath.Join(dir, "tool", "build.toml"), []byte("steps = \"true\"\n"), 0o644)
	git := func(args ...string) string {
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if out, err := e.try("recipes", "repo"); err == nil || !strings.Contains(out, "not a git repository yet") {
		t.Fatalf("repo before init:\n%s", out)
	}
	mustContain(t, e.run("recipes", "repo", "init"), "is a git repository now (1 recipe)")
	mustContain(t, git("log", "--oneline"), "the recipes of this machine (1 recipe)")
	mustLack(t, e.run("recipes", "check"), ".git") // the repository is not a recipe
	if out, err := e.try("recipes", "repo", "init", "-n"); err == nil || !strings.Contains(out, "has no dry run") {
		t.Fatalf("repo init -n:\n%s", out)
	}

	// a bump is a commit (its .prev backup is not)
	e.run("recipes", "bump", "tool", "1.1")
	log := git("log", "--format=%s%n%b", "-1")
	mustContain(t, log, "tool: 1.0 → 1.1")
	mustContain(t, log, "verified: SHA512 in Fedora's sources for tool")
	if git("status", "--porcelain") != "" {
		t.Fatalf("uncommitted after the bump: %s", git("status", "--porcelain"))
	}
	mustContain(t, e.run("recipes", "repo", "log", "tool"), "tool: 1.0 → 1.1")

	// undo: -n changes nothing, then a revert commit puts 1.0 back
	head := git("rev-parse", "HEAD")
	mustContain(t, e.dryCheck("recipes repo undo", []string{e.Root}, "recipes", "repo", "undo"), "revert")
	if git("rev-parse", "HEAD") != head {
		t.Fatal("undo -n committed")
	}
	e.run("recipes", "repo", "undo", "-y")
	b, _ := os.ReadFile(filepath.Join(dir, "tool", "recipe.toml"))
	mustContain(t, string(b), `version = "1.0"`)

	// a new recipe is a commit
	e.run("recipes", "new", "other", srv.URL+"/dl/tool-1.1.tar.gz", "--version", "1.1", "--unverified")
	mustContain(t, git("log", "--format=%s", "-1"), "other: new recipe, version 1.1")

	// a remote, and sync pushes there
	bare := filepath.Join(t.TempDir(), "recipes.git")
	if out, err := exec.Command("git", "init", "-q", "--bare", bare).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if out, err := e.try("recipes", "repo", "remote", bare, "--key", "/nonexistent/key"); err == nil {
		t.Fatalf("a missing key was accepted:\n%s", out)
	}
	// --key: the key, and the known_hosts next to it, for root's pushes
	keyDir := t.TempDir()
	os.WriteFile(filepath.Join(keyDir, "id_test"), []byte("key"), 0o600)
	os.WriteFile(filepath.Join(keyDir, "known_hosts"), []byte("forge ssh-ed25519 AAAA\n"), 0o644)
	e.run("recipes", "repo", "remote", bare, "--key", filepath.Join(keyDir, "id_test"))
	mustContain(t, git("config", "core.sshCommand"), "-i "+filepath.Join(keyDir, "id_test")+" -o IdentitiesOnly=yes -o BatchMode=yes -o UserKnownHostsFile="+filepath.Join(keyDir, "known_hosts"))
	git("config", "--unset", "core.sshCommand") // the bare remote is a path: no ssh
	e.run("recipes", "repo", "remote", bare)
	mustContain(t, e.run("recipes", "repo", "sync"), "in sync with origin")
	out, err := exec.Command("git", "-C", bare, "log", "--oneline", "main").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "other: new recipe") {
		t.Fatalf("the remote lacks the commits: %v\n%s", err, out)
	}
	mustContain(t, e.run("recipes", "repo"), "0 ahead, 0 behind")
}
