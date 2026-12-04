package store

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/IgorCielniak/lpm/internal/backend"
	"github.com/IgorCielniak/lpm/internal/config"
)

// TestDebInfoScript: Debian maintainer scripts run from /var/lib/dpkg/info
// when the package's copy is there (so debconf finds its templates), else
// from their stored text.
func TestDebInfoScript(t *testing.T) {
	root := t.TempDir()
	info := filepath.Join(root, "var/lib/dpkg/info")
	os.MkdirAll(info, 0o755)
	os.WriteFile(filepath.Join(info, "cacert.postinst"), []byte("#!/bin/sh\n"), 0o755)
	os.WriteFile(filepath.Join(info, "libx:amd64.prerm"), []byte("#!/bin/sh\n"), 0o755)
	os.MkdirAll(filepath.Join(root, "bin"), 0o755)
	os.WriteFile(filepath.Join(root, "bin/sh"), []byte("x"), 0o755)
	s := &Store{Root: root, Src: &config.Source{Name: "d", Backend: "deb"}, Env: &backend.Env{}}

	if p := s.debInfoScript("cacert", "post-install"); p != "/var/lib/dpkg/info/cacert.postinst" {
		t.Errorf("postinst: %q", p)
	}
	if p := s.debInfoScript("libx", "pre-remove"); p != "/var/lib/dpkg/info/libx:amd64.prerm" {
		t.Errorf("multi-arch prerm: %q", p)
	}
	if p := s.debInfoScript("cacert", "post-remove"); p != "" {
		t.Errorf("missing postrm: %q", p)
	}
	if p := s.debInfoScript("cacert", "post-upgrade"); p != "" {
		t.Errorf("unknown phase: %q", p)
	}

	sc := []backend.Script{{Phase: "post-install", Body: "#!/bin/sh\necho stored\n", Args: []string{"configure", ""}}}
	runs := s.scriptsFor("cacert", sc, "post-install", []string{"configure", "0.9"})
	if len(runs) != 1 || runs[0].body != "" || runs[0].argv[0] != "/var/lib/dpkg/info/cacert.postinst" || runs[0].argv[2] != "0.9" {
		t.Errorf("deb run %+v", runs)
	}
	// other backends keep running the stored text
	s.Src.Backend = "apk"
	if runs := s.scriptsFor("cacert", sc, "post-install", nil); len(runs) != 1 || runs[0].body == "" {
		t.Errorf("apk run %+v", runs)
	}
}
