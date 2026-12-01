package pacman

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"testing"
)

func TestParseDB(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	add := func(name, body string) {
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
		tw.Write([]byte(body))
	}
	add("jq-1.8.2-1/desc", "%FILENAME%\njq-1.8.2-1-x86_64.pkg.tar.zst\n\n%NAME%\njq\n\n%VERSION%\n1.8.2-1\n\n"+
		"%DESC%\nJSON\n\n%CSIZE%\n213086\n\n%SHA256SUM%\nabc\n\n%DEPENDS%\nglibc\noniguruma>=6\n\n"+
		"%OPTDEPENDS%\nfoo: does things\n\n%PROVIDES%\nlibjq.so=1-64\n\n%LICENSE%\nMIT\nCustom\n\n")
	add("glibc-2.42-1/desc", "%NAME%\nglibc\n\n%VERSION%\n2.42-1\n\n%FILENAME%\nglibc.pkg.tar.zst\n\n")
	tw.Close()
	gz.Close()
	ps, err := ParseDB(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 2 {
		t.Fatalf("got %d", len(ps))
	}
	jq := ps[0]
	if jq.Name != "jq" || jq.Size != 213086 || jq.Checksum != "sha256:abc" || jq.License != "MIT Custom" {
		t.Fatalf("%+v", jq)
	}
	if len(jq.Depends) != 2 || jq.Depends[1][0].Version != "6" {
		t.Errorf("depends %v (optdepends must not be included)", jq.Depends)
	}
	if jq.Provides[0].Name != "libjq.so" || jq.Provides[0].Version != "1-64" {
		t.Errorf("provides %v", jq.Provides)
	}
}
