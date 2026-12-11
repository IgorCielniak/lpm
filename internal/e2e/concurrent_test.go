package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/IgorCielniak/lpm/internal/db"
)

// TestConcurrentBuilds: on LFS, lpm build --native holds lpm's state lock only
// while installing, so a second build runs and installs while a long one is
// still building; the same build twice at once fails at once; a state change
// (lpm opt switch) waits for the lock instead of failing; both packages end up
// installed and linked, and the layout is consistent.
func TestConcurrentBuilds(t *testing.T) {
	for _, tool := range []string{"tar", "cc", "make", "pkg-config"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("needs %s", tool)
		}
	}
	e := newEnv(t)
	osr := filepath.Join(e.Root, "os-release")
	os.WriteFile(osr, []byte("ID=lfs\nNAME=\"Linux From Scratch\"\n"), 0o644)
	sys := filepath.Join(e.Root, "sys")
	e.vars = append(e.vars, "LPM_OS_RELEASE="+osr, "LPM_NATIVE=lfs", "LPM_OPT_ROOT="+sys, "LPM_BUILD_ROOT="+filepath.Join(e.Root, "build"))

	srcDir := filepath.Join(e.Root, "src", "pkg-1")
	os.MkdirAll(srcDir, 0o755)
	os.WriteFile(filepath.Join(srcDir, "README"), []byte("pkg\n"), 0o644)
	archive := filepath.Join(e.Root, "pkg-1.tar.gz")
	if out, err := e.exec("tar", "-C", filepath.Dir(srcDir), "-czf", archive, "pkg-1"); err != nil {
		t.Fatalf("tar: %v\n%s", err, out)
	}
	b, _ := os.ReadFile(archive)
	sum := sha256.Sum256(b)
	gate := filepath.Join(e.Root, "gate")
	os.MkdirAll(gate, 0o755)
	recipe := func(name, version, wait string) {
		d := filepath.Join(e.Root, "etc", "recipes", name)
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, "recipe.toml"), []byte(`version = "`+version+`"
source = "https://example.org/pkg-1.tar.gz"
sha256 = "`+hex.EncodeToString(sum[:])+`"
cache = "`+archive+`"
`), 0o644)
		os.WriteFile(filepath.Join(d, "build.toml"), []byte(`steps = """
`+wait+`
mkdir -p $DESTDIR$PREFIX/bin
printf '#!/bin/sh\necho `+name+`-`+version+`\n' > $DESTDIR$PREFIX/bin/`+name+`
chmod 755 $DESTDIR$PREFIX/bin/`+name+`
"""
`), 0o644)
	}
	// slow: says it started, then waits for the test to let it finish
	recipe("slow", "1.0", "touch "+gate+"/started\nwhile [ ! -e "+gate+"/go ]; do sleep 0.1; done")
	recipe("quick", "1.0", "")

	slow := exec.Command(lpmBin, "build", "--native", "recipe:slow", "-y")
	slow.Env, slow.Dir = e.vars, e.Home
	var slowOut bytes.Buffer
	slow.Stdout, slow.Stderr = &slowOut, &slowOut
	if err := slow.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	exited := make(chan struct{})
	go func() { err := slow.Wait(); close(exited); done <- err }()
	t.Cleanup(func() {
		os.WriteFile(filepath.Join(gate, "go"), nil, 0o644)
		select {
		case <-exited:
		case <-time.After(30 * time.Second):
			slow.Process.Kill()
		}
	})
	waitFor := func(p string) {
		t.Helper()
		for i := 0; i < 300; i++ {
			if _, err := os.Stat(p); err == nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("%s did not appear; slow build:\n%s", p, slowOut.String())
	}
	waitFor(filepath.Join(gate, "started"))

	// while slow builds: quick builds and installs
	out := e.run("build", "--native", "recipe:quick", "-y")
	if got, err := e.exec(filepath.Join(sys, "usr", "local", "bin", "quick")); err != nil || strings.TrimSpace(got) != "quick-1.0" {
		t.Fatalf("quick not installed while slow was building: %v %q\n%s", err, got, out)
	}
	// the same build again fails at once, naming the running one
	start := time.Now()
	out, err := e.try("build", "--native", "recipe:slow", "-y")
	if err == nil || time.Since(start) > 20*time.Second {
		t.Fatalf("a second build of slow: err %v after %s:\n%s", err, time.Since(start), out)
	}
	mustContain(t, out, "already being built")

	// a state change waits for the lock while someone holds it
	held, err := db.Wait(context.Background(), filepath.Join(e.Root, "data", "lock"), "lpm test-holder", time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(e.Root, "data", "lock")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("lock file mode: %v %v", fi.Mode(), err)
	}
	sw := exec.Command(lpmBin, "opt", "switch", "quick", "1.0")
	sw.Env, sw.Dir = e.vars, e.Home
	var swOut bytes.Buffer
	sw.Stdout, sw.Stderr = &swOut, &swOut
	if err := sw.Start(); err != nil {
		t.Fatal(err)
	}
	swDone := make(chan error, 1)
	go func() { swDone <- sw.Wait() }()
	select {
	case err := <-swDone:
		t.Fatalf("lpm opt switch did not wait for the lock (%v):\n%s", err, swOut.String())
	case <-time.After(1500 * time.Millisecond):
	}
	held.Release()
	select {
	case err := <-swDone:
		if err != nil {
			t.Fatalf("lpm opt switch after the lock was freed: %v\n%s", err, swOut.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("lpm opt switch still waiting after the lock was freed")
	}
	mustContain(t, swOut.String(), "waiting for lpm test-holder")

	// let slow finish: it installs too
	os.WriteFile(filepath.Join(gate, "go"), nil, 0o644)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("slow build: %v\n%s", err, slowOut.String())
		}
	case <-time.After(60 * time.Second):
		t.Fatalf("slow build did not finish:\n%s", slowOut.String())
	}
	for _, n := range []string{"slow", "quick"} {
		if got, err := e.exec(filepath.Join(sys, "usr", "local", "bin", n)); err != nil || strings.TrimSpace(got) != n+"-1.0" {
			t.Fatalf("%s: %v %q", n, err, got)
		}
	}
	if out := e.run("opt", "check"); !strings.Contains(out, "consistent") {
		t.Fatalf("opt check:\n%s", out)
	}
	ents, _ := os.ReadDir(filepath.Join(e.Root, "build"))
	for _, en := range ents {
		t.Errorf("build tree left behind: %s", en.Name())
	}
}
