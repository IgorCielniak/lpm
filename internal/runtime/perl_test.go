package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStorePerl(t *testing.T) {
	root := t.TempDir()
	if got := storePerl(root, nil); got != nil {
		t.Fatalf("no perl: %v", got)
	}
	for _, d := range []string{"usr/bin", "usr/lib/perl5/core_perl", "usr/share/perl5/vendor_perl"} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	os.WriteFile(filepath.Join(root, "usr/bin/perl"), []byte{}, 0o755)
	got := storePerl(root, nil)
	if len(got) != 1 || !strings.Contains(got[0], filepath.Join(root, "usr/lib/perl5/core_perl")) ||
		!strings.Contains(got[0], filepath.Join(root, "usr/share/perl5/vendor_perl")) {
		t.Fatalf("got %v", got)
	}
	if got := storePerl(root, []string{"PERL5LIB=/x"}); got != nil {
		t.Fatalf("caller's PERL5LIB kept: %v", got)
	}
}
