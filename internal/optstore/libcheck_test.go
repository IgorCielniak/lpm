package optstore

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// With a staging root, the system's own loader directories are searched too: on
// Debian the C library is in /lib/x86_64-linux-gnu, which only /etc/ld.so.conf names.
func TestLoaderDirsStagingRootKeepsSystemDirs(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "etc"), 0o755)
	os.WriteFile(filepath.Join(root, "etc/ld.so.conf"), []byte("/opt/own/lib\n"), 0o644)
	got := LoaderDirs(root)
	if !slices.Contains(got, root+"/opt/own/lib") {
		t.Errorf("the staging root's own directory is missing: %v", got)
	}
	for _, d := range LoaderDirs("") {
		if !slices.Contains(got, d) {
			t.Errorf("the system's %s is missing: %v", d, got)
		}
	}
}
