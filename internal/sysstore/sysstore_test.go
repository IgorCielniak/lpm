package sysstore

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// newRoot makes a root like an LFS system: /lib, /bin, /sbin are symlinks
// into /usr; /usr/lib64 and /etc are directories.
func newRoot(t *testing.T) *Store {
	t.Helper()
	r := t.TempDir()
	for _, d := range []string{"usr/bin", "usr/lib", "usr/lib64", "usr/sbin", "usr/share", "usr/local/bin", "etc", "var/lib"} {
		os.MkdirAll(filepath.Join(r, d), 0o755)
	}
	for _, l := range [][2]string{{"usr/bin", "bin"}, {"usr/lib", "lib"}, {"usr/sbin", "sbin"}} {
		os.Symlink(l[0], filepath.Join(r, l[1]))
	}
	s := New(r)
	s.KeepTx = 5
	return s
}

// stage writes a staging tree: path → content ("->x" makes a symlink to x,
// a trailing "/" a directory); mode 0755 for bin paths, 0644 otherwise.
func stage(t *testing.T, files map[string]string) string {
	t.Helper()
	d := t.TempDir()
	for p, c := range files {
		full := filepath.Join(d, p)
		if strings.HasSuffix(p, "/") {
			os.MkdirAll(full, 0o755)
			continue
		}
		os.MkdirAll(filepath.Dir(full), 0o755)
		switch {
		case strings.HasPrefix(c, "->"):
			os.Symlink(strings.TrimPrefix(c, "->"), full)
		default:
			mode := os.FileMode(0o644)
			if strings.Contains(p, "/bin/") {
				mode = 0o755
			}
			os.WriteFile(full, []byte(c), mode)
		}
	}
	return d
}

// snapshotTree records the root (outside lpm's database) for comparisons.
func snapshotTree(t *testing.T, s *Store) map[string]string {
	t.Helper()
	out := map[string]string{}
	filepath.WalkDir(s.Root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(s.Root, p)
		if strings.HasPrefix(rel, "var/lib/lpm") {
			return nil
		}
		fi, _ := d.Info()
		v := fmt.Sprintf("%s %o", fi.Mode().Type(), fi.Mode()&(fs.ModePerm|fs.ModeSetuid))
		if fi.Mode()&fs.ModeSymlink != 0 {
			l, _ := os.Readlink(p)
			v += " -> " + l
		} else if fi.Mode().IsRegular() {
			b, _ := os.ReadFile(p)
			h := sha256.Sum256(b)
			v += " " + hex.EncodeToString(h[:6])
		}
		out[rel] = v
		return nil
	})
	return out
}

func diffTrees(a, b map[string]string) []string {
	var d []string
	for k, v := range a {
		if w, ok := b[k]; !ok {
			d = append(d, "-"+k)
		} else if w != v {
			d = append(d, "~"+k)
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			d = append(d, "+"+k)
		}
	}
	sort.Strings(d)
	return d
}

func read(t *testing.T, s *Store, p string) string {
	t.Helper()
	b, err := os.ReadFile(s.real(p))
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(b)
}

func install(t *testing.T, s *Store, name, ver string, files map[string]string, opt PlanOptions) (*Plan, *Tx) {
	t.Helper()
	p, err := s.PlanInstall(&Package{Name: name, Version: ver, Origin: "recipe:" + name}, stage(t, files), opt)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := s.Apply(p)
	if err != nil {
		t.Fatal(err)
	}
	return p, tx
}

