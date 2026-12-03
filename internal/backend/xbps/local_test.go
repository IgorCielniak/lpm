package xbps

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"

	"github.com/IgorCielniak/getod/internal/backend"
)

func TestReadPackage(t *testing.T) {
	props := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0">
<dict>
	<key>architecture</key><string>x86_64</string>
	<key>installed_size</key><integer>12345</integer>
	<key>pkgname</key><string>jq</string>
	<key>pkgver</key><string>jq-1.7.1_1</string>
	<key>short_desc</key><string>JSON processor</string>
	<key>run_depends</key><array><string>oniguruma>=6.9_1</string></array>
	<key>shlib-requires</key><array><string>libc.so.6</string></array>
</dict>
</plist>`
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	tw := tar.NewWriter(z)
	for _, m := range []struct{ n, c string }{{"./props.plist", props}, {"./usr/bin/jq", "bin"}} {
		tw.WriteHeader(&tar.Header{Name: m.n, Mode: 0o644, Size: int64(len(m.c)), Typeflag: tar.TypeReg})
		tw.Write([]byte(m.c))
	}
	tw.Close()
	z.Close()
	dir := t.TempDir()
	f := filepath.Join(dir, "jq-1.7.1_1.x86_64.xbps")
	os.WriteFile(f, b.Bytes(), 0o644)
	g := filepath.Join(dir, "unnamed")
	os.WriteFile(g, b.Bytes(), 0o644)
	if got := backend.DetectFormat(f); got != "xbps" {
		t.Fatalf("DetectFormat = %q", got)
	}
	if got := backend.DetectFormat(g); got != "xbps" {
		t.Fatalf("DetectFormat(unnamed) = %q", got)
	}
	p, err := Backend{}.ReadPackage(f)
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "jq" || p.Version != "1.7.1_1" || p.InstalledSize != 12345 || len(p.Depends) != 2 ||
		p.Depends[0][0].Name != "oniguruma" || p.Depends[1][0].Name != "so:libc.so.6" || p.Filename != filepath.Base(f) {
		t.Fatalf("unexpected package %+v", p)
	}
}
