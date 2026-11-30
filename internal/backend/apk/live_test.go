//go:build live

package apk

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/IgorCielniak/lpm/internal/backend"
	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/fetch"
)

func TestLiveSyncExtract(t *testing.T) {
	t.Setenv("LPM_ROOT", t.TempDir())
	p := config.DefaultPaths()
	env := &backend.Env{Fetch: fetch.New(), Paths: p, Log: os.Stderr}
	src := config.DefaultSources("x86_64", false)[0]
	ix, err := Backend{}.Sync(context.Background(), env, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d packages", len(ix.Packages))
	jq := ix.Newest("jq")
	if jq == nil {
		t.Fatal("no jq")
	}
	t.Logf("%+v", jq)
	dest := backend.CacheFile(p, src.Name, jq)
	if _, err := env.Fetch.Fetch(context.Background(), backend.PackageURLs(src, jq), dest, fetch.Opts{Checksum: jq.Checksum}); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "root")
	ex, err := Backend{}.Extract(env, src, jq, dest, root)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("entries %v scripts %d", ex.Entries, len(ex.Scripts))
}
