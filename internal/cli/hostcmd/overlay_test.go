package hostcmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/IgorCielniak/lpm/internal/build"
)

// TestOverlayHide: a file in hide is not there for the install steps, so a
// program that makes a link only when there is none (Perl's symlink, ln -s)
// makes it, and the build shows it; without hide the system's link stays
// and nothing is captured. The system's own link is never touched.
func TestOverlayHide(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root (mount namespace, overlay)")
	}
	d, err := os.MkdirTemp("/var/tmp", "lpm-hide-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(d)
	link := filepath.Join(d, "page.3")
	if err := os.Symlink("old.3", link); err != nil {
		t.Fatal(err)
	}
	env := []string{"PATH=/usr/sbin:/usr/bin"}
	step := []overlayStep{{Label: "install", Root: true, Cmd: "command ln -s new.3 " + link + " 2>/dev/null || true"}}
	for _, hide := range [][]string{nil, {link, filepath.Join(d, "nosuch")}} {
		// the build tree on the root filesystem, as lpm's (/var/tmp/lpm-build):
		// a layer made there overlaps / (overlayfs refuses: ELOOP)
		work, err := os.MkdirTemp(d, "work-")
		if err != nil {
			t.Fatal(err)
		}
		upper, err := runInOverlay(work, "/", step, build.User{}, env, env, hide)
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.Readlink(filepath.Join(upper, link))
		switch {
		case hide == nil && err == nil:
			t.Errorf("without hide the step made %s -> %s", link, got)
		case hide != nil && got != "new.3":
			t.Errorf("hidden: the step's link is %q (%v), want new.3", got, err)
		}
	}
	if got, _ := os.Readlink(link); got != "old.3" {
		t.Errorf("the system's link changed: %q", got)
	}
}
