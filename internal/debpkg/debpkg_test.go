package debpkg

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/IgorCielniak/lpm/internal/archive"
)

func TestSanitizeName(t *testing.T) {
	for in, want := range map[string]string{
		"ly":         "ly",
		"Ly":         "ly",
		"my_tool":    "my-tool",
		"x":          "x0",
		"Foo.Bar+2":  "foo.bar+2",
		"--weird--":  "weird",
		"rust_hello": "rust-hello",
	} {
		if got := SanitizeName(in); got != want {
			t.Errorf("SanitizeName(%q) = %q, want %q", in, got, want)
		}
		if !ValidName(SanitizeName(in)) {
			t.Errorf("SanitizeName(%q) = %q is not a valid name", in, SanitizeName(in))
		}
	}
}

func TestVersion(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	for in, want := range map[string]string{
		"v1.5.0":            "1.5.0-0lpm1",
		"1.5.0":             "1.5.0-0lpm1",
		"release-2.1":       "2.1-0lpm1",
		"v1.5.0-rc1":        "1.5.0~rc1-0lpm1",
		"main@abc1234":      "0~git20261204.abc1234-0lpm1",
		"nightly":           "0~20261204.nightly-0lpm1",
		"":                  "0~20261204-0lpm1",
		"v2.0_beta/1":       "2.0.beta.1-0lpm1",
		"ly-1.5.0":          "1.5.0-0lpm1",
		"20261201":          "20261201-0lpm1",
		"trunk@0123456789a": "0~git20261204.0123456789a-0lpm1",
	} {
		if got := Version(in, now); got != want {
			t.Errorf("Version(%q) = %q, want %q", in, got, want)
		}
	}
}

// writeStage creates a tree with a program, a link, a library, a unit and a
// config file.
func writeStage(t *testing.T) string {
	t.Helper()
	st := t.TempDir()
	files := map[string]struct {
		body string
		mode os.FileMode
	}{
		"usr/bin/hello":                         {"#!/bin/sh\necho hi\n", 0o755},
		"usr/lib/libhello.so.1":                 {"not really a library", 0o644},
		"usr/lib/systemd/system/hello@.service": {"[Service]\nExecStart=/usr/bin/hello\n", 0o644},
		"etc/hello/config.ini":                  {"greeting = hi\n", 0o644},
		"usr/share/doc/hello/README":            {"odd", 0o644}, // odd size: ar padding
	}
	for p, f := range files {
		full := filepath.Join(st, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(f.body), f.mode); err != nil {
			t.Fatal(err)
		}
		os.Chmod(full, f.mode)
	}
	if err := os.Symlink("hello", filepath.Join(st, "usr/bin/hi")); err != nil {
		t.Fatal(err)
	}
	return st
}

func readTarGz(t *testing.T, b []byte) map[string]*tar.Header {
	t.Helper()
	gr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gr)
	out := map[string]*tar.Header{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		out[h.Name] = h
	}
	return out
}

func tarFile(t *testing.T, b []byte, name string) string {
	t.Helper()
	m, err := archive.ReadTarFiles(mustGunzip(t, b), func(n string) bool { return n == name })
	if err != nil {
		t.Fatal(err)
	}
	return string(m[name])
}

func mustGunzip(t *testing.T, b []byte) io.Reader {
	t.Helper()
	gr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return gr
}

