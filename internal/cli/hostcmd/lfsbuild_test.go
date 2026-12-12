package hostcmd

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/IgorCielniak/lpm/internal/cli"
)

func TestOptVersion(t *testing.T) {
	for in, want := range map[string]string{
		"v1.2.3": "1.2.3", "V2": "2", "1.0": "1.0", "main@abc1234": "main-abc1234",
		"release/2.0": "release-2.0", "version-1": "version-1", "v": "v", "-x-": "x",
	} {
		if got := optVersion(in); got != want {
			t.Errorf("optVersion(%q) = %q, want %q", in, got, want)
		}
	}
	if got := optVersion("current"); got == "current" {
		t.Error("optVersion kept the reserved name current")
	}
}

func TestStrayFiles(t *testing.T) {
	stage := t.TempDir()
	for _, f := range []string{"opt/foo/1.0/bin/foo", "etc/foo.conf", "var/lib/foo/state", "usr/lib/udev/rules.d/x.rules", "opt/foo/1.0x/trick",
		"var/tmp/x", "var/run/foo.pid", strings.TrimPrefix(cli.BuildRoot, "/") + "/recipe-foo/stage/opt/foo/1.0/lib/x"} {
		os.MkdirAll(filepath.Join(stage, filepath.Dir(f)), 0o755)
		os.WriteFile(filepath.Join(stage, f), nil, 0o644)
	}
	stray, err := strayFiles(stage, "/opt/foo/1.0")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/opt/foo/1.0x/trick", "/usr/lib/udev/rules.d/x.rules", cli.BuildRoot + "/recipe-foo/stage/opt/foo/1.0/lib/x", "/var/run/foo.pid", "/var/tmp/x"}
	sort.Strings(want)
	if strings.Join(stray, " ") != strings.Join(want, " ") {
		t.Errorf("stray = %v", stray)
	}
}

func TestMissingTools(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	os.WriteFile(filepath.Join(dir, "gcc"), []byte("#!/bin/sh\n"), 0o755)
	os.WriteFile(filepath.Join(dir, "make"), []byte("#!/bin/sh\n"), 0o755)
	src := t.TempDir()
	got := missingTools([]string{"cc", "make", "autotools", "meson", "cc"}, src)
	if strings.Join(got, "|") != "autotools (autoreconf)|meson (meson)" {
		t.Errorf("missing = %v", got)
	}
	// a generated configure script makes autoreconf unnecessary
	os.WriteFile(filepath.Join(src, "configure"), []byte("#!/bin/sh\n"), 0o755)
	if got := missingTools([]string{"cc", "autotools"}, src); len(got) != 0 {
		t.Errorf("missing = %v", got)
	}
}
