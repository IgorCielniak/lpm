package pkg

import (
	"os"
	"path/filepath"
	"testing"
)

// GETOD_BENCH_LIX=<path to a .lix> go test -bench Lix ./internal/pkg
func BenchmarkWriteLix(b *testing.B) {
	src := os.Getenv("GETOD_BENCH_LIX")
	if src == "" {
		b.Skip("GETOD_BENCH_LIX not set")
	}
	lx, err := OpenLix(src)
	if err != nil {
		b.Fatal(err)
	}
	ix := &Index{Source: lx.Source, Backend: lx.Backend, Flavor: lx.Flavor, Arch: lx.Arch, Packages: lx.All()}
	out := filepath.Join(b.TempDir(), "x.lix")
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := WriteLix(ix, out); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkLookupLix(b *testing.B) {
	src := os.Getenv("GETOD_BENCH_LIX")
	if src == "" {
		b.Skip("GETOD_BENCH_LIX not set")
	}
	for i := 0; i < b.N; i++ {
		lx, err := OpenLix(src)
		if err != nil {
			b.Fatal(err)
		}
		if len(lx.Lookup("bash")) == 0 || len(lx.Providers("libc.so.6()(64bit)")) == 0 {
			b.Fatal("miss")
		}
	}
}
