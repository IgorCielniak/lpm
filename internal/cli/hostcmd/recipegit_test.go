package hostcmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestCommitRecipeNew: a change to a recipe that was never committed (written
// by hand) is committed as a new recipe, not under the change's name alone.
func TestCommitRecipeNew(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("needs git")
	}
	top := t.TempDir()
	git := func(args ...string) string {
		out, err := exec.Command("git", append([]string{"-C", top, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return string(out)
	}
	git("init", "-q")
	git("commit", "-q", "--allow-empty", "-m", "start")
	git("config", "user.email", "t@t")
	git("config", "user.name", "t")
	dir := filepath.Join(top, "hand")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "recipe.toml"), []byte("version = \"1\"\n"), 0o644)
	commitRecipe(dir, "hand", "depends = [glibc]")
	if s := git("log", "--format=%s", "-1"); !strings.Contains(s, "hand: new recipe (depends = [glibc])") {
		t.Errorf("message: %q", s)
	}
	// a recipe already in the repository: the change's name
	os.WriteFile(filepath.Join(dir, "recipe.toml"), []byte("version = \"2\"\n"), 0o644)
	commitRecipe(dir, "hand", "1 → 2")
	if s := git("log", "--format=%s", "-1"); strings.TrimSpace(s) != "hand: 1 → 2" {
		t.Errorf("message: %q", s)
	}
}
