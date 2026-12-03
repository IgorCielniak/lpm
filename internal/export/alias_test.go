package export

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/IgorCielniak/getod/internal/config"
	"github.com/IgorCielniak/getod/internal/db"
)

func TestAliasModes(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", "/nonexistent")
	p := config.Paths{Bin: filepath.Join(dir, "bin"), Config: filepath.Join(dir, "etc")}
	os.MkdirAll(p.Config, 0o755)
	g := &db.Global{Shims: map[string]*db.Shim{}}
	Shims(g, p, "shim", "alpine", "python3", []string{"python3"}, false)
	target := *g.Shims["python3"]

	// shim mode: the script runs the original command
	if err := Alias(g, p, "shim", "py", target, false); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(p.Bin, "py"))
	if !strings.Contains(string(b), "__exec 'alpine' 'python3'") {
		t.Fatalf("shim:\n%s", b)
	}
	if err := Alias(g, p, "shim", "py", target, false); err == nil {
		t.Fatal("replaced an alias without force")
	}
	if err := Alias(g, p, "shim", "getodx", target, false); err == nil {
		t.Fatal("getod-prefixed alias accepted")
	}
	os.WriteFile(filepath.Join(p.Bin, "mine"), []byte("#!/bin/sh\n"), 0o755)
	if err := Alias(g, p, "shim", "mine", target, true); err == nil {
		t.Fatal("clobbered a user file")
	}

	// symlink mode: multicall resolves the alias name through the db entry
	if n := SetMode(g, p, "symlink"); n == 0 {
		t.Fatal("no conversion")
	}
	if _, err := os.Readlink(filepath.Join(p.Bin, "py")); err != nil {
		t.Fatalf("not a symlink: %v", err)
	}
	if sh := g.Shims["py"]; sh.Target != "python3" || sh.Source != "alpine" {
		t.Fatalf("db entry %+v", sh)
	}

	// alias mode: the shell alias runs the original command
	SetMode(g, p, "alias")
	shf, _ := AliasFiles(p)
	b, _ = os.ReadFile(shf)
	if !strings.Contains(string(b), "alias py=") || !strings.Contains(string(b), "__exec") {
		t.Fatalf("aliases file:\n%s", b)
	}
	if got := Aliases(g); len(got) != 1 || got[0].Name != "py" {
		t.Fatalf("Aliases = %v", got)
	}
	if err := Unalias(g, p, "python3"); err == nil {
		t.Fatal("unalias removed a regular export")
	}
	if err := Unalias(g, p, "py"); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(shf)
	if strings.Contains(string(b), "alias py=") {
		t.Fatalf("alias left behind:\n%s", b)
	}

	// an alias goes away with its package
	SetMode(g, p, "shim")
	Alias(g, p, "shim", "py", target, false)
	RemoveShims(g, p, "alpine", "python3")
	if g.Shims["py"] != nil {
		t.Fatal("alias outlived its package")
	}
	if _, err := os.Lstat(filepath.Join(p.Bin, "py")); err == nil {
		t.Fatal("alias file left behind")
	}
}
