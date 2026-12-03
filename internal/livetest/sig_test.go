//go:build live

package livetest

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/IgorCielniak/getod/internal/backend"
	"github.com/IgorCielniak/getod/internal/config"
	"github.com/IgorCielniak/getod/internal/fetch"
)

// TestSignaturesInCache verifies every cached package of the stores in
// $GETOD_SIGROOT, and that a tampered copy is rejected.
func TestSignaturesInCache(t *testing.T) {
	root := os.Getenv("GETOD_SIGROOT")
	if root == "" {
		t.Skip("set GETOD_SIGROOT to a GETOD_ROOT with cached packages")
	}
	t.Setenv("GETOD_ROOT", root)
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	env := &backend.Env{Fetch: fetch.New(), Paths: cfg.Paths}
	for _, name := range []string{"arch", "fedora", "void"} {
		src := cfg.Source(name)
		ix, err := backend.LoadIndex(cfg.Paths, name)
		if err != nil {
			t.Logf("%s: %v", name, err)
			continue
		}
		b, _ := backend.Get(src.Backend)
		v := b.(backend.PackageVerifier)
		byFile := map[string]int{}
		for i, p := range ix.Packages {
			byFile[filepath.Base(p.Filename)] = i
		}
		ents, _ := os.ReadDir(filepath.Join(cfg.Paths.PkgCacheDir(), name))
		ok, bad, tested := 0, 0, 0
		for _, e := range ents {
			i, found := byFile[e.Name()]
			if !found {
				continue
			}
			p := ix.Packages[i]
			file := filepath.Join(cfg.Paths.PkgCacheDir(), name, e.Name())
			tested++
			if err := v.VerifyPackage(context.Background(), env, src, p, file); err != nil {
				bad++
				t.Errorf("%s %s: %v", name, e.Name(), err)
			} else {
				ok++
			}
			if tested == 1 { // tamper test on the first package
				data, _ := os.ReadFile(file)
				data[len(data)/2] ^= 0xff
				tmp := filepath.Join(t.TempDir(), e.Name())
				os.WriteFile(tmp, data, 0o644)
				if err := v.VerifyPackage(context.Background(), env, src, p, tmp); err == nil {
					t.Errorf("%s: tampered package accepted", name)
				} else {
					t.Logf("%s: tampered copy rejected: %v", name, err)
				}
			}
		}
		t.Logf("%s: %d verified, %d failed", name, ok, bad)
	}
}
