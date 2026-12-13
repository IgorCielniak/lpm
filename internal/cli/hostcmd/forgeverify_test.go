package hostcmd

import (
	"os"
	"path/filepath"
	"testing"
)

// TestTreeDiffers: a clone has the checked archive's files as they are when
// every file and symlink matches; what the clone has besides (submodules,
// .git) does not count; a changed or missing file is named.
func TestTreeDiffers(t *testing.T) {
	mk := func(root string, files map[string]string) {
		for p, c := range files {
			full := filepath.Join(root, p)
			os.MkdirAll(filepath.Dir(full), 0o755)
			if len(c) > 2 && c[:2] == "->" {
				os.Symlink(c[2:], full)
				continue
			}
			os.WriteFile(full, []byte(c), 0o644)
		}
	}
	checked, clone := t.TempDir(), t.TempDir()
	base := map[string]string{"README": "r", "src/main.c": "int main;", "link": "->README"}
	mk(checked, base)
	mk(clone, base)
	mk(clone, map[string]string{"third_party/lib/x.c": "x", ".git/HEAD": "ref"})
	if d := treeDiffers(checked, clone); d != "" {
		t.Errorf("same files: %q", d)
	}
	os.WriteFile(filepath.Join(clone, "src/main.c"), []byte("int evil;"), 0o644)
	if d := treeDiffers(checked, clone); d != "src/main.c" {
		t.Errorf("changed file: %q", d)
	}
	os.WriteFile(filepath.Join(clone, "src/main.c"), []byte("int main;"), 0o644)
	os.Remove(filepath.Join(clone, "link"))
	os.Symlink("elsewhere", filepath.Join(clone, "link"))
	if d := treeDiffers(checked, clone); d != "link" {
		t.Errorf("changed link: %q", d)
	}
	os.Remove(filepath.Join(clone, "link"))
	os.Symlink("README", filepath.Join(clone, "link"))
	os.Remove(filepath.Join(clone, "README"))
	if d := treeDiffers(checked, clone); d != "README" {
		t.Errorf("missing file: %q", d)
	}
}
