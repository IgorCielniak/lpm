package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRecipesSearchPath: run as a user, lpm recipes list/show/check read your
// own recipes first and then the machine's (/etc/lpm/recipes, here
// LPM_SYSTEM_RECIPES); your recipe hides a machine recipe of the same name.
// check NAME fails for a name no root has, instead of printing nothing.
func TestRecipesSearchPath(t *testing.T) {
	e := newEnv(t)
	sys := filepath.Join(e.Root, "machine-recipes")
	own := filepath.Join(e.Root, "etc", "recipes")

	archive := filepath.Join(e.Root, "src.tar.gz")
	os.WriteFile(archive, []byte("not really a tarball\n"), 0o644)
	sum := sha256.Sum256([]byte("not really a tarball\n"))
	recipe := func(root, name, version string) {
		t.Helper()
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(dir, "recipe.toml"), []byte(`version = "`+version+`"
source = "https://example.org/`+name+`-`+version+`.tar.gz"
sha256 = "`+hex.EncodeToString(sum[:])+`"
cache = "`+archive+`"
`), 0o644)
		os.WriteFile(filepath.Join(dir, "build.toml"), []byte("steps = \"true\"\n"), 0o644)
	}
	recipe(sys, "machine", "1.0")
	recipe(sys, "both", "1.0")
	recipe(own, "both", "2.0")
	recipe(own, "mine", "3.0")

	// without a machine recipe directory (LPM_ROOT alone): only your own
	out, err := e.try("recipes", "check", "machine")
	if err == nil {
		t.Fatalf("check of a missing recipe succeeded:\n%s", out)
	}
	mustContain(t, out, "machine: no recipe (looked in "+own+")")

	e.vars = append(e.vars, "LPM_SYSTEM_RECIPES="+sys)
	out = e.run("recipes", "list")
	for _, want := range []string{"machine", "mine", "both", sys, own} {
		mustContain(t, out, want)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "both") && (!strings.Contains(line, "2.0") || strings.Contains(line, sys)) {
			t.Fatalf("your recipe should hide the machine's of the same name:\n%s", out)
		}
	}

	out = e.run("recipes", "check", "machine", "both")
	mustContain(t, out, "machine 1.0")
	mustContain(t, out, "both 2.0")

	out, err = e.try("recipes", "check", "machine", "nosuch")
	if err == nil {
		t.Fatalf("check with a missing name succeeded:\n%s", out)
	}
	mustContain(t, out, "machine 1.0")
	mustContain(t, out, "nosuch: no recipe (looked in "+own+", "+sys+")")

	out = e.run("recipes", "show", "machine")
	mustContain(t, out, filepath.Join(sys, "machine", "recipe.toml"))
	out, err = e.try("recipes", "show", "nosuch")
	if err == nil {
		t.Fatalf("show of a missing recipe succeeded:\n%s", out)
	}
	mustContain(t, out, "no recipe nosuch")
}
