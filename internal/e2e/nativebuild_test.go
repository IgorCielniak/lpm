package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestBuildNative builds a project with --native: in the store that matches
// the host (faked with LPM_OS_RELEASE), into PREFIX=/usr, packaged as a .deb
// that is handed to the host's apt (a recording stand-in for sudo and
// apt-get), recorded as a native install and removed through apt again.
func TestBuildNative(t *testing.T) {
	r := busyboxRepo(t)
	e := setup(t, r)
	osr := filepath.Join(e.Root, "os-release")
	os.WriteFile(osr, []byte("ID=alpine\nVERSION_CODENAME=v1\n"), 0o644)
	e.vars = append(e.vars, "LPM_OS_RELEASE="+osr, "LPM_NATIVE=apt")
	e.run("update", "fix")

	proj := filepath.Join(t.TempDir(), "proj")
	os.MkdirAll(proj, 0o755)
	os.WriteFile(filepath.Join(proj, ".lpm-build.toml"), []byte(`
package = "proj-tool"
depends = ["busybox"]
steps = """
mkdir -p "$DESTDIR$PREFIX/bin" "$DESTDIR/etc/proj"
printf '#!/bin/sh\necho native\n' > "$DESTDIR$PREFIX/bin/proj"
chmod 755 "$DESTDIR$PREFIX/bin/proj"
echo "prefix=$PREFIX" > "$DESTDIR/etc/proj/proj.conf"
"""
[distro-deps]
alpine = ["busybox"]
`), 0o644)

	// another store than the host's is refused
	out, err := e.try("build", proj, "--native", "--in", "elsewhere", "-n")
	if err == nil {
		t.Fatalf("--native accepted --in elsewhere:\n%s", out)
	}
	mustContain(t, out, "matching the host")

	// a host no source matches
	other := filepath.Join(e.Root, "os-release-other")
	os.WriteFile(other, []byte("ID=alpine\nVERSION_CODENAME=v2\n"), 0o644)
	out, err = e.exec("env", "LPM_OS_RELEASE="+other, lpmBin, "build", proj, "--native", "-n")
	if err == nil {
		t.Fatalf("built for a host no source matches:\n%s", out)
	}
	mustContain(t, out, "no source matches this host")

	// --no-install writes the package and prints its path
	out = e.run("build", proj, "--native", "--no-install", "-y")
	mustContain(t, out, "proj-tool")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	deb := ""
	for _, l := range lines {
		if strings.HasSuffix(strings.TrimSpace(l), ".deb") {
			deb = strings.TrimSpace(l)
		}
	}
	if deb == "" {
		t.Fatalf("no package path printed:\n%s", out)
	}
	if _, err := os.Stat(deb); err != nil {
		t.Fatalf("package not written: %v\n%s", err, out)
	}
	if !strings.Contains(filepath.Base(deb), "proj-tool_") {
		t.Errorf("package file %s", deb)
	}
	// nothing went into the store
	if _, err := os.Stat(filepath.Join(e.Root, "data", "stores", "fix", "root", "usr", "local", "bin", "proj")); err == nil {
		t.Error("a native build was installed into the store")
	}
	mustLack(t, e.run("list", "fix"), "proj")

	if _, err := exec.LookPath("dpkg-deb"); err == nil {
		b, err := exec.Command("dpkg-deb", "--field", deb, "Package", "Depends").CombinedOutput()
		if err != nil {
			t.Fatalf("dpkg-deb --field: %v\n%s", err, b)
		}
		mustContain(t, string(b), "Package: proj-tool")
		mustContain(t, string(b), "Depends: busybox")
		b, _ = exec.Command("dpkg-deb", "--contents", deb).CombinedOutput()
		mustContain(t, string(b), "./usr/bin/proj") // PREFIX=/usr, not /usr/local
		mustContain(t, string(b), "./etc/proj/proj.conf")
		x := t.TempDir()
		if b, err := exec.Command("dpkg-deb", "-e", deb, x).CombinedOutput(); err != nil {
			t.Fatalf("dpkg-deb -e: %v\n%s", err, b)
		}
		if c, _ := os.ReadFile(filepath.Join(x, "conffiles")); string(c) != "/etc/proj/proj.conf\n" {
			t.Errorf("conffiles %q", c)
		}
	}

	// install through the host's package manager: stand-ins record the calls
	bin := filepath.Join(e.Root, "bin")
	os.MkdirAll(bin, 0o755)
	log := filepath.Join(e.Root, "apt.log")
	os.WriteFile(filepath.Join(bin, "sudo"), []byte("#!/bin/sh\nexec \"$@\"\n"), 0o755)
	// the stand-in also records the package's permissions: apt reads local
	// packages as the unprivileged _apt user, so lpm must hand it a file
	// every user can reach (the lpm root here is a private test directory)
	os.WriteFile(filepath.Join(bin, "apt-get"), []byte("#!/bin/sh\necho \"apt-get $*\" >> "+log+
		`
for a; do case $a in *.deb)
  ok=yes; [ -n "$(find "$a" -perm -o=r)" ] || ok=no
  d=$(dirname "$a")
  while [ "$d" != / ]; do [ -n "$(find "$d" -maxdepth 0 -perm -o=x)" ] || ok=no; d=$(dirname "$d"); done
  echo "world-readable $ok" >> `+log+`;;
esac; done
`), 0o755)
	out = e.run("build", proj, "--native", "-y")
	mustContain(t, out, "installed with apt")
	got, _ := os.ReadFile(log)
	if !strings.Contains(string(got), "apt-get install -y ") || !strings.Contains(string(got), "proj-tool_") {
		t.Fatalf("apt-get calls:\n%s\nlpm:\n%s", got, out)
	}
	mustContain(t, string(got), "world-readable yes")
	mustContain(t, e.run("history"), "native")

	// lpm remembers it and removes it through apt
	out = e.run("remove", "proj-tool", "-y")
	got, _ = os.ReadFile(log)
	mustContain(t, string(got), "apt-get remove -y proj-tool")
	out, err = e.try("remove", "proj-tool", "-y")
	if err == nil {
		t.Errorf("removed proj-tool twice:\n%s", out)
	}
}
