package gentoorepo

import (
	"os"
	"testing"
	"time"
)

// LPM_GENTOO_SNAPSHOT=/path/gentoo-latest.tar.xz runs this against a real snapshot.
func TestRealSnapshot(t *testing.T) {
	tb := os.Getenv("LPM_GENTOO_SNAPSHOT")
	if tb == "" {
		t.Skip("LPM_GENTOO_SNAPSHOT not set")
	}
	start := time.Now()
	ix, err := Build(tb)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("indexed %d packages, %d mirrors, timestamp %q, top %s in %v", len(ix.Pkgs), len(ix.Mirrors), ix.Timestamp, ix.Top, time.Since(start))
	idx := t.TempDir() + "/index.gob.gz"
	start = time.Now()
	if err := ix.Save(idx); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(idx)
	start = time.Now()
	ix, err = Load(idx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("index %d bytes, load %v", fi.Size(), time.Since(start))
	for _, name := range []string{"jq", "app-misc/jq", "sys-fs/cryptsetup", "fastfetch", "htop", "gnu-efi"} {
		p, err := ix.Find(name)
		if err != nil {
			t.Logf("%s: %v", name, err)
			continue
		}
		e, err := p.Best("amd64", "", false)
		if err != nil {
			t.Logf("%s: %v", name, err)
			continue
		}
		src, err := ix.Sources(p, e, e.Enabled("amd64"))
		t.Logf("%s %s [%s] system=%s deps=%v", p.Atom(), e.PV, e.Status("amd64"), e.System(), e.Deps())
		for _, s := range src {
			t.Logf("   %s %d %v", s.Name, s.Dist.Size, s.URLs)
		}
		if err != nil {
			t.Error(err)
		}
	}
	dest := t.TempDir()
	start = time.Now()
	if err := ExtractPackage(tb, ix.Top, "app-misc/jq", dest); err != nil {
		t.Fatal(err)
	}
	t.Logf("extract %v", time.Since(start))
	ents, _ := os.ReadDir(dest)
	for _, e := range ents {
		if b, err := os.ReadFile(dest + "/" + e.Name()); err == nil && len(e.Name()) > 7 && e.Name()[len(e.Name())-7:] == ".ebuild" {
			p, sk := Patches(string(b), "jq", "1.8.2")
			t.Logf("%s patches %v skipped %v", e.Name(), p, sk)
		}
	}
}
