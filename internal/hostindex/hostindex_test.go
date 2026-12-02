package hostindex

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDpkgStatus(t *testing.T) {
	p := filepath.Join(t.TempDir(), "status")
	os.WriteFile(p, []byte("Package: a\nStatus: install ok installed\nVersion: 1\n\nPackage: b\nStatus: deinstall ok config-files\n\nPackage: c\nStatus: install ok not-installed\n\nPackage: d\nStatus: hold ok installed\n"), 0o644)
	set := dpkgStatus(p)
	if !set["a"] || set["b"] || set["c"] || !set["d"] {
		t.Fatalf("%v", set)
	}
}

func TestPacmanLocal(t *testing.T) {
	d := t.TempDir()
	for _, n := range []string{"linux-firmware-20250101.abc-1", "glibc-2.42-2", "python-requests-2.32.3-3"} {
		os.Mkdir(filepath.Join(d, n), 0o755)
	}
	os.WriteFile(filepath.Join(d, "ALPM_DB_VERSION"), []byte("9"), 0o644)
	set := pacmanLocal(d)
	if !set["linux-firmware"] || !set["glibc"] || !set["python-requests"] || len(set) != 3 {
		t.Fatalf("%v", set)
	}
}

func TestGlobAll(t *testing.T) {
	d := t.TempDir()
	for _, n := range []string{"a_Packages", "b_Packages.gz", "c_Sources", "d_Packages.xz"} {
		os.WriteFile(filepath.Join(d, n), nil, 0o644)
	}
	os.MkdirAll(filepath.Join(d, "r1", "repodata"), 0o755)
	os.WriteFile(filepath.Join(d, "r1", "repodata", "x-primary.xml.zst"), nil, 0o644)
	got := globAll([]string{d + "/*_Packages", d + "/*_Packages.gz", d + "/*_Packages.xz", d + "/*/repodata/*primary.xml*", "/nonexistent/*"})
	want := []string{d + "/a_Packages", d + "/b_Packages.gz", d + "/d_Packages.xz", d + "/r1/repodata/x-primary.xml.zst"}
	if len(got) != len(want) {
		t.Fatalf("%v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%v", got)
		}
	}
}
