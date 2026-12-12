package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/IgorCielniak/lpm/internal/blfs"
)

// TestBLFSStaleIndex: an index saved by an older parser (Parser 0) is parsed
// again from the book downloaded with it, so packages the old parser missed
// are found, and saved; without the book the old index is used, with a warning.
func TestBLFSStaleIndex(t *testing.T) {
	if _, err := exec.LookPath("xz"); err != nil {
		t.Skip("needs xz")
	}
	e := newEnv(t)
	dir := filepath.Join(e.Root, "cache", "blfs")
	os.MkdirAll(dir, 0o755)
	old := &blfs.Book{Release: "13.1", Pkgs: map[string]*blfs.Package{
		"oldpkg": {ID: "oldpkg", Name: "oldpkg", Version: "1.0"},
	}}
	if err := old.Save(filepath.Join(dir, "index.gob.gz")); err != nil {
		t.Fatal(err)
	}
	// without the book: the old index, and a warning
	out := e.run("blfs", "search", "oldpkg")
	mustContain(t, out, "oldpkg")
	mustContain(t, out, "could not be parsed again")

	page := `<html><p>Version 13.1</p><body>
<h1 class="title"><a id="gen" name="gen"></a>Chapter 9. General Libraries</h1>
<h2 class="title"><a id="oldpkg" name="oldpkg"></a>oldpkg-1.0</h2>
<div class="package"><p>Download MD5 sum: 0123456789abcdef0123456789abcdef</p></div>
<h2 class="title">
  <a id="newpkg" name=
  "newpkg"></a>newpkg-2.0</h2>
<div class="package"><p>Download MD5 sum: 0123456789abcdef0123456789abcdee</p></div>
</body></html>`
	html := filepath.Join(dir, "BLFS-BOOK-13.1-nochunks.html")
	os.WriteFile(html, []byte(page), 0o644)
	if b, err := exec.Command("xz", "-f", html).CombinedOutput(); err != nil {
		t.Fatalf("xz: %v %s", err, b)
	}
	out = e.run("blfs", "search", "newpkg")
	mustContain(t, out, "index parsed again by this lpm (2 packages, was 1)")
	mustContain(t, out, "newpkg")
	b, err := blfs.Load(filepath.Join(dir, "index.gob.gz"))
	if err != nil || b.Stale() || b.Pkgs["newpkg"] == nil {
		t.Fatalf("the new parse was not saved: %v", err)
	}
	// once current, not again
	mustLack(t, e.run("blfs", "search", "newpkg"), "parsed again")
}
