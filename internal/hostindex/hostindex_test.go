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
