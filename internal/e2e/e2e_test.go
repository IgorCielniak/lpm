// Package e2e runs the real lpm binary against repositories served from
// the test process: no network, no host package manager, nothing outside
// a temporary directory (LPM_ROOT and HOME both point into it).
package e2e

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/IgorCielniak/lpm/internal/btrfs"
)

var (
	lpmBin   string            // the lpm binary under test
	helloBin map[string][]byte // version → static hello program
)

const helloSrc = `package main

import (
	"fmt"
	"os"
	"path/filepath"
)

var version = "dev"

func main() {
	exe, _ := os.Executable()
	msg, err := os.ReadFile(filepath.Join(filepath.Dir(exe), "..", "share", "greet", "msg"))
	if err != nil {
		fmt.Println("hello", version, "(no greeting)")
		os.Exit(3)
	}
	fmt.Printf("hello %s %s", version, msg)
}
`

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "lpm-e2e-")
	if err != nil {
		panic(err)
	}
	code := func() int {
		defer os.RemoveAll(dir)
		lpmBin = filepath.Join(dir, "lpm")
		if out, err := goBuild(lpmBin, "", "github.com/IgorCielniak/lpm/cmd/lpm", ""); err != nil {
			fmt.Fprintf(os.Stderr, "building lpm: %v\n%s", err, out)
			return 1
		}
		src := filepath.Join(dir, "hello")
		os.MkdirAll(src, 0o755)
		os.WriteFile(filepath.Join(src, "main.go"), []byte(helloSrc), 0o644)
		os.WriteFile(filepath.Join(src, "go.mod"), []byte("module hello\n\ngo 1.21\n"), 0o644)
		helloBin = map[string][]byte{}
		for _, v := range []string{"1.0", "2.0"} {
			out := filepath.Join(dir, "hello-"+v)
			if o, err := goBuild(out, src, ".", "-X main.version="+v); err != nil {
				fmt.Fprintf(os.Stderr, "building hello: %v\n%s", err, o)
				return 1
			}
			helloBin[v], _ = os.ReadFile(out)
		}
		return m.Run()
	}()
	os.Exit(code)
}

func goBuild(out, dir, pkgPath, ldflags string) ([]byte, error) {
	args := []string{"build", "-trimpath", "-o", out}
	if ldflags != "" {
		args = append(args, "-ldflags", ldflags)
	}
	cmd := exec.Command("go", append(args, pkgPath)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	return cmd.CombinedOutput()
}

// apkArch is the host architecture in Alpine's spelling.
func apkArch() string {
	switch runtime.GOARCH {
	case "amd64":
		return "x86_64"
	case "arm64":
		return "aarch64"
	case "386":
		return "x86"
	case "arm":
		return "armv7"
	}
	return runtime.GOARCH
}

// env is one isolated lpm installation.
type env struct {
	t    *testing.T
	Root string // LPM_ROOT
	Home string
	vars []string
}

func newEnv(t *testing.T, extra ...string) *env {
	root := t.TempDir()
	t.Cleanup(func() { btrfs.RemoveAll(root) }) // generation snapshots are read-only
	e := &env{t: t, Root: root, Home: filepath.Join(root, "home")}
	os.MkdirAll(e.Home, 0o755)
	e.vars = append([]string{
		"LPM_ROOT=" + root, "LPM_NOSNAP=1", "HOME=" + e.Home, "PATH=" + filepath.Join(root, "bin") + ":/usr/local/bin:/usr/bin:/bin",
		"TERM=dumb", "LANG=C.UTF-8", "TMPDIR=" + os.TempDir(),
		"LPM_GH=0", // never the GitHub CLI login of the machine running the tests
		// never the package manager of the machine running the tests (lpm upgrade on a Debian
		// runner ran run0 apt-get update); a test that wants one passes its own LPM_NATIVE, later
		"LPM_NATIVE=none",
		// a private, empty /opt: on an LFS host the real /opt store would show up
		// in lpm list and the system hooks (ldconfig, snapshots) would run
		"LPM_OPT_ROOT=" + filepath.Join(root, "optroot"),
		// an empty sources directory: on an LFS host /sources has real releases
		// (a bump would take those instead of the test server's)
		"LPM_LFS_SOURCES=" + filepath.Join(root, "sources"),
	}, extra...)
	return e
}

// run runs lpm and fails the test on a non-zero exit.
func (e *env) run(args ...string) string {
	e.t.Helper()
	out, err := e.try(args...)
	if err != nil {
		e.t.Fatalf("lpm %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

// try runs lpm and returns its combined output and error.
func (e *env) try(args ...string) (string, error) {
	return e.exec(lpmBin, args...)
}

func (e *env) exec(prog string, args ...string) (string, error) {
	cmd := exec.Command(prog, args...)
	cmd.Env = e.vars
	cmd.Dir = e.Home
	var b bytes.Buffer
	cmd.Stdout, cmd.Stderr = &b, &b
	err := cmd.Run()
	return b.String(), err
}

func mustContain(t *testing.T, out, want string) {
	t.Helper()
	if !strings.Contains(out, want) {
		t.Fatalf("output lacks %q:\n%s", want, out)
	}
}

func mustLack(t *testing.T, out, bad string) {
	t.Helper()
	if strings.Contains(out, bad) {
		t.Fatalf("output contains %q:\n%s", bad, out)
	}
}

func helloPkg(version, rel string) apkPkg {
	return apkPkg{Name: "hello", Version: version + "-" + rel, Depends: []string{"greet"},
		Files: []file{{Name: "usr/"}, {Name: "usr/bin/"}, {Name: "usr/bin/hello", Body: helloBin[version], Mode: 0o755}}}
}

func greetPkg(version, msg string) apkPkg {
	return apkPkg{Name: "greet", Version: version, Provides: []string{"greeting=" + strings.TrimSuffix(version, "-r0")},
		Files: []file{{Name: "usr/"}, {Name: "usr/share/"}, {Name: "usr/share/greet/"}, {Name: "usr/share/greet/msg", Body: []byte(msg + "\n")}}}
}

// setup configures the fixture repository as the only source.
func setup(t *testing.T, r *apkRepo) *env {
	e := newEnv(t, "LPM_ALPINE_KEYS="+r.KeyDir)
	for _, l := range strings.Split(e.run("sources"), "\n") {
		if f := strings.Fields(l); len(f) > 0 && !strings.HasPrefix(l, " ") && f[0] != "NAME" {
			e.try("source", "disable", f[0])
		}
	}
	e.run("source", "add", "fix", "--backend", "apk", "--flavor", "alpine", "--url", r.URL(),
		"--suite", "v1", "--components", "main", "--arch", r.Arch)
	e.run("source", "set", "fix", "runtime=direct")
	e.run("config", "set", "search_native", "false")
	e.run("config", "set", "native_fallback", "false")
	return e
}
