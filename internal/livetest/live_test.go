//go:build live

// Package livetest exercises every backend against real repositories.
package livetest

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/IgorCielniak/getod/internal/arch"
	"github.com/IgorCielniak/getod/internal/backend"
	_ "github.com/IgorCielniak/getod/internal/backend/all"
	"github.com/IgorCielniak/getod/internal/config"
	"github.com/IgorCielniak/getod/internal/fetch"
)

func src(t *testing.T, name string) *config.Source {
	for _, s := range config.DefaultSources(arch.X86_64, false) {
		if s.Name == name {
			if os.Getenv("GETOD_TERMUX_ARCH") != "" && name == "termux" {
				s.Arch = "aarch64"
			}
			return s
		}
	}
	t.Fatalf("no source %s", name)
	return nil
}

func TestLive(t *testing.T) {
	names := []string{"alpine", "debian", "ubuntu", "termux", "arch", "fedora", "void", "opensuse", "gentoo"}
	if v := os.Getenv("GETOD_LIVE"); v != "" {
		names = []string{v}
	}
	t.Setenv("GETOD_ROOT", t.TempDir())
	p := config.DefaultPaths()
	env := &backend.Env{Fetch: fetch.New(), Paths: p, Log: os.Stderr, Verbose: true}
	for _, n := range names {
		n := n
		t.Run(n, func(t *testing.T) {
			s := src(t, n)
			b, err := backend.Get(s.Backend)
			if err != nil {
				t.Fatal(err)
			}
			ix, err := b.Sync(context.Background(), env, s)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%s: %d packages", n, len(ix.Packages))
			want := "jq"
			if n == "gentoo" {
				want = "tmux" // the binhost carries no jq
			}
			jq := ix.Newest(want)
			if jq == nil {
				if pr := ix.Providers(want); len(pr) > 0 { // gentoo: category/name
					jq = pr[0]
				}
			}
			if jq == nil {
				t.Fatalf("no %s", want)
			}
			t.Logf("%+v", *jq)
			dest := backend.CacheFile(p, s.Name, jq)
			if _, err := env.Fetch.Fetch(context.Background(), backend.PackageURLs(s, jq), dest, fetch.Opts{Checksum: jq.Checksum}); err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(t.TempDir(), "root")
			ex, err := b.Extract(env, s, jq, dest, root)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, e := range ex.Entries {
				if filepath.Base(e.Path) == want && e.Kind == 'f' {
					found = true
				}
			}
			if !found {
				t.Errorf("%s binary not extracted: %v", want, ex.Entries)
			}
			t.Logf("%d entries, %d scripts", len(ex.Entries), len(ex.Scripts))
		})
	}
}