func TestBuild(t *testing.T) {
	st := writeStage(t)
	out := filepath.Join(t.TempDir(), "hello_1.0-0lpm1_amd64.deb")
	c := Control{Package: "hello", Version: "1.0-0lpm1", Arch: "amd64", Homepage: "https://example.org/hello",
		Summary: "says hi", Long: []string{"Built from source by lpm.", "", "Second paragraph."},
		Depends: []string{"libc6", "libpam0g", "libc6"}}
	res, err := Build(st, c, out)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Systemd || !res.Libs {
		t.Errorf("systemd=%v libs=%v, want both", res.Systemd, res.Libs)
	}
	if len(res.Conffiles) != 1 || res.Conffiles[0] != "/etc/hello/config.ini" {
		t.Errorf("conffiles %v", res.Conffiles)
	}
	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	members := map[string][]byte{}
	var order []string
	if err := archive.ReadAr(f, func(e *archive.ArEntry) error {
		b, err := io.ReadAll(e.Data)
		members[e.Name] = b
		order = append(order, e.Name)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(order, ",") != "debian-binary,control.tar.gz,data.tar.gz" {
		t.Fatalf("members %v", order)
	}
	if string(members["debian-binary"]) != "2.0\n" {
		t.Errorf("debian-binary %q", members["debian-binary"])
	}
	ctl := tarFile(t, members["control.tar.gz"], "control")
	for _, want := range []string{"Package: hello\n", "Version: 1.0-0lpm1\n", "Architecture: amd64\n",
		"Depends: libc6, libpam0g\n", "Description: says hi\n Built from source by lpm.\n .\n Second paragraph.\n",
		"Homepage: https://example.org/hello\n", "Installed-Size: "} {
		if !strings.Contains(ctl, want) {
			t.Errorf("control lacks %q:\n%s", want, ctl)
		}
	}
	if got := tarFile(t, members["control.tar.gz"], "conffiles"); got != "/etc/hello/config.ini\n" {
		t.Errorf("conffiles file %q", got)
	}
	post := tarFile(t, members["control.tar.gz"], "postinst")
	if !strings.Contains(post, "ldconfig") || !strings.Contains(post, "daemon-reload") {
		t.Errorf("postinst:\n%s", post)
	}
	if md5s := tarFile(t, members["control.tar.gz"], "md5sums"); !strings.Contains(md5s, "  usr/bin/hello\n") || strings.Contains(md5s, "usr/bin/hi\n") {
		t.Errorf("md5sums:\n%s", md5s)
	}
	data := readTarGz(t, members["data.tar.gz"])
	h := data["./usr/bin/hello"]
	if h == nil || h.Mode&0o777 != 0o755 || h.Uid != 0 || h.Uname != "root" {
		t.Errorf("usr/bin/hello header %+v", h)
	}
	if l := data["./usr/bin/hi"]; l == nil || l.Typeflag != tar.TypeSymlink || l.Linkname != "hello" {
		t.Errorf("link %+v", l)
	}
	if d := data["./usr/share/doc/hello/"]; d == nil || d.Typeflag != tar.TypeDir {
		t.Errorf("directory entry missing")
	}

	// the real tools agree, where they exist
	if _, err := exec.LookPath("dpkg-deb"); err == nil {
		if b, err := exec.Command("dpkg-deb", "--info", out).CombinedOutput(); err != nil {
			t.Fatalf("dpkg-deb --info: %v\n%s", err, b)
		}
		b, err := exec.Command("dpkg-deb", "--contents", out).CombinedOutput()
		if err != nil || !strings.Contains(string(b), "root/root") || !strings.Contains(string(b), "./usr/bin/hi -> hello") {
			t.Fatalf("dpkg-deb --contents: %v\n%s", err, b)
		}
		b, err = exec.Command("dpkg-deb", "--field", out, "Package", "Depends").CombinedOutput()
		if err != nil || !strings.Contains(string(b), "Depends: libc6, libpam0g") {
			t.Fatalf("dpkg-deb --field: %v\n%s", err, b)
		}
		x := t.TempDir()
		if b, err := exec.Command("dpkg-deb", "-x", out, x).CombinedOutput(); err != nil {
			t.Fatalf("dpkg-deb -x: %v\n%s", err, b)
		}
		if b, _ := os.ReadFile(filepath.Join(x, "etc/hello/config.ini")); string(b) != "greeting = hi\n" {
			t.Errorf("extracted config %q", b)
		}
	}
}

func TestBuildNoScripts(t *testing.T) {
	st := t.TempDir()
	os.MkdirAll(filepath.Join(st, "usr/bin"), 0o755)
	os.WriteFile(filepath.Join(st, "usr/bin/tool"), []byte("x"), 0o755)
	out := filepath.Join(t.TempDir(), "t.deb")
	res, err := Build(st, Control{Package: "tool", Version: "1-0lpm1", Arch: "amd64"}, out)
	if err != nil {
		t.Fatal(err)
	}
	if res.Systemd || res.Libs || len(res.Conffiles) != 0 {
		t.Errorf("%+v", res)
	}
	f, _ := os.Open(out)
	defer f.Close()
	archive.ReadAr(f, func(e *archive.ArEntry) error {
		if e.Name == "control.tar.gz" {
			b, _ := io.ReadAll(e.Data)
			for n := range readTarGz(t, b) {
				if n == "./postinst" || n == "./postrm" || n == "./conffiles" {
					t.Errorf("unexpected %s", n)
				}
			}
		}
		return nil
	})
}

func TestBuildRefuses(t *testing.T) {
	good := Control{Package: "ok", Version: "1-0lpm1", Arch: "amd64"}
	// a DEBIAN directory in the tree
	st := t.TempDir()
	os.MkdirAll(filepath.Join(st, "DEBIAN"), 0o755)
	os.WriteFile(filepath.Join(st, "DEBIAN/postinst"), []byte("rm -rf /"), 0o755)
	if _, err := Build(st, good, filepath.Join(t.TempDir(), "x.deb")); err == nil {
		t.Error("packaged a tree with DEBIAN/")
	}
	// a FIFO
	st = t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(st, "pipe"), 0o644); err == nil {
		if _, err := Build(st, good, filepath.Join(t.TempDir(), "x.deb")); err == nil {
			t.Error("packaged a FIFO")
		}
	}
	// empty tree, bad name, bad version, newline injection
	if _, err := Build(t.TempDir(), good, filepath.Join(t.TempDir(), "x.deb")); err == nil {
		t.Error("packaged an empty tree")
	}
	st = writeStage(t)
	for _, c := range []Control{
		{Package: "Bad_Name", Version: "1", Arch: "amd64"},
		{Package: "ok", Version: "v1", Arch: "amd64"},
		{Package: "ok", Version: "1", Arch: ""},
		{Package: "ok", Version: "1", Arch: "amd64", Summary: "x\nPackage: evil"},
		{Package: "ok", Version: "1", Arch: "amd64", Depends: []string{"a\nPre-Depends: evil"}},
	} {
		if _, err := Build(st, c, filepath.Join(t.TempDir(), "x.deb")); err == nil {
			t.Errorf("accepted %+v", c)
		}
	}
}

func TestFileName(t *testing.T) {
	c := Control{Package: "ly", Version: "1:1.5.0-0lpm1", Arch: "amd64"}
	if got := c.FileName(); got != "ly_1.5.0-0lpm1_amd64.deb" {
		t.Errorf("FileName %q", got)
	}
}
