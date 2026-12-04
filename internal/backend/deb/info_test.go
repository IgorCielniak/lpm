package deb

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/IgorCielniak/lpm/internal/archive"
	"github.com/IgorCielniak/lpm/internal/backend"
	"github.com/IgorCielniak/lpm/internal/pkg"
)

// TestExtractKeepsInfoFiles: the control members dpkg keeps in
// /var/lib/dpkg/info (scripts, debconf templates and config) are written
// there and belong to the package; md5sums and control are not.
func TestExtractKeepsInfoFiles(t *testing.T) {
	ctl := tgz(t, map[string]string{
		"./control":   "Package: cacert\nVersion: 1\nArchitecture: all\n",
		"./postinst":  "#!/bin/sh\n. /usr/share/debconf/confmodule\n",
		"./config":    "#!/bin/sh\n",
		"./templates": "Template: cacert/q\nType: boolean\n",
		"./md5sums":   "x  usr/share/x\n",
	})
	data := tgz(t, map[string]string{"./usr/share/x": "x"})
	deb := append([]byte("!<arch>\n"), arMember("debian-binary", []byte("2.0\n"))...)
	deb = append(deb, arMember("control.tar.gz", ctl)...)
	deb = append(deb, arMember("data.tar.gz", data)...)
	file := filepath.Join(t.TempDir(), "cacert.deb")
	os.WriteFile(file, deb, 0o644)

	for _, tc := range []struct {
		p    *pkg.Package
		name string
	}{
		{&pkg.Package{Name: "cacert", Version: "1", Arch: "all"}, "cacert"},
		{&pkg.Package{Name: "cacert", Version: "1", Arch: "amd64", MultiArch: "same"}, "cacert:amd64"},
	} {
		root := t.TempDir()
		ex, err := Backend{}.Extract(&backend.Env{}, nil, tc.p, file, root)
		if err != nil {
			t.Fatal(err)
		}
		var paths []string
		for _, e := range ex.Entries {
			if e.Kind == archive.KFile {
				paths = append(paths, e.Path)
			}
		}
		info := "var/lib/dpkg/info/" + tc.name
		for _, want := range []string{"usr/share/x", info + ".postinst", info + ".config", info + ".templates"} {
			if !slices.Contains(paths, want) {
				t.Errorf("%s: %s not extracted (%v)", tc.name, want, paths)
			}
		}
		for _, bad := range []string{info + ".md5sums", info + ".control"} {
			if slices.Contains(paths, bad) {
				t.Errorf("%s: %s extracted", tc.name, bad)
			}
		}
		fi, err := os.Stat(filepath.Join(root, info+".postinst"))
		if err != nil || fi.Mode().Perm()&0o100 == 0 {
			t.Errorf("%s: postinst not executable: %v", tc.name, err)
		}
		if len(ex.Scripts) != 1 || ex.Scripts[0].Phase != "post-install" {
			t.Errorf("scripts %+v", ex.Scripts)
		}
	}
}
