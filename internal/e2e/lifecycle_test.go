package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/IgorCielniak/lpm/internal/btrfs"
)

// TestLifecycle: update, search, install with a dependency, run the
// exported command, upgrade, history, rollback, undo, remove, autoremove.
func TestLifecycle(t *testing.T) {
	r := newAPKRepo(t, apkArch())
	r.Publish(helloPkg("1.0", "r0"), greetPkg("1.0-r0", "from greet 1"))
	e := setup(t, r)

	e.run("update", "fix")
	out := e.run("search", "hello")
	mustContain(t, out, "fix/hello 1.0-r0")

	out = e.run("install", "-y", "fix:hello")
	mustContain(t, out, "greet")
	out = e.run("list")
	mustContain(t, out, "hello")
	mustLack(t, out, "greet")
	mustContain(t, out, "1 dependency not shown")
	mustContain(t, e.run("list", "--all"), "greet (dep)")

	shim := filepath.Join(e.Root, "bin", "hello")
	out, err := e.exec(shim)
	if err != nil {
		t.Fatalf("exported hello: %v\n%s", err, out)
	}
	mustContain(t, out, "hello 1.0 from greet 1")

	mustContain(t, e.run("why", "greet"), "hello")
	mustContain(t, e.run("info", "fix:hello"), "1.0-r0")
	e.run("verify", "fix")
	e.run("check", "fix")

	// a new version: outdated, upgrade
	r.Publish(helloPkg("2.0", "r0"), greetPkg("2.0-r0", "from greet 2"))
	e.run("update", "fix")
	mustContain(t, e.run("outdated"), "2.0-r0")
	e.run("upgrade", "-y", "fix")
	out, _ = e.exec(shim)
	mustContain(t, out, "hello 2.0 from greet 2")

	// history and rollback to the generation before the upgrade
	mustContain(t, e.run("history"), "upgrade")
	out = e.run("rollback", "-y", "fix")
	if btrfs.IsBtrfs(e.Root) { // store roots are subvolumes: generations are snapshots
		mustContain(t, out, "btrfs snapshot, instant")
		mustContain(t, e.run("generations", "fix"), "snapshot")
	}
	out, _ = e.exec(shim)
	mustContain(t, out, "hello 1.0 from greet 1")
	e.run("undo", "-y") // undoes the rollback
	out, _ = e.exec(shim)
	mustContain(t, out, "hello 2.0 from greet 2")

	// remove: the shim goes, the dependency becomes an orphan
	e.run("remove", "-y", "fix:hello")
	if _, err := os.Lstat(shim); err == nil {
		t.Fatal("the hello shim survived removal")
	}
	out = e.run("list", "--all")
	mustLack(t, out, "hello")
	if strings.Contains(out, "greet") {
		e.run("autoremove", "-y")
		mustLack(t, e.run("list", "--all"), "greet")
	}
}

// TestFreezeRestore: a lockfile reproduces the installed set in a fresh
// installation at the locked versions while the index still lists them,
// and falls back to the newest version (with a warning) once it does not.
func TestFreezeRestore(t *testing.T) {
	r := newAPKRepo(t, apkArch())
	r.Publish(helloPkg("1.0", "r0"), greetPkg("1.0-r0", "from greet 1"))
	e := setup(t, r)
	e.run("update", "fix")
	e.run("install", "-y", "fix:hello")
	lock := filepath.Join(e.Home, "lpm.lock")
	e.run("freeze", "-o", lock)
	b, _ := os.ReadFile(lock)

	restore := func() string {
		e2 := setup(t, r)
		e2.run("update", "fix")
		lock2 := filepath.Join(e2.Home, "lpm.lock")
		os.WriteFile(lock2, b, 0o644)
		out := e2.run("restore", "-y", lock2)
		return out + e2.run("list", "--all")
	}
	r.Publish(helloPkg("2.0", "r0"), greetPkg("2.0-r0", "from greet 2"))
	out := restore()
	mustContain(t, out, "1.0-r0")
	mustLack(t, out, "2.0-r0")
	mustContain(t, out, "greet (dep)")

	r.Unpublish("hello-1.0-r0", "greet-1.0-r0")
	out = restore()
	mustContain(t, out, "no longer available")
	mustContain(t, out, "hello        2.0-r0")
}

// TestBadSignature: an index signed by an unknown key is refused.
func TestBadSignature(t *testing.T) {
	r := newAPKRepo(t, apkArch())
	r.Publish(helloPkg("1.0", "r0"), greetPkg("1.0-r0", "x"))
	e := setup(t, r)
	os.WriteFile(filepath.Join(r.KeyDir, r.keyName), []byte("-----BEGIN PUBLIC KEY-----\nMFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAE\n-----END PUBLIC KEY-----\n"), 0o644)
	if out, err := e.try("update", "fix"); err == nil {
		t.Fatalf("update accepted an index with a bad signature:\n%s", out)
	}
}

// TestTamperedPackage: a package whose content does not match the index
// checksum is refused and nothing is installed.
func TestTamperedPackage(t *testing.T) {
	r := newAPKRepo(t, apkArch())
	r.Publish(helloPkg("1.0", "r0"), greetPkg("1.0-r0", "x"))
	e := setup(t, r)
	e.run("update", "fix")
	p := r.dir() + "greet-1.0-r0.apk"
	evil, _, _ := r.buildPackage(greetPkg("1.0-r0", "evil"))
	r.mu.Lock()
	orig := r.files[p]
	r.files[p] = append(evil, orig[len(evil):]...)
	r.mu.Unlock()
	if out, err := e.try("install", "-y", "fix:hello"); err == nil {
		t.Fatalf("install accepted a tampered package:\n%s", out)
	}
	mustLack(t, e.run("list"), "hello")
}

// TestOffline: with --offline nothing is fetched; cached indexes and
// packages still install.
func TestOffline(t *testing.T) {
	r := newAPKRepo(t, apkArch())
	r.Publish(helloPkg("1.0", "r0"), greetPkg("1.0-r0", "x"))
	e := setup(t, r)
	e.run("update", "fix")
	e.run("download", "-d", filepath.Join(e.Home, "dl"), "--deps", "fix:hello")
	before := len(r.Hits)
	hits := 0
	for _, n := range r.Hits {
		hits += n
	}
	if _, err := e.try("--offline", "update", "fix"); err == nil {
		t.Fatal("update ran offline")
	}
	if out, err := e.try("--offline", "install", "-y", "fix:hello"); err != nil {
		t.Fatalf("offline install from the cache: %v\n%s", err, out)
	}
	after := 0
	for _, n := range r.Hits {
		after += n
	}
	if after != hits || len(r.Hits) != before {
		t.Fatalf("offline mode made %d requests", after-hits)
	}
}
