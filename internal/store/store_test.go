package store

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/IgorCielniak/lpm/internal/archive"
	"github.com/IgorCielniak/lpm/internal/backend"
	"github.com/IgorCielniak/lpm/internal/btrfs"
	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/pkg"
	"github.com/IgorCielniak/lpm/internal/version"
)

// fake backend: packages are plain tars; a member "CONFFILES" lists conffiles.
type fakeBackend struct{}

func (fakeBackend) Name() string                    { return "fake" }
func (fakeBackend) BaseSet(*config.Source) []string { return nil }
func (fakeBackend) Sync(context.Context, *backend.Env, *config.Source) (*pkg.Index, error) {
	return nil, nil
}
func (fakeBackend) Extract(env *backend.Env, src *config.Source, p *pkg.Package, file, root string) (*backend.Extracted, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	x := &archive.Extractor{Root: root, Capture: func(r string) bool { return r == "CONFFILES" }}
	if err := x.Tar(f, nil); err != nil {
		return nil, err
	}
	ex := &backend.Extracted{Entries: x.Entries}
	for _, l := range strings.Fields(string(x.Captured["CONFFILES"])) {
		ex.Conffiles = append(ex.Conffiles, l)
	}
	return ex, nil
}

func init() { backend.Register(fakeBackend{}) }

type fixture struct {
	t     *testing.T
	env   *backend.Env
	src   *config.Source
	ix    *pkg.Index
	pkgs  map[string]*pkg.Package
	cache string
}

func newFixture(t *testing.T) *fixture {
	root := t.TempDir()
	t.Setenv("LPM_ROOT", root)
	t.Cleanup(func() { btrfs.RemoveAll(root) }) // generation snapshots are read-only
	p := config.DefaultPaths()
	p.Ensure()
	fc := fetch.New()
	fc.Retries = 0
	f := &fixture{t: t, env: &backend.Env{Fetch: fc, Paths: p, Log: io.Discard},
		src: &config.Source{Name: "t", Backend: "fake", Flavor: "fake", URL: "http://invalid"},
		ix:  &pkg.Index{Backend: "fake"}, pkgs: map[string]*pkg.Package{}}
	return f
}

// add builds a package tar with the given files (path -> content; content
// "->x" makes a symlink) and registers it in the index.
func (f *fixture) add(name, ver, deps string, files map[string]string, conf ...string) *pkg.Package {
	p := &pkg.Package{Name: name, Version: ver, Source: "t", Filename: name + "-" + ver + ".tar",
		Depends: pkg.ParseDepList(deps)}
	dest := backend.CacheFile(f.env.Paths, "t", p)
	os.MkdirAll(filepath.Dir(dest), 0o755)
	out, err := os.Create(dest)
	if err != nil {
		f.t.Fatal(err)
	}
	tw := tar.NewWriter(out)
	for path, body := range files {
		if strings.HasPrefix(body, "->") {
			tw.WriteHeader(&tar.Header{Name: path, Typeflag: tar.TypeSymlink, Linkname: body[2:], Mode: 0o777})
			continue
		}
		tw.WriteHeader(&tar.Header{Name: path, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))})
		tw.Write([]byte(body))
	}
	if len(conf) > 0 {
		c := strings.Join(conf, "\n")
		tw.WriteHeader(&tar.Header{Name: "CONFFILES", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(c))})
		tw.Write([]byte(c))
	}
	tw.Close()
	out.Close()
	b, _ := os.ReadFile(dest)
	sum := sha256.Sum256(b)
	p.Checksum = "sha256:" + hex.EncodeToString(sum[:])
	f.ix.Packages = append(f.ix.Packages, p)
	f.ix.Build()
	return p
}

func (f *fixture) store() *Store {
	st, err := Open(f.env, f.src)
	if err != nil {
		f.t.Fatal(err)
	}
	return st
}

func (f *fixture) install(names ...string) *Store { return f.apply(false, names...) }
func (f *fixture) upgrade() *Store                { return f.apply(true) }

func (f *fixture) apply(upgrade bool, names ...string) *Store {
	st := f.store()
	var reqs []version.Constraint
	for _, n := range names {
		reqs = append(reqs, version.ParseAtom(n))
	}
	plan, err := st.PlanInstall(f.ix, reqs, upgrade)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := st.Apply(context.Background(), plan, ApplyOpts{NoScripts: true}); err != nil {
		f.t.Fatal(err)
	}
	return st
}

func (f *fixture) read(st *Store, path string) (string, bool) {
	b, err := os.ReadFile(filepath.Join(st.Root, path))
	return string(b), err == nil
}

