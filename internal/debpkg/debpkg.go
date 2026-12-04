// Package debpkg writes Debian binary packages (.deb) from a staged file tree,
// for software lpm builds from source and hands to the host's dpkg/apt.
//
// The archive is written directly (ar + control.tar.gz + data.tar.gz) so it
// does not depend on dpkg-deb: every file is owned by root, files under /etc
// are conffiles, md5sums are generated, and maintainer scripts reload systemd
// and the dynamic linker cache when the package ships units or libraries.
package debpkg

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/md5"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"sort"
	"strings"
	"time"
)

// Control holds the fields of the package's control file.
type Control struct {
	Package    string
	Version    string
	Arch       string
	Maintainer string
	Section    string
	Homepage   string
	Summary    string   // one line
	Long       []string // extended description lines
	Depends    []string // package names or "name (>= v)" relations
}

// Result describes a written package.
type Result struct {
	Path      string
	Files     []string // absolute paths the package installs (regular files and links)
	Conffiles []string
	SizeKiB   int64
	Systemd   bool // ships systemd units
	Libs      bool // ships shared libraries in linker directories
}

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]+$`)

// ValidName reports whether s is a valid Debian package name.
func ValidName(s string) bool { return nameRe.MatchString(s) }

// SanitizeName turns a project name into a Debian package name: lower case,
// characters outside [a-z0-9+.-] become '-', at least two characters.
func SanitizeName(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '+', r == '.', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-.+")
	for len(out) < 2 {
		out += "0"
	}
	if out[0] < 'a' && (out[0] < '0' || out[0] > '9') {
		out = "x" + out
	}
	return out
}

var verClean = regexp.MustCompile(`[^A-Za-z0-9.+~]`)

// Version turns a release tag or a "branch@sha" revision into a Debian
// version with an lpm revision: v1.5.0 → 1.5.0-0lpm1, release-2.1 → 2.1-0lpm1,
// main@abc1234 → 0~git20261204.abc1234-0lpm1 (sorts below any release).
func Version(ref string, now time.Time) string {
	date := now.UTC().Format("20060102")
	if _, sha, ok := strings.Cut(ref, "@"); ok && sha != "" {
		return "0~git" + date + "." + verClean.ReplaceAllString(sha, "") + "-0lpm1"
	}
	v := ref
	// drop a non-numeric prefix: v1.2, release-1.2, ly-1.5.0
	if i := strings.IndexFunc(v, isDigit); i > 0 {
		v = v[i:]
	}
	v = strings.ReplaceAll(v, "-", "~") // upstream pre-releases (1.5.0-rc1) sort before the release
	v = strings.Trim(verClean.ReplaceAllString(v, "."), ".")
	if v == "" || !isDigit(rune(v[0])) {
		if v == "" {
			v = "0~" + date
		} else {
			v = "0~" + date + "." + v
		}
	}
	return v + "-0lpm1"
}

func isDigit(r rune) bool { return r >= '0' && r <= '9' }

// Arch is the Debian architecture name of this machine.
func Arch() string {
	switch goruntime.GOARCH {
	case "386":
		return "i386"
	case "arm":
		return "armhf"
	case "ppc64le":
		return "ppc64el"
	}
	return goruntime.GOARCH // amd64, arm64, riscv64, s390x
}

// FileName is the conventional file name of the package.
func (c *Control) FileName() string {
	v := c.Version
	if _, after, ok := strings.Cut(v, ":"); ok {
		v = after
	}
	return c.Package + "_" + v + "_" + c.Arch + ".deb"
}

func (c *Control) validate() error {
	if !ValidName(c.Package) {
		return fmt.Errorf("invalid package name %q", c.Package)
	}
	if c.Version == "" || c.Version[0] < '0' || c.Version[0] > '9' {
		return fmt.Errorf("invalid version %q (must start with a digit)", c.Version)
	}
	if c.Arch == "" {
		return errors.New("no architecture")
	}
	for _, f := range append([]string{c.Version, c.Arch, c.Maintainer, c.Section, c.Homepage, c.Summary}, append(c.Long, c.Depends...)...) {
		if strings.ContainsAny(f, "\n\r") {
			return fmt.Errorf("control field contains a newline: %q", f)
		}
	}
	return nil
}

// Text renders the control file.
func (c *Control) Text(installedKiB int64) string {
	var b strings.Builder
	w := func(k, v string) {
		if v != "" {
			fmt.Fprintf(&b, "%s: %s\n", k, v)
		}
	}
	w("Package", c.Package)
	w("Version", c.Version)
	w("Architecture", c.Arch)
	m := c.Maintainer
	if m == "" {
		m = "lpm native build <root@localhost>"
	}
	w("Maintainer", m)
	w("Installed-Size", fmt.Sprint(installedKiB))
	w("Depends", strings.Join(uniq(c.Depends), ", "))
	sec := c.Section
	if sec == "" {
		sec = "misc"
	}
	w("Section", sec)
	w("Priority", "optional")
	w("Homepage", c.Homepage)
	sum := strings.TrimSpace(c.Summary)
	if sum == "" {
		sum = c.Package
	}
	w("Description", sum)
	for _, l := range c.Long {
		l = strings.TrimRight(l, " \t")
		if l == "" {
			l = "."
		}
		fmt.Fprintf(&b, " %s\n", l)
	}
	return b.String()
}

func uniq(l []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range l {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// libDirs are where the dynamic linker looks (a library there needs ldconfig).
var libDirs = []string{"lib", "lib64", "usr/lib", "usr/lib64", "usr/local/lib",
	"lib/x86_64-linux-gnu", "usr/lib/x86_64-linux-gnu", "lib/aarch64-linux-gnu", "usr/lib/aarch64-linux-gnu",
	"lib/i386-linux-gnu", "usr/lib/i386-linux-gnu", "lib/arm-linux-gnueabihf", "usr/lib/arm-linux-gnueabihf",
	"lib/riscv64-linux-gnu", "usr/lib/riscv64-linux-gnu"}

type entry struct {
	rel  string // without leading ./ or /
	info fs.FileInfo
	link string
}

// Build writes the package for the tree at stage to out. The tree must not
// contain a DEBIAN directory; devices, sockets and pipes are refused.
func Build(stage string, c Control, out string) (*Result, error) {
	if err := c.validate(); err != nil {
		return nil, err
	}
	var ents []entry
	err := filepath.WalkDir(stage, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(stage, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if rel == "DEBIAN" || strings.HasPrefix(rel, "DEBIAN/") {
			return fmt.Errorf("the staged tree contains %s", rel)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		e := entry{rel: rel, info: info}
		switch {
		case info.Mode().IsDir(), info.Mode().IsRegular():
		case info.Mode()&fs.ModeSymlink != 0:
			if e.link, err = os.Readlink(p); err != nil {
				return err
			}
		default:
			return fmt.Errorf("%s: unsupported file type %s", rel, info.Mode().Type())
		}
		ents = append(ents, e)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(ents) == 0 {
		return nil, errors.New("nothing to package")
	}
	sort.Slice(ents, func(i, j int) bool { return ents[i].rel < ents[j].rel })

	res := &Result{Path: out}
	var md5s strings.Builder
	var size int64
	var data bytes.Buffer
	gw, _ := gzip.NewWriterLevel(&data, gzip.BestCompression)
	tw := tar.NewWriter(gw)
	mtime := time.Now().Truncate(time.Second)
	hdr := func(name string, mode int64, typ byte) *tar.Header {
		return &tar.Header{Name: name, Mode: mode, Typeflag: typ, Uid: 0, Gid: 0, Uname: "root", Gname: "root", ModTime: mtime, Format: tar.FormatGNU}
	}
	if err := tw.WriteHeader(hdr("./", 0o755, tar.TypeDir)); err != nil {
		return nil, err
	}
	for _, e := range ents {
		abs := "/" + e.rel
		perm := int64(e.info.Mode().Perm())
		if e.info.Mode()&fs.ModeSetuid != 0 {
			perm |= 0o4000
		}
		if e.info.Mode()&fs.ModeSetgid != 0 {
			perm |= 0o2000
		}
		if e.info.Mode()&fs.ModeSticky != 0 {
			perm |= 0o1000
		}
		switch {
		case e.info.IsDir():
			if err := tw.WriteHeader(hdr("./"+e.rel+"/", perm, tar.TypeDir)); err != nil {
				return nil, err
			}
			size += 1
		case e.link != "":
			h := hdr("./"+e.rel, 0o777, tar.TypeSymlink)
			h.Linkname = e.link
			if err := tw.WriteHeader(h); err != nil {
				return nil, err
			}
			res.Files = append(res.Files, abs)
			size += 1
		default:
			body, err := os.ReadFile(filepath.Join(stage, filepath.FromSlash(e.rel)))
			if err != nil {
				return nil, err
			}
			h := hdr("./"+e.rel, perm, tar.TypeReg)
			h.Size = int64(len(body))
			if err := tw.WriteHeader(h); err != nil {
				return nil, err
			}
			if _, err := tw.Write(body); err != nil {
				return nil, err
			}
			fmt.Fprintf(&md5s, "%x  %s\n", md5.Sum(body), e.rel)
			res.Files = append(res.Files, abs)
			size += (int64(len(body)) + 1023) / 1024
			if strings.HasPrefix(e.rel, "etc/") {
				res.Conffiles = append(res.Conffiles, abs)
			}
			if isUnit(e.rel) {
				res.Systemd = true
			}
			if isLib(e.rel) {
				res.Libs = true
			}
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, err
	}
	res.SizeKiB = size

	// control.tar.gz
	var ctl bytes.Buffer
	cgw, _ := gzip.NewWriterLevel(&ctl, gzip.BestCompression)
	ctw := tar.NewWriter(cgw)
	add := func(name, body string, mode int64) error {
		h := hdr("./"+name, mode, tar.TypeReg)
		h.Size = int64(len(body))
		if err := ctw.WriteHeader(h); err != nil {
			return err
		}
		_, err := io.WriteString(ctw, body)
		return err
	}
	if err := ctw.WriteHeader(hdr("./", 0o755, tar.TypeDir)); err != nil {
		return nil, err
	}
	files := []struct {
		name, body string
		mode       int64
	}{
		{"control", c.Text(res.SizeKiB), 0o644},
		{"md5sums", md5s.String(), 0o644},
	}
	if len(res.Conffiles) > 0 {
		files = append(files, struct {
			name, body string
			mode       int64
		}{"conffiles", strings.Join(res.Conffiles, "\n") + "\n", 0o644})
	}
	if post := maintScript(res, "configure"); post != "" {
		files = append(files, struct {
			name, body string
			mode       int64
		}{"postinst", post, 0o755})
	}
	if post := maintScript(res, "remove"); post != "" {
		files = append(files, struct {
			name, body string
			mode       int64
		}{"postrm", post, 0o755})
	}
	for _, f := range files {
		if err := add(f.name, f.body, f.mode); err != nil {
			return nil, err
		}
	}
	if err := ctw.Close(); err != nil {
		return nil, err
	}
	if err := cgw.Close(); err != nil {
		return nil, err
	}

	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return nil, err
	}
	tmp := out + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return nil, err
	}
	werr := writeAr(f, mtime, []arMember{
		{"debian-binary", []byte("2.0\n")},
		{"control.tar.gz", ctl.Bytes()},
		{"data.tar.gz", data.Bytes()},
	})
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		os.Remove(tmp)
		return nil, werr
	}
	return res, os.Rename(tmp, out)
}

func isUnit(rel string) bool {
	for _, d := range []string{"lib/systemd/system/", "usr/lib/systemd/system/", "etc/systemd/system/", "usr/lib/systemd/user/"} {
		if strings.HasPrefix(rel, d) {
			return true
		}
	}
	return false
}

func isLib(rel string) bool {
	dir, base := path.Split(rel)
	if !strings.Contains(base, ".so") {
		return false
	}
	dir = strings.TrimSuffix(dir, "/")
	for _, d := range libDirs {
		if dir == d {
			return true
		}
	}
	return false
}

// maintScript is the postinst ("configure") or postrm ("remove") script, or
// "" when the package needs none.
func maintScript(r *Result, when string) string {
	if !r.Systemd && !r.Libs {
		return ""
	}
	var b strings.Builder
	b.WriteString("#!/bin/sh\nset -e\n")
	if when == "configure" {
		b.WriteString(`if [ "$1" = configure ]; then` + "\n")
	} else {
		b.WriteString(`if [ "$1" = remove ] || [ "$1" = purge ]; then` + "\n")
	}
	if r.Libs {
		b.WriteString("\tldconfig || true\n")
	}
	if r.Systemd {
		b.WriteString("\tif [ -d /run/systemd/system ]; then systemctl daemon-reload || true; fi\n")
	}
	b.WriteString("fi\nexit 0\n")
	return b.String()
}

type arMember struct {
	name string
	body []byte
}

// writeAr writes a System V ar archive (the outer format of a .deb).
func writeAr(w io.Writer, mtime time.Time, members []arMember) error {
	if _, err := io.WriteString(w, "!<arch>\n"); err != nil {
		return err
	}
	for _, m := range members {
		if len(m.name) > 15 {
			return fmt.Errorf("ar member name too long: %s", m.name)
		}
		h := fmt.Sprintf("%-16s%-12d%-6d%-6d%-8o%-10d`\n", m.name, mtime.Unix(), 0, 0, 0o100644, len(m.body))
		if _, err := io.WriteString(w, h); err != nil {
			return err
		}
		if _, err := w.Write(m.body); err != nil {
			return err
		}
		if len(m.body)%2 == 1 {
			if _, err := w.Write([]byte{'\n'}); err != nil {
				return err
			}
		}
	}
	return nil
}
