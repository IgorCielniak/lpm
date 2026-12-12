package e2e

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/IgorCielniak/lpm/internal/blfs"
)

// TestSysAdoptArchiveContested: in one batch, a file two packages' archives
// have is neither's (shared.h), unless the others have it in a directory
// named after one (gcc's zlib/zlib.h: zlib's); a copy in test data is
// nobody's.
func TestSysAdoptArchiveContested(t *testing.T) {
	e := newEnv(t, "LPM_NATIVE=lfs")
	root := t.TempDir()
	e.vars = append(e.vars, "LPM_SYS_ROOT="+root)
	system := map[string]string{
		"/usr/include/zlib.h":    "zlib header\n",
		"/usr/include/shared.h":  "a header two projects carry\n",
		"/usr/include/gcconly.h": "gcc's own\n",
		"/usr/include/other.h":   "someone else's header\n",
	}
	for p, c := range system {
		os.MkdirAll(filepath.Dir(filepath.Join(root, p)), 0o755)
		os.WriteFile(filepath.Join(root, p), []byte(c), 0o644)
	}
	archives := map[string]map[string]string{
		"zlib": {"zlib-1.0/zlib.h": system["/usr/include/zlib.h"]},
		"gcc": {"gcc-1.0/zlib/zlib.h": system["/usr/include/zlib.h"], "gcc-1.0/include/shared.h": system["/usr/include/shared.h"],
			"gcc-1.0/include/gcconly.h": system["/usr/include/gcconly.h"]},
		"bin": {"bin-1.0/include/shared.h": system["/usr/include/shared.h"], "bin-1.0/test/data/other.h": system["/usr/include/other.h"],
			"bin-1.0/bin.h": "x\n"},
	}
	for name, members := range archives {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		tw := tar.NewWriter(zw)
		for n, c := range members {
			tw.WriteHeader(&tar.Header{Name: n, Mode: 0o644, Size: int64(len(c)), Typeflag: tar.TypeReg})
			tw.Write([]byte(c))
		}
		tw.Close()
		zw.Close()
		arc := filepath.Join(t.TempDir(), name+"-1.0.tar.gz")
		os.WriteFile(arc, buf.Bytes(), 0o644)
		sum := sha256.Sum256(buf.Bytes())
		rdir := filepath.Join(e.Root, "etc", "recipes", name)
		os.MkdirAll(rdir, 0o755)
		os.WriteFile(filepath.Join(rdir, "recipe.toml"), []byte("version = \"1.0\"\ncache = \""+arc+"\"\nsha256 = \""+hex.EncodeToString(sum[:])+"\"\ntarget = \"system\"\nverified = \"test\"\n"), 0o644)
	}
	for _, kind := range []string{"lfs", "blfs"} {
		os.MkdirAll(filepath.Join(e.Root, "cache", kind), 0o755)
		(&blfs.Book{Release: "1", Kind: kind, Parser: blfs.ParserVersion, Pkgs: map[string]*blfs.Package{}}).Save(filepath.Join(e.Root, "cache", kind, "index.gob.gz"))
	}
	os.MkdirAll(filepath.Join(root, "var/lib"), 0o755)
	out, _ := e.try("sys", "adopt", "--from", "archive", "zlib", "gcc", "bin")
	mustContain(t, out, "other packages' archives have too, left out")
	mustContain(t, e.run("sys", "files", "zlib"), "/usr/include/zlib.h")
	gcc := e.run("sys", "files", "gcc")
	mustContain(t, gcc, "/usr/include/gcconly.h")
	mustLack(t, gcc, "zlib.h")
	mustLack(t, gcc, "shared.h")
	if o, _ := e.try("sys", "owner", "/usr/include/shared.h", "/usr/include/other.h"); !bytes.Contains([]byte(o), []byte("no system package owns /usr/include/shared.h")) ||
		!bytes.Contains([]byte(o), []byte("no system package owns /usr/include/other.h")) {
		t.Errorf("owners:\n%s", o)
	}
}