func TestScanCanonical(t *testing.T) {
	s := newRoot(t)
	es, err := s.Scan(stage(t, map[string]string{"lib/libx.so.1": "x", "usr/bin/x": "#!", "etc/x.conf": "a=1", "usr/share/x/": ""}))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range es {
		got = append(got, fmt.Sprintf("%s %s %v", e.Path, e.Type, e.Config))
	}
	want := []string{"/etc/x.conf f true", "/usr/bin/x f false", "/usr/lib/libx.so.1 f false", "/usr/share/x d false"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("scan:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// the same file twice through the /lib symlink, and paths outside the system directories
	for _, bad := range []map[string]string{
		{"lib/libx.so": "a", "usr/lib/libx.so": "b"},
		{"home/igor/x": "a"},
		{"usr/local/bin/x": "a"},
		{"var/lib/lpm/sys/packages/x.json": "{}"},
	} {
		if _, err := s.Scan(stage(t, bad)); err == nil {
			t.Errorf("scan accepted %v", bad)
		}
	}
}

func TestInstallUpgradeUndo(t *testing.T) {
	s := newRoot(t)
	var after []string
	s.Hooks.After = func(c []string) { after = append(after, c...) }
	snaps := 0
	s.Hooks.Snapshot = func(string) string { snaps++; return "" }
	// a file installed by hand before (LFS): replaced, and backed up
	os.WriteFile(s.real("/usr/lib/libold.so"), []byte("by hand"), 0o644)
	before := snapshotTree(t, s)
	p, tx1 := install(t, s, "tool", "1.0", map[string]string{
		"usr/bin/tool": "v1", "lib/libtool.so.1": "lib v1", "usr/lib/libtool.so": "->libtool.so.1",
		"usr/lib/libold.so": "packaged", "etc/tool.conf": "conf v1", "usr/share/tool/data": "d1",
		"usr/share/tool/old": "goes in v2",
	}, PlanOptions{})
	if c := p.Count(); c[Add] != 6 || c[Replace] != 1 {
		t.Errorf("plan counts %v", c)
	}
	if read(t, s, "/usr/lib/libtool.so.1") != "lib v1" || read(t, s, "/usr/lib/libold.so") != "packaged" {
		t.Fatal("not installed")
	}
	if o, _ := s.Owner("/lib/libtool.so.1"); o != "tool" {
		t.Errorf("owner of /lib/libtool.so.1: %q", o)
	}
	if fi, _ := os.Stat(s.real("/usr/bin/tool")); fi.Mode().Perm() != 0o755 {
		t.Errorf("mode %v", fi.Mode())
	}
	if tx1.Action != "install" || len(tx1.Backed) != 1 || tx1.Backed[0] != "/usr/lib/libold.so" {
		t.Errorf("tx1 %+v", tx1)
	}
	v1 := snapshotTree(t, s)

	// the user changes the configuration; v2 changes it too, drops a file, adds one
	os.WriteFile(s.real("/etc/tool.conf"), []byte("mine"), 0o644)
	p2, tx2 := install(t, s, "tool", "2.0", map[string]string{
		"usr/bin/tool": "v2", "lib/libtool.so.2": "lib v2", "usr/lib/libtool.so": "->libtool.so.2",
		"usr/lib/libold.so": "packaged", "etc/tool.conf": "conf v2", "usr/share/tool/data": "d1", "usr/share/tool/new": "n",
	}, PlanOptions{})
	c := p2.Count()
	if c[Keep] != 1 || c[Same] != 2 || c["remove"] != 2 {
		t.Errorf("upgrade counts %v (remove %v)", c, p2.Remove)
	}
	if read(t, s, "/etc/tool.conf") != "mine" || read(t, s, "/etc/tool.conf.lpmnew") != "conf v2" {
		t.Error("changed configuration was not kept, or no .lpmnew")
	}
	if _, err := os.Lstat(s.real("/usr/lib/libtool.so.1")); err == nil {
		t.Error("the dropped library is still there")
	}
	if read(t, s, "/usr/bin/tool") != "v2" || tx2.Action != "upgrade" || tx2.From != "1.0" {
		t.Errorf("upgrade: %q %+v", read(t, s, "/usr/bin/tool"), tx2)
	}
	if pk, _ := s.Load("tool"); pk.Version != "2.0" {
		t.Error("manifest version")
	}
	if probs, _ := s.Verify("tool"); len(probs) != 1 || probs[0].What != "config" {
		t.Errorf("verify after upgrade: %v", probs)
	}

	// undo v2: exactly v1 again (with the user's configuration: it was never v2's)
	if _, err := s.Undo(tx2.ID, false); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(s.real("/etc/tool.conf"), []byte("conf v1"), 0o644) // v1 had it so
	if d := diffTrees(v1, snapshotTree(t, s)); len(d) > 0 {
		t.Errorf("undo of the upgrade left: %v", d)
	}
	if pk, _ := s.Load("tool"); pk.Version != "1.0" {
		t.Error("manifest after undo")
	}
	if _, err := s.Undo(tx2.ID, false); err == nil {
		t.Error("undid twice")
	}
	// undo v1: the system before lpm, with the file installed by hand
	if _, err := s.Undo(tx1.ID, false); err != nil {
		t.Fatal(err)
	}
	if d := diffTrees(before, snapshotTree(t, s)); len(d) > 0 {
		t.Errorf("undo of the install left: %v", d)
	}
	if s.Installed("tool") {
		t.Error("still installed after undoing the install")
	}
	if snaps != 4 || len(after) == 0 {
		t.Errorf("hooks: %d snapshots, after %v", snaps, after)
	}
}

func TestUndoRefusesLaterChanges(t *testing.T) {
	s := newRoot(t)
	_, tx := install(t, s, "a", "1", map[string]string{"usr/bin/a": "1"}, PlanOptions{})
	os.WriteFile(s.real("/usr/bin/a"), []byte("edited"), 0o755)
	if _, err := s.Undo(tx.ID, false); err == nil || !strings.Contains(err.Error(), "/usr/bin/a (changed)") {
		t.Fatalf("undo over a changed file: %v", err)
	}
	if read(t, s, "/usr/bin/a") != "edited" {
		t.Fatal("the refused undo changed the file")
	}
	if _, err := s.Undo(tx.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(s.real("/usr/bin/a")); err == nil {
		t.Error("forced undo kept the file")
	}
}

func TestConflicts(t *testing.T) {
	s := newRoot(t)
	install(t, s, "a", "1", map[string]string{"usr/bin/shared": "a"}, PlanOptions{})
	_, err := s.PlanInstall(&Package{Name: "b", Version: "1"}, stage(t, map[string]string{"usr/bin/shared": "b", "usr/bin/b": "b"}), PlanOptions{})
	var ce *ConflictError
	if !errors.As(err, &ce) || ce.Files["/usr/bin/shared"] != "a" {
		t.Fatalf("conflict: %v", err)
	}
	if _, err := os.Lstat(s.real("/usr/bin/b")); err == nil {
		t.Fatal("a refused plan installed something")
	}
	install(t, s, "b", "1", map[string]string{"usr/bin/shared": "b"}, PlanOptions{Replace: true})
	if o, _ := s.Owner("/usr/bin/shared"); o != "b" || read(t, s, "/usr/bin/shared") != "b" {
		t.Errorf("replace: owner %q", o)
	}
	// a link of an /opt build is never replaced
	os.Symlink("/opt/x/current/lib/libx.so", s.real("/usr/lib/libx.so"))
	s.Others = func(p string) string {
		if t, err := os.Readlink(s.real(p)); err == nil && strings.HasPrefix(t, "/opt/") {
			return "/opt build x"
		}
		return ""
	}
	if _, err := s.PlanInstall(&Package{Name: "d", Version: "1"}, stage(t, map[string]string{"usr/lib/libx.so": "d"}), PlanOptions{Replace: true}); !errors.As(err, &ce) || ce.Files["/usr/lib/libx.so"] != "/opt build x" {
		t.Errorf("replaced an /opt link: %v", err)
	}
	if o, _ := s.Owner("/lib/libx.so"); o != "/opt build x" {
		t.Errorf("owner of an /opt link: %q", o)
	}
	if u, _ := s.Unowned([]string{"/usr/lib"}); len(u) != 0 {
		t.Errorf("an /opt link is unowned: %v", u)
	}
	// a directory where a file is, and the other way round
	os.WriteFile(s.real("/usr/share/thing"), []byte("x"), 0o644)
	if _, err := s.PlanInstall(&Package{Name: "c", Version: "1"}, stage(t, map[string]string{"usr/share/thing/x": "x"}), PlanOptions{}); err == nil {
		t.Error("a directory over a file was planned")
	}
}

func TestSetuidAndSymlinkKept(t *testing.T) {
	s := newRoot(t)
	st := stage(t, map[string]string{"usr/bin/su": "su", "usr/bin/sux": "->su"})
	os.Chmod(filepath.Join(st, "usr/bin/su"), 0o755|fs.ModeSetuid)
	p, err := s.PlanInstall(&Package{Name: "su", Version: "1"}, st, PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply(p); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(s.real("/usr/bin/su"))
	if fi.Mode()&fs.ModeSetuid == 0 {
		t.Errorf("setuid lost: %v", fi.Mode())
	}
	if l, _ := os.Readlink(s.real("/usr/bin/sux")); l != "su" {
		t.Errorf("symlink %q", l)
	}
}

func TestAdoptThenUpgrade(t *testing.T) {
	s := newRoot(t)
	// installed by the LFS book long ago: one file differs from a fresh build, one is gone
	os.WriteFile(s.real("/usr/lib64/libhb.so.0.1"), []byte("old build"), 0o755)
	os.Symlink("libhb.so.0.1", s.real("/usr/lib64/libhb.so.0"))
	os.MkdirAll(s.real("/usr/include/hb"), 0o755)
	os.WriteFile(s.real("/usr/include/hb/hb.h"), []byte("h1"), 0o644)
	build := map[string]string{"usr/lib64/libhb.so.0.1": "fresh build", "usr/lib64/libhb.so.0": "->libhb.so.0.1",
		"usr/include/hb/hb.h": "h1", "usr/include/hb/gone.h": "never installed"}
	before := snapshotTree(t, s)
	rep, _, err := s.Adopt(&Package{Name: "hb", Version: "1.0", Origin: "recipe:hb"}, stage(t, build))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Recorded != 4 || len(rep.Differ) != 1 || len(rep.Missing) != 1 { // 3 files and /usr/include/hb
		t.Errorf("adopt report %+v", rep)
	}
	if d := diffTrees(before, snapshotTree(t, s)); len(d) > 0 {
		t.Fatalf("adopt changed the system: %v", d)
	}
	if probs, _ := s.Verify("hb"); len(probs) != 0 {
		t.Errorf("verify after adopt: %v (adopt records what is on disk)", probs)
	}
	if _, _, err := s.Adopt(&Package{Name: "hb", Version: "1.0"}, stage(t, build)); err == nil {
		t.Error("adopted twice")
	}
	// the upgrade drops 0.1 for 0.2: the old library goes
	_, tx := install(t, s, "hb", "2.0", map[string]string{"usr/lib64/libhb.so.0.2": "v2", "usr/lib64/libhb.so.0": "->libhb.so.0.2", "usr/include/hb/hb.h": "h2"}, PlanOptions{})
	if _, err := os.Lstat(s.real("/usr/lib64/libhb.so.0.1")); err == nil {
		t.Error("the adopted library the upgrade drops is still there")
	}
	if _, err := s.Undo(tx.ID, false); err != nil {
		t.Fatal(err)
	}
	if d := diffTrees(before, snapshotTree(t, s)); len(d) > 0 {
		t.Errorf("undo of the upgrade of an adopted package left: %v", d)
	}
}

func TestRemoveAndUnowned(t *testing.T) {
	s := newRoot(t)
	install(t, s, "a", "1", map[string]string{"usr/bin/a": "a", "usr/share/a/x": "x", "etc/a.conf": "c"}, PlanOptions{})
	install(t, s, "b", "1", map[string]string{"usr/share/a/y": "y"}, PlanOptions{}) // shares /usr/share/a
	os.WriteFile(s.real("/etc/a.conf"), []byte("mine"), 0o644)
	os.WriteFile(s.real("/usr/bin/byhand"), []byte("?"), 0o755)
	os.WriteFile(s.real("/usr/local/bin/optlink"), []byte("?"), 0o755)
	u, err := s.Unowned([]string{"/usr", "/bin", "/etc"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(u, " ") != "/usr/bin/byhand" {
		t.Errorf("unowned %v", u)
	}
	before := snapshotTree(t, s)
	rp, err := s.PlanRemove("a")
	if err != nil {
		t.Fatal(err)
	}
	if len(rp.Remove) != 2 || len(rp.KeptConfig) != 1 {
		t.Errorf("remove plan %+v", rp)
	}
	tx, err := s.Remove(rp)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(s.real("/usr/bin/a")); err == nil {
		t.Error("a's file is still there")
	}
	if read(t, s, "/usr/share/a/y") != "y" || read(t, s, "/etc/a.conf") != "mine" {
		t.Error("removed b's file or the changed configuration")
	}
	if s.Installed("a") {
		t.Error("a still has a manifest")
	}
	if _, err := s.Undo(tx.ID, false); err != nil {
		t.Fatal(err)
	}
	if d := diffTrees(before, snapshotTree(t, s)); len(d) > 0 {
		t.Errorf("undo of the removal left: %v", d)
	}
	if !s.Installed("a") {
		t.Error("undo did not bring the manifest back")
	}
}

func TestFailedApplyChangesNothing(t *testing.T) {
	s := newRoot(t)
	install(t, s, "a", "1", map[string]string{"usr/bin/a": "1", "usr/share/a/data": "1"}, PlanOptions{})
	before := snapshotTree(t, s)
	st := stage(t, map[string]string{"usr/bin/a": "2", "usr/share/a/data": "2", "usr/share/a/new": "n"})
	p, err := s.PlanInstall(&Package{Name: "a", Version: "2"}, st, PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// the staged file changes after planning: the copy is refused, everything goes back
	os.WriteFile(filepath.Join(st, "usr/share/a/new"), []byte("tampered"), 0o644)
	if _, err := s.Apply(p); err == nil {
		t.Fatal("applied a plan whose staged file changed")
	}
	if d := diffTrees(before, snapshotTree(t, s)); len(d) > 0 {
		t.Errorf("a failed apply left: %v", d)
	}
	if pk, _ := s.Load("a"); pk.Version != "1" {
		t.Error("manifest changed")
	}
	if h, _ := s.History(); len(h) != 1 {
		t.Errorf("history after a failed apply: %d transactions", len(h))
	}
}

func TestPruneTx(t *testing.T) {
	s := newRoot(t)
	for i := 0; i < 8; i++ {
		install(t, s, "a", fmt.Sprint(i), map[string]string{"usr/bin/a": fmt.Sprint(i)}, PlanOptions{})
	}
	if h, _ := s.History(); len(h) != 5 {
		t.Errorf("%d transactions kept, want 5", len(h))
	}
}

// TestAdoptPathsApproximate: a package adopted from a list (a book's) gets
// the listed paths that are on disk (a directory with what is below it),
// not other packages' files; nothing on disk changes. Its upgrade removes
// nothing on the list's word alone: those paths are Uncertain until
// RemoveUncertain, and undo restores them.
func TestAdoptPathsApproximate(t *testing.T) {
	s := newRoot(t)
	install(t, s, "other", "1", map[string]string{"usr/bin/shared": "theirs"}, PlanOptions{})
	for p, c := range map[string]string{"/usr/bin/tool": "t1", "/usr/bin/helper": "h1", "/usr/share/tool/a.dat": "a", "/usr/share/tool/sub/b.dat": "b", "/etc/tool.conf": "c"} {
		os.MkdirAll(filepath.Dir(s.real(p)), 0o755)
		os.WriteFile(s.real(p), []byte(c), 0o644)
	}
	before := snapshotTree(t, s)
	if _, _, err := s.AdoptPaths(&Package{Name: "tool", Version: "1.0"}, []string{"/usr/bin/tool"}); err == nil {
		t.Error("AdoptPaths without a Source")
	}
	rep, _, err := s.AdoptPaths(&Package{Name: "tool", Version: "1.0", Source: SourceBook},
		[]string{"/usr/bin/tool", "/usr/bin/helper", "/usr/bin/shared", "/usr/bin/absent", "/usr/share/tool", "/etc/tool.conf"})
	if err != nil {
		t.Fatal(err)
	}
	if d := diffTrees(before, snapshotTree(t, s)); len(d) > 0 {
		t.Fatalf("adopting changed the system: %v", d)
	}
	if len(rep.Owned) != 1 || !strings.HasPrefix(rep.Owned[0], "/usr/bin/shared") || len(rep.Missing) != 1 || rep.Missing[0] != "/usr/bin/absent" {
		t.Errorf("report: %+v", rep)
	}
	p, _ := s.Load("tool")
	got := map[string]bool{}
	for _, e := range p.Entries {
		got[e.Path] = true
		if e.Path == "/etc/tool.conf" && !e.Config {
			t.Error("/etc/tool.conf is not configuration")
		}
	}
	for _, want := range []string{"/usr/bin/tool", "/usr/bin/helper", "/usr/share/tool", "/usr/share/tool/a.dat", "/usr/share/tool/sub", "/usr/share/tool/sub/b.dat", "/etc/tool.conf"} {
		if !got[want] {
			t.Errorf("%s not recorded (%v)", want, got)
		}
	}
	if got["/usr/bin/shared"] || !p.Approximate() || p.Source != SourceBook {
		t.Errorf("shared recorded %v, approximate %v", got["/usr/bin/shared"], p.Approximate())
	}
	if o, _ := s.Owner("/usr/bin/shared"); o != "other" {
		t.Errorf("/usr/bin/shared owned by %q", o)
	}

	// version 2.0 has no helper, b.dat or tool.conf: they are uncertain, not removed
	plan, err := s.PlanInstall(&Package{Name: "tool", Version: "2.0"}, stage(t, map[string]string{"usr/bin/tool": "t2", "usr/share/tool/a.dat": "a2"}), PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Remove) != 0 || len(plan.Uncertain) != 3 {
		t.Fatalf("remove %v, uncertain %v", plan.Remove, plan.Uncertain)
	}
	if _, err := s.Apply(plan); err != nil {
		t.Fatal(err)
	}
	if read(t, s, "/usr/bin/helper") != "h1" {
		t.Error("an uncertain file was removed without RemoveUncertain")
	}
	if np, _ := s.Load("tool"); np.Approximate() {
		t.Error("the version installed from a build is still approximate")
	}
	if o, _ := s.Owner("/usr/bin/helper"); o != "" {
		t.Errorf("the kept file is still owned by %q", o)
	}

	// the same upgrade with RemoveUncertain removes them, and undo brings them back
	s2 := newRoot(t)
	os.MkdirAll(s2.real("/usr/bin"), 0o755)
	os.WriteFile(s2.real("/usr/bin/tool"), []byte("t1"), 0o755)
	os.WriteFile(s2.real("/usr/bin/helper"), []byte("h1"), 0o755)
	before2 := snapshotTree(t, s2)
	if _, _, err := s2.AdoptPaths(&Package{Name: "tool", Version: "1.0", Source: SourceBook}, []string{"/usr/bin/tool", "/usr/bin/helper"}); err != nil {
		t.Fatal(err)
	}
	plan, err = s2.PlanInstall(&Package{Name: "tool", Version: "2.0"}, stage(t, map[string]string{"usr/bin/tool": "t2"}), PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	plan.RemoveUncertain()
	tx, err := s2.Apply(plan)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(s2.real("/usr/bin/helper")); err == nil {
		t.Error("RemoveUncertain did not remove the file")
	}
	if _, err := s2.Undo(tx.ID, false); err != nil {
		t.Fatal(err)
	}
	if d := diffTrees(before2, snapshotTree(t, s2)); len(d) > 0 {
		t.Errorf("undo left: %v", d)
	}
}

// TestShadowed: a library installed into /usr/lib while an older copy stays
// in /usr/lib64 (searched first) is reported; not when the plan removes
// that copy (the old version of the package had it), not for directories.
func TestShadowed(t *testing.T) {
	s := newRoot(t)
	for _, p := range []string{"usr/lib64/libx.so.1", "usr/lib64/liby.so.1", "usr/lib64/pkgconfig/y.pc"} {
		os.MkdirAll(filepath.Join(s.Root, filepath.Dir(p)), 0o755)
		os.WriteFile(filepath.Join(s.Root, p), []byte("old"), 0o644)
	}
	if _, _, err := s.Adopt(&Package{Name: "x", Version: "1"}, stage(t, map[string]string{"usr/lib64/libx.so.1": "old"})); err != nil {
		t.Fatal(err)
	}
	p, err := s.PlanInstall(&Package{Name: "x", Version: "2"}, stage(t, map[string]string{"usr/lib/libx.so.1": "new"}), PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if sh := s.Shadowed(p); len(sh) != 0 {
		t.Errorf("x's own old copy is removed by the upgrade, yet: %v", sh)
	}
	p, err = s.PlanInstall(&Package{Name: "y", Version: "1"}, stage(t, map[string]string{"usr/lib/liby.so.1": "new", "usr/lib/pkgconfig/y.pc": "new", "usr/lib/pkgconfig/": ""}), PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	sh := s.Shadowed(p)
	if len(sh) != 2 || sh[0] != (Shadow{"/usr/lib/liby.so.1", "/usr/lib64/liby.so.1"}) || sh[1].Old != "/usr/lib64/pkgconfig/y.pc" {
		t.Errorf("shadowed: %v", sh)
	}
}

// Undoing an adoption forgets the record and nothing else: the files were
// there before lpm (glibc, bash…) and must stay, also with --force after
// they changed, and also for an adoption from a build (Adopt with a stage).
func TestUndoAdoptKeepsFiles(t *testing.T) {
	s := newRoot(t)
	for p, c := range map[string]string{"/usr/bin/tool": "t1", "/usr/lib/libtool.so.1": "l1", "/etc/tool.conf": "c", "/usr/bin/built": "b1"} {
		os.MkdirAll(filepath.Dir(s.real(p)), 0o755)
		os.WriteFile(s.real(p), []byte(c), 0o644)
	}
	before := snapshotTree(t, s)
	_, tx1, err := s.AdoptPaths(&Package{Name: "tool", Version: "1.0", Source: SourceBook}, []string{"/usr/bin/tool", "/usr/lib/libtool.so.1", "/etc/tool.conf"})
	if err != nil {
		t.Fatal(err)
	}
	_, tx2, err := s.Adopt(&Package{Name: "built", Version: "2"}, stage(t, map[string]string{"usr/bin/built": "b1"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Undo(tx2.ID, false); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(s.real("/etc/tool.conf"), []byte("edited"), 0o644)
	before["etc/tool.conf"] = snapshotTree(t, s)["etc/tool.conf"]
	if _, err := s.Undo(tx1.ID, true); err != nil {
		t.Fatal(err)
	}
	if d := diffTrees(before, snapshotTree(t, s)); len(d) > 0 {
		t.Fatalf("undoing an adoption changed the system: %v", d)
	}
	for _, n := range []string{"tool", "built"} {
		if p, _ := s.Load(n); p != nil {
			t.Errorf("%s is still recorded after the undo", n)
		}
	}
}

// TestHideable: what a build's install steps run without: the files of the
// documentation directories no package owns and the package's own; another
// package's stay, and so does everything outside those directories.
func TestHideable(t *testing.T) {
	s := newRoot(t)
	for _, p := range []string{"/usr/share/man/man3/a.3", "/usr/bin/a", "/usr/share/man/man3/b.3", "/usr/share/man/man3/x.3", "/usr/share/doc/x/README", "/usr/bin/sh"} {
		os.MkdirAll(s.real(filepath.Dir(p)), 0o755)
		os.WriteFile(s.real(p), []byte("x"), 0o644)
	}
	for n, files := range map[string][]string{"a": {"/usr/share/man/man3/a.3", "/usr/bin/a"}, "b": {"/usr/share/man/man3/b.3"}} {
		if _, _, err := s.AdoptPaths(&Package{Name: n, Version: "1", Source: SourceBook}, files); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Hideable("a", DocDirs)
	if err != nil {
		t.Fatal(err)
	}
	if want := "/usr/share/doc/x/README /usr/share/man/man3/a.3 /usr/share/man/man3/x.3"; strings.Join(got, " ") != want {
		t.Errorf("hideable: %v, want %s", got, want)
	}
	if got, _ := s.Hideable("new", DocDirs); strings.Join(got, " ") != "/usr/share/doc/x/README /usr/share/man/man3/x.3" {
		t.Errorf("not installed yet: %v", got)
	}
}
