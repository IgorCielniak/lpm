package gentoorepo

import (
	"archive/tar"
	"crypto/sha512"
	"encoding/hex"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"golang.org/x/crypto/blake2b"
)

func sums(data string) (string, string) {
	b := blake2b.Sum512([]byte(data))
	s := sha512.Sum512([]byte(data))
	return hex.EncodeToString(b[:]), hex.EncodeToString(s[:])
}

func snapshot(t *testing.T, files map[string]string) string {
	p := filepath.Join(t.TempDir(), "snap.tar")
	f, _ := os.Create(p)
	tw := tar.NewWriter(f)
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names) // like a real snapshot: a directory's files are together
	for _, name := range names {
		body := files[name]
		tw.WriteHeader(&tar.Header{Name: "gentoo-20261210/" + name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))})
		tw.Write([]byte(body))
	}
	tw.Close()
	f.Close()
	return p
}

func TestIndexSourcesPatches(t *testing.T) {
	b2, s5 := sums("tarball")
	ebuild := "EAPI=8\nPATCHES=(\n\t\"${FILESDIR}\"/${PN}-1.0-fix.patch # comment\n\t\"${FILESDIR}\"/${P}-gcc16.patch\n)\nsrc_prepare() {\n\teapply \"${FILESDIR}\"/extra-${PV}.diff\n\tuse foo && eapply \"${FILESDIR}\"/*.patch\n}\n"
	tb := snapshot(t, map[string]string{
		"metadata/md5-cache/app-misc/tool-1.2":    "DESCRIPTION=A tool\nKEYWORDS=amd64 x86\nIUSE=+bundled doc\nINHERIT=meson toolchain-funcs\nSRC_URI=mirror://gnu/tool/tool-1.2.tar.xz doc? ( https://x.org/doc.tar.gz ) bundled? ( https://x.org/lib.tar.gz -> tool-lib.tar.gz ) amd64? ( https://x.org/amd64.bin ) !bundled? ( https://x.org/nope.tar )\nDEPEND=>=dev-libs/foo-1.2:= virtual/pkgconfig !app-misc/old bar? ( sys-libs/zlib[static-libs?] )\n",
		"metadata/md5-cache/app-misc/tool-1.3-r1": "DESCRIPTION=A newer tool\nKEYWORDS=~amd64\nSRC_URI=https://x.org/tool-1.3.tar.xz\n",
		"app-misc/tool/Manifest":                  "DIST tool-1.2.tar.xz 7 BLAKE2B " + b2 + " SHA512 " + s5 + "\nDIST tool-lib.tar.gz 1 BLAKE2B aa SHA512 bb\nDIST amd64.bin 1 BLAKE2B aa SHA512 bb\nDIST tool-1.3.tar.xz 1 BLAKE2B aa SHA512 bb\nEBUILD tool-1.2.ebuild 3 BLAKE2B cc SHA512 dd\n",
		"app-misc/tool/tool-1.2.ebuild":           ebuild,
		"app-misc/tool/files/fix.patch":           "x",
		"app-misc/zzz/Manifest":                   "",
		"profiles/thirdpartymirrors":              "gnu\thttps://ftp.gnu.org/gnu/ https://mirror.example/gnu/\n",
		"metadata/timestamp.chk":                  "Fri, 11 Dec 2026 00:45:00 +0000\n",
	})
	ix, err := Build(tb)
	if err != nil {
		t.Fatal(err)
	}
	p, err := ix.Find("tool")
	if err != nil || p.Atom() != "app-misc/tool" || p.Desc != "A newer tool" || ix.Top != "gentoo-20261210" || ix.Pkgs["app-misc/zzz"] != nil {
		t.Fatalf("%+v %v", p, err)
	}
	e, err := p.Best("amd64", "", false)
	if err != nil || e.PV != "1.2" || e.System() != "meson" {
		t.Fatalf("best %+v %v", e, err)
	}
	if e, _ := p.Best("amd64", "", true); e.PV != "1.3-r1" {
		t.Errorf("testing best %s", e.PV)
	}
	if _, err := p.Best("arm64", "", false); err == nil {
		t.Error("arm64 has no keyword")
	}
	if e, err := p.Best("arm64", "1.3-r1", false); err != nil || e.PV != "1.3-r1" {
		t.Errorf("explicit version: %v", err)
	}
	src, err := ix.Sources(p, e, e.Enabled("amd64"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range src {
		names = append(names, s.Name)
	}
	if strings.Join(names, " ") != "tool-1.2.tar.xz tool-lib.tar.gz amd64.bin" {
		t.Errorf("sources %v", names)
	}
	if src[0].URLs[0] != "https://ftp.gnu.org/gnu/tool/tool-1.2.tar.xz" || src[0].URLs[1] != "https://mirror.example/gnu/tool/tool-1.2.tar.xz" ||
		!strings.HasPrefix(src[0].URLs[2], DistfilesMirror+"/") {
		t.Errorf("urls %v", src[0].URLs)
	}
	if d := strings.Join(e.Deps(), " "); d != "dev-libs/foo sys-libs/zlib virtual/pkgconfig" {
		t.Errorf("deps %s", d)
	}
	dl := filepath.Join(t.TempDir(), "tool-1.2.tar.xz")
	os.WriteFile(dl, []byte("tarball"), 0o644)
	if err := VerifyDist(dl, src[0].Dist); err != nil {
		t.Error(err)
	}
	os.WriteFile(dl, []byte("tarbalL"), 0o644)
	if err := VerifyDist(dl, src[0].Dist); err == nil {
		t.Error("a changed file verified")
	}
	patches, skipped := Patches(ebuild, "tool", "1.2")
	if strings.Join(patches, " ") != "tool-1.0-fix.patch tool-1.2-gcc16.patch extra-1.2.diff" || len(skipped) != 1 {
		t.Errorf("patches %v skipped %v", patches, skipped)
	}
	dest := t.TempDir()
	if err := ExtractPackage(tb, ix.Top, "app-misc/tool", dest); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dest, "files/fix.patch")); err != nil {
		t.Error(err)
	}
	if err := ExtractPackage(tb, ix.Top, "app-misc/none", dest); err == nil {
		t.Error("extracted a missing package")
	}
	saved := filepath.Join(t.TempDir(), "ix")
	if err := ix.Save(saved); err != nil {
		t.Fatal(err)
	}
	if ix2, err := Load(saved); err != nil || len(ix2.Pkgs) != 1 || ix2.Mirrors["gnu"][1] != "https://mirror.example/gnu/" {
		t.Errorf("load: %v", err)
	}
	if r := ix.Search([]string{"newer"}); len(r) != 1 {
		t.Errorf("search %v", r)
	}
}
