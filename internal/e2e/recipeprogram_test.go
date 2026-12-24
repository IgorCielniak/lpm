package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/IgorCielniak/lpm/internal/arch"
)

// TestRecipeProgram: a recipe whose source is a ready-to-run program
// (program = NAME) installs for a user with no build: this machine's [arch]
// entry is the file (the default source is for other machines and is never
// fetched), it runs from the programs directory as NAME, lpm upgrade follows
// the recipe's version and lpm remove takes it away.
func TestRecipeProgram(t *testing.T) {
	e := newEnv(t)
	rdir := filepath.Join(e.Root, "etc", "recipes", "hello")
	os.MkdirAll(rdir, 0o755)
	write := func(v string) {
		p := filepath.Join(e.Root, "dl", "hello-"+v)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, helloBin[v], 0o755)
		sum := sha256.Sum256(helloBin[v])
		os.WriteFile(filepath.Join(rdir, "recipe.toml"), []byte(`version = "`+v+`"
source = "https://example.invalid/`+v+`/hello-other-arch"
sha256 = "`+strings.Repeat("a", 64)+`"
program = "hello"
notes = "a test program"

[arch]
`+string(arch.Host())+` = ["https://example.invalid/`+v+`/hello", "`+hex.EncodeToString(sum[:])+`", "`+p+`"]
`), 0o644)
	}
	hello := filepath.Join(e.Root, "bin", "hello")

	write("1.0")
	out := e.run("install", "recipe:hello", "-y")
	mustContain(t, out, "prebuilt program of the recipe")
	mustLack(t, out, "hello-other-arch")
	got, _ := e.exec(hello)
	mustContain(t, got, "hello 1.0")
	mustContain(t, e.run("list"), "recipe:hello")

	write("2.0")
	out = e.run("upgrade", "-y")
	mustContain(t, out, "recipe:hello")
	got, _ = e.exec(hello)
	mustContain(t, got, "hello 2.0")
	mustContain(t, e.run("upgrade", "-y"), "up to date (2.0)")

	e.run("remove", "recipe:hello", "-y")
	if _, err := os.Stat(hello); err == nil {
		t.Errorf("%s is still there after lpm remove", hello)
	}

	// a program that does not run here is refused, and nothing is installed
	os.WriteFile(filepath.Join(e.Root, "dl", "hello-2.0"), []byte("#!/bin/sh\necho not elf\n"), 0o755)
	sum := sha256.Sum256([]byte("#!/bin/sh\necho not elf\n"))
	b, _ := os.ReadFile(filepath.Join(rdir, "recipe.toml"))
	os.WriteFile(filepath.Join(rdir, "recipe.toml"), []byte(strings.Replace(string(b), hex.EncodeToString(sha256Sum(helloBin["2.0"])), hex.EncodeToString(sum[:]), 1)), 0o644)
	if out, err := e.try("install", "recipe:hello", "-y"); err == nil || !strings.Contains(out, "no hello that runs on this machine") {
		t.Errorf("a non-program was installed (%v):\n%s", err, out)
	}
}

func sha256Sum(b []byte) []byte { s := sha256.Sum256(b); return s[:] }
