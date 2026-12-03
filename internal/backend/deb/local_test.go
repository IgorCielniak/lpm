package deb

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/IgorCielniak/getod/internal/backend"
)

func tgz(t *testing.T, files map[string]string) []byte {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	tw := tar.NewWriter(z)
	for n, c := range files {
		tw.WriteHeader(&tar.Header{Name: n, Mode: 0o644, Size: int64(len(c)), Typeflag: tar.TypeReg})
		tw.Write([]byte(c))
	}
	tw.Close()
	z.Close()
	return b.Bytes()
}

func arMember(name string, data []byte) []byte {
	h := fmt.Sprintf("%-16s%-12s%-6s%-6s%-8s%-10d`\n", name, "0", "0", "0", "100644", len(data))
	out := append([]byte(h), data...)
	if len(data)%2 == 1 {
		out = append(out, '\n')
	}
	return out
}

func TestReadPackage(t *testing.T) {
	control := "Package: hello\nVersion: 2.10-3\nArchitecture: amd64\nInstalled-Size: 280\n" +
		"Depends: libc6 (>= 2.34)\nProvides: hello-world\nDescription: say hello\n more text\n"
	deb := []byte("!<arch>\n")
	deb = append(deb, arMember("debian-binary", []byte("2.0\n"))...)
	deb = append(deb, arMember("control.tar.gz", tgz(t, map[string]string{"./control": control}))...)
	deb = append(deb, arMember("data.tar.gz", tgz(t, map[string]string{"./usr/bin/hello": "x"}))...)
	f := filepath.Join(t.TempDir(), "hello_2.10-3_amd64.deb")
	if err := os.WriteFile(f, deb, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := backend.DetectFormat(f); got != "deb" {
		t.Fatalf("DetectFormat = %q", got)
	}
	p, err := Backend{}.ReadPackage(f)
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "hello" || p.Version != "2.10-3" || p.Arch != "amd64" || p.InstalledSize != 280*1024 ||
		p.Description != "say hello" || len(p.Depends) != 1 || p.Depends[0][0].Name != "libc6" ||
		len(p.Provides) != 1 || p.Size != int64(len(deb)) || p.Filename != filepath.Base(f) {
		t.Fatalf("unexpected package %+v", p)
	}
}