func TestStoreLifecycle(t *testing.T) {
	f := newFixture(t)
	f.add("lib", "1", "", map[string]string{"usr/lib/libx.so.1": "lib1", "usr/bin/shared": "from-lib"})
	f.add("app", "1", "lib", map[string]string{"usr/bin/app": "app1", "usr/share/app/old": "old",
		"etc/app.conf": "default1", "usr/bin/app-link": "->app"}, "etc/app.conf")

	st := f.install("app")
	if v, ok := f.read(st, "usr/bin/app"); !ok || v != "app1" {
		t.Fatalf("app not installed: %q", v)
	}
	if !st.State.Packages["app"].Explicit || st.State.Packages["lib"].Explicit {
		t.Fatal("explicit flags wrong")
	}
	if l, _ := os.Readlink(filepath.Join(st.Root, "usr/bin/app-link")); l != "app" {
		t.Fatalf("symlink: %q", l)
	}

	// user edits the conffile, then app 2 drops a file and changes the conffile
	os.WriteFile(filepath.Join(st.Root, "etc/app.conf"), []byte("mine"), 0o644)
	f.add("app", "2", "lib", map[string]string{"usr/bin/app": "app2", "etc/app.conf": "default2"}, "etc/app.conf")
	if st = f.install("app"); st.State.Packages["app"].Pkg.Version != "1" {
		t.Fatal("install must keep a satisfying installed version")
	}
	st = f.upgrade()
	if v, _ := f.read(st, "usr/bin/app"); v != "app2" {
		t.Fatalf("upgrade failed: %q", v)
	}
	if _, ok := f.read(st, "usr/share/app/old"); ok {
		t.Error("stale file of old version not removed")
	}
	if v, _ := f.read(st, "etc/app.conf"); v != "mine" {
		t.Errorf("user conffile overwritten: %q", v)
	}
	if v, _ := f.read(st, "etc/app.conf.lpmnew"); v != "default2" {
		t.Errorf("new conffile not saved as .lpmnew: %q", v)
	}
	if len(st.State.Packages["app"].Files) == 0 || st.State.Generation != 2 {
		t.Fatalf("state: %+v gen %d", st.State.Packages["app"], st.State.Generation)
	}

	// ownership takeover
	f.add("other", "1", "", map[string]string{"usr/bin/shared": "from-other"})
	st = f.install("other")
	if st.Owner("usr/bin/shared") != "other" {
		t.Fatalf("owner = %q", st.Owner("usr/bin/shared"))
	}

	// removing lib is refused while app needs it
	if _, err := st.PlanRemove([]string{"lib"}, false, false); err == nil || !strings.Contains(err.Error(), "required by app") {
		t.Fatalf("expected reverse-dependency error, got %v", err)
	}
	// removing app autoremoves lib, keeps the file now owned by other
	plan, err := st.PlanRemove([]string{"app"}, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(plan.Remove, ",") != "app,lib" {
		t.Fatalf("remove plan %v", plan.Remove)
	}
	if err := st.Remove(plan, ApplyOpts{NoScripts: true}); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.read(st, "usr/bin/app"); ok {
		t.Error("app binary not removed")
	}
	if v, _ := f.read(st, "usr/bin/shared"); v != "from-other" {
		t.Errorf("file owned by another package was removed: %q", v)
	}
	if v, _ := f.read(st, "etc/app.conf.lpmsave"); v != "mine" {
		t.Errorf("modified conffile not kept as .lpmsave: %q", v)
	}
	if _, err := os.Stat(filepath.Join(st.Root, "usr/share/app")); err == nil {
		t.Error("empty directory not removed")
	}

	// roll back to generation 2 (app 2 + lib, before `other`)
	st = f.store()
	rb, err := st.PlanRollback(2)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyCached(rb, ApplyOpts{NoScripts: true}); err != nil {
		t.Fatal(err)
	}
	st = f.store()
	if st.State.Packages["app"] == nil || st.State.Packages["app"].Pkg.Version != "2" || st.State.Packages["other"] != nil {
		t.Fatalf("rollback state: %v", st.Names())
	}
	if v, _ := f.read(st, "usr/bin/app"); v != "app2" {
		t.Errorf("rollback did not restore files: %q", v)
	}
	if v, _ := f.read(st, "etc/app.conf"); v != "mine" {
		t.Errorf("rollback clobbered the user's conffile: %q", v)
	}
	if len(st.Generations()) != 5 {
		t.Errorf("generations: %v", st.Generations())
	}
}

func TestInterruptedTransactionIsRecorded(t *testing.T) {
	f := newFixture(t)
	f.add("good", "1", "", map[string]string{"usr/bin/good": "x"})
	bad := f.add("bad", "1", "good", map[string]string{"usr/bin/bad": "x"})
	os.WriteFile(backend.CacheFile(f.env.Paths, "t", bad), []byte("corrupt"), 0o644) // checksum mismatch → download attempt fails
	st := f.store()
	plan, err := st.PlanInstall(f.ix, []version.Constraint{{Name: "bad"}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Apply(context.Background(), plan, ApplyOpts{NoScripts: true}); err == nil {
		t.Fatal("expected failure")
	}
	if st.State.Generation != 0 || len(st.State.Packages) != 0 {
		t.Fatalf("failed download must not change state: %+v", st.State)
	}
}

func TestUpgradeArgs(t *testing.T) {
	cases := []struct {
		b, phase string
		want     string
	}{
		{"deb", "pre-remove", "upgrade 2"}, {"deb", "post-install", "configure 1"},
		{"rpm", "pre-remove", "1"}, {"rpm", "post-install", "2"},
		{"pacman", "post-upgrade", "2 1"}, {"apk", "pre-upgrade", "2 1"}, {"xbps", "post-install", ""},
	}
	for _, c := range cases {
		if got := strings.Join(upgradeArgs(c.b, c.phase, "1", "2"), " "); got != c.want {
			t.Errorf("%s %s: %q want %q", c.b, c.phase, got, c.want)
		}
	}
	if upgradeArgs("deb", "post-install", "", "2") != nil {
		t.Error("fresh installs keep their stored arguments")
	}
}

func TestDowngradeRefused(t *testing.T) {
	f := newFixture(t)
	f.add("app", "2", "", map[string]string{"usr/bin/app": "v2"})
	f.install("app")
	// the repository now only offers an older version (stale mirror)
	f.ix = &pkg.Index{Backend: "fake"}
	f.add("app", "1", "", map[string]string{"usr/bin/app": "v1"})
	st := f.store()
	if _, err := st.PlanInstall(f.ix, nil, true); err == nil || !strings.Contains(err.Error(), "refusing to downgrade app 2 → 1") {
		t.Fatalf("expected downgrade refusal, got %v", err)
	}
	st.AllowDowngrade = true
	if _, err := st.PlanInstall(f.ix, nil, true); err != nil {
		t.Fatalf("--allow-downgrade: %v", err)
	}
}
