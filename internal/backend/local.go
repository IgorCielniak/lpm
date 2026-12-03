package backend

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"strings"

	"github.com/IgorCielniak/getod/internal/archive"
	"github.com/IgorCielniak/getod/internal/pkg"
)

// LocalReader is implemented by backends that can read the metadata a
// package file carries itself (name, version, dependencies), so that a
// package file from disk can be installed like one from the index.
type LocalReader interface {
	ReadPackage(file string) (*pkg.Package, error)
}

// packageExts maps file name endings to backends (longest first where they
// overlap).
var packageExts = []struct{ ext, backend string }{
	{".gpkg.tar", "gentoo"},
	{".deb", "deb"},
	{".rpm", "rpm"},
	{".apk", "apk"},
	{".xbps", "xbps"},
	{".pkg.tar.zst", "pacman"},
	{".pkg.tar.xz", "pacman"},
	{".pkg.tar.gz", "pacman"},
	{".pkg.tar.bz2", "pacman"},
	{".pkg.tar", "pacman"},
}

// FormatByName returns the backend whose package files end like name, or "".
func FormatByName(name string) string {
	low := strings.ToLower(name)
	for _, e := range packageExts {
		if strings.HasSuffix(low, e.ext) {
			return e.backend
		}
	}
	return ""
}

// DetectFormat returns the backend that handles the package file at path:
// by its magic bytes where they are unambiguous, else by its name, else by
// the first member of the (compressed) tar it contains. "" if unknown.
func DetectFormat(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	head := make([]byte, 512)
	n, _ := io.ReadFull(f, head)
	head = head[:n]
	if b := formatByMagic(head); b != "" {
		return b
	}
	if b := FormatByName(path); b != "" {
		return b
	}
	// compressed tar without a telling name: pacman packages start with
	// .PKGINFO, xbps packages with props.plist / files.plist, apk with
	// .SIGN.* or .PKGINFO inside gzip
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return ""
	}
	dr, err := archive.Decompress(f)
	if err != nil {
		return ""
	}
	defer dr.Close()
	tr := tar.NewReader(dr)
	for i := 0; i < 4; i++ {
		h, err := tr.Next()
		if err != nil {
			break
		}
		name := strings.TrimPrefix(h.Name, "./")
		switch {
		case name == ".PKGINFO" && bytes.HasPrefix(head, []byte{0x1f, 0x8b}):
			// both formats have one; makepkg's names the package base
			info, _ := io.ReadAll(io.LimitReader(tr, 64*1024))
			if bytes.Contains(info, []byte("\npkgbase = ")) || bytes.Contains(info, []byte("makepkg")) {
				return "pacman"
			}
			return "apk"
		case name == ".PKGINFO", name == ".BUILDINFO", name == ".MTREE":
			return "pacman"
		case strings.HasPrefix(name, ".SIGN."):
			return "apk"
		case name == "props.plist", name == "files.plist":
			return "xbps"
		}
	}
	return ""
}

// formatByMagic recognises formats with their own container magic.
func formatByMagic(head []byte) string {
	switch {
	case bytes.HasPrefix(head, []byte("!<arch>\ndebian-binary")):
		return "deb"
	case bytes.HasPrefix(head, []byte{0xed, 0xab, 0xee, 0xdb}):
		return "rpm"
	case len(head) >= 262 && string(head[257:262]) == "ustar":
		// an uncompressed tar is a GPKG (its first member is "<name>/gpkg-1")
		if strings.Contains(string(head[:100]), "gpkg-1") {
			return "gentoo"
		}
	}
	return ""
}
