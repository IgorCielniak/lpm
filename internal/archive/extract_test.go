package archive

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type member struct {
	name, link, body string
	typ              byte
}

func mkTar(t *testing.T, ms []member) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, m := range ms {
		h := &tar.Header{Name: m.name, Linkname: m.link, Typeflag: m.typ, Mode: 0o755, Size: int64(len(m.body))}
		if m.typ != tar.TypeReg {
			h.Size = 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if m.typ == tar.TypeReg {
			tw.Write([]byte(m.body))
		}
	}
	tw.Close()
	return &buf
}

func TestExtractConfined(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	outside := filepath.Join(dir, "outside")
	os.MkdirAll(outside, 0o755)
	x := &Extractor{Root: root}
	err := x.Tar(mkTar(t, []member{
		{name: "./usr/", typ: tar.TypeDir},
		{name: "./usr/bin/", typ: tar.TypeDir},
		{name: "bin", link: "usr/bin", typ: tar.TypeSymlink},       // usrmerge
		{name: "bin/tool", body: "hi", typ: tar.TypeReg},           // written through symlink
		{name: "../../outside/pwned", body: "x", typ: tar.TypeReg}, // traversal
		{name: "etc/escape", link: outside, typ: tar.TypeSymlink},  // absolute link to host dir
		{name: "etc/escape/pwned2", body: "x", typ: tar.TypeReg},   // write through it
		{name: "usr/bin/hard", link: "bin/tool", typ: tar.TypeLink},
	}), nil)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(root, "usr/bin/tool")); err != nil || string(b) != "hi" {
		t.Fatalf("file through usrmerge link: %v %q", err, b)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "usr/bin/hard")); string(b) != "hi" {
		t.Fatal("hardlink not created")
	}
	ents, _ := os.ReadDir(outside)
	if len(ents) != 0 {
		t.Fatalf("extraction escaped the root: %v", ents)
	}
	if _, err := os.Stat(filepath.Join(root, outside, "pwned2")); err != nil {
		t.Fatalf("absolute symlink should be re-rooted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "outside/pwned")); err != nil {
		t.Fatalf("traversal should be clamped inside root: %v", err)
	}
}

func TestResolveAll(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "usr/lib"), 0o755)
	os.WriteFile(filepath.Join(root, "usr/lib/ld.so"), []byte("x"), 0o755)
	os.Symlink("usr/lib", filepath.Join(root, "lib"))
	os.Symlink("/lib/ld.so", filepath.Join(root, "usr/lib/ld-link"))
	os.Symlink("../../../../../etc/passwd", filepath.Join(root, "usr/lib/evil"))
	p, err := ResolveAll(root, "lib/ld-link")
	if err != nil || p != filepath.Join(root, "usr/lib/ld.so") {
		t.Fatalf("got %q %v", p, err)
	}
	p, err = ResolveAll(root, "usr/lib/evil")
	if err != nil || !strings.HasPrefix(p, root) {
		t.Fatalf("relative escape not confined: %q %v", p, err)
	}
	os.Symlink("loop", filepath.Join(root, "loop"))
	if _, err := ResolveAll(root, "loop"); err == nil {
		t.Fatal("symlink loop not detected")
	}
}

func TestClean(t *testing.T) {
	for in, want := range map[string]string{
		"./usr/bin/x": "usr/bin/x", "/etc/../etc/a": "etc/a", "../../x": "x", "./": "", ".": "",
	} {
		if got := Clean(in); got != want {
			t.Errorf("Clean(%q)=%q want %q", in, got, want)
		}
	}
}

func TestAr(t *testing.T) {
	var buf bytes.Buffer
	buf.WriteString("!<arch>\n")
	add := func(name, body string) {
		hdr := name + strings.Repeat(" ", 16-len(name)) + strings.Repeat(" ", 32)
		size := []byte(strings.Repeat(" ", 10))
		copy(size, []byte(itoa(len(body))))
		buf.WriteString(hdr + string(size) + "`\n" + body)
		if len(body)%2 == 1 {
			buf.WriteByte('\n')
		}
	}
	add("debian-binary", "2.0\n")
	add("control.tar", "abc")
	add("data.tar", "hello")
	var names []string
	var bodies []string
	err := ReadAr(&buf, func(e *ArEntry) error {
		names = append(names, e.Name)
		b := new(bytes.Buffer)
		b.ReadFrom(e.Data)
		bodies = append(bodies, b.String())
		return nil
	})
	if err != nil || strings.Join(names, ",") != "debian-binary,control.tar,data.tar" || bodies[2] != "hello" {
		t.Fatalf("%v %v %v", err, names, bodies)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func TestHardlinkCopyFallbackConfined(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	secret := filepath.Join(dir, "secret")
	os.WriteFile(secret, []byte("host secret"), 0o600)
	x := &Extractor{Root: root}
	// a symlink to a host path, then a hardlink to that symlink
	if err := x.Add("evil", 0o777, tar.TypeSymlink, secret, nil); err != nil {
		t.Fatal(err)
	}
	x.Add("copy", 0o644, tar.TypeLink, "evil", nil) // may succeed as a link to the symlink itself
	if b, err := os.ReadFile(filepath.Join(root, "copy")); err == nil && string(b) == "host secret" {
		if fi, _ := os.Lstat(filepath.Join(root, "copy")); fi.Mode()&os.ModeSymlink == 0 {
			t.Fatal("host file content copied into the root")
		}
	}
}

func TestKeepTimes(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	old := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, name := range []string{"src/Makefile.in", "src/Makefile.am"} {
		tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: 1, ModTime: old})
		tw.Write([]byte("x"))
		old = old.Add(-time.Hour) // Makefile.am is older, as in a release tarball
	}
	tw.Close()
	dir := t.TempDir()
	x := &Extractor{Root: dir, KeepTimes: true}
	if err := x.Tar(bytes.NewReader(buf.Bytes()), nil); err != nil {
		t.Fatal(err)
	}
	in, _ := os.Stat(filepath.Join(dir, "src/Makefile.in"))
	am, _ := os.Stat(filepath.Join(dir, "src/Makefile.am"))
	if !in.ModTime().Equal(time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)) || !am.ModTime().Before(in.ModTime()) {
		t.Errorf("times: in %v am %v", in.ModTime(), am.ModTime())
	}
}
