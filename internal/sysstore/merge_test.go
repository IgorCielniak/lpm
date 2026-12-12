package sysstore

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// TestMerge: /usr/lib64 merged into /usr/lib (what only lib64 has moves,
// what both have alike goes, what differs stops the merge unless KeepInto;
// lib64 becomes a symlink; the manifests follow), then undone: the tree and
// the manifests are as before.
func TestMerge(t *testing.T) {
	s := newRoot(t)
	w := func(p, c string) {
		os.MkdirAll(filepath.Dir(s.real(p)), 0o755)
		os.WriteFile(s.real(p), []byte(c), 0o644)
	}
	w("/usr/lib/ld-linux-x86-64.so.2", "loader")
	w("/usr/lib/libdup.so.1", "dup")
	w("/usr/lib/pkgconfig/dup.pc", "libdir=${exec_prefix}/lib")
	w("/usr/lib/pkgconfig/z.pc", "z")
	w("/usr/lib64/libonly.so.1", "only")
	w("/usr/lib64/libdup.so.1", "dup")                     // identical
	w("/usr/lib64/pkgconfig/dup.pc", "libdir=/usr/lib64") // differs
	w("/usr/lib64/pkgconfig/only.pc", "o")
	w("/usr/lib64/glib-2.0/include/glibconfig.h", "g") // a directory only lib64 has
	os.Symlink("../lib/ld-linux-x86-64.so.2", s.real("/usr/lib64/ld-linux-x86-64.so.2"))
	os.Symlink("libonly.so.1", s.real("/usr/lib64/libonly.so"))
	for _, pk := range []*Package{
		{Name: "glibc", Version: "2.44", Source: SourceBook, Entries: []Entry{
			{Path: "/usr/lib/ld-linux-x86-64.so.2", Type: "f"}, {Path: "/usr/lib64", Type: "d"},
			{Path: "/usr/lib64/ld-linux-x86-64.so.2", Type: "l", Target: "../lib/ld-linux-x86-64.so.2"}}},
		{Name: "only", Version: "1", Entries: []Entry{{Path: "/usr/lib64/libonly.so.1", Type: "f"}, {Path: "/usr/lib64/libonly.so", Type: "l"},
			{Path: "/usr/lib64/glib-2.0/include/glibconfig.h", Type: "f"}}},
		{Name: "other", Version: "1", Entries: []Entry{{Path: "/usr/lib/pkgconfig/z.pc", Type: "f"}}},
	} {
		if err := s.save(pk); err != nil {
			t.Fatal(err)
		}
	}
	before := snapshotTree(t, s)
	manifests := func() map[string][]string {
		out := map[string][]string{}
		pkgs, _ := s.List()
		for _, p := range pkgs {
			for _, e := range p.Entries {
				out[p.Name] = append(out[p.Name], e.Path)
			}
		}
		return out
	}
	m0 := manifests()

	p, err := s.PlanMerge("/usr/lib64", "/usr/lib", false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(p.Moves, []string{"glib-2.0", "libonly.so", "libonly.so.1", "pkgconfig/only.pc"}) ||
		!slices.Equal(p.Drops, []string{"ld-linux-x86-64.so.2", "libdup.so.1"}) || !slices.Equal(p.Differ, []string{"pkgconfig/dup.pc"}) {
		t.Fatalf("plan: moves %q drops %q differ %q", p.Moves, p.Drops, p.Differ)
	}
	if _, err := s.Merge(p); err == nil || !strings.Contains(err.Error(), "pkgconfig/dup.pc") {
		t.Fatalf("a merge with a differing file went ahead: %v", err)
	}
	if !reflect.DeepEqual(snapshotTree(t, s), before) {
		t.Fatal("the refused merge changed the tree")
	}

	p, _ = s.PlanMerge("/usr/lib64", "/usr/lib", true)
	tx, err := s.Merge(p)
	if err != nil {
		t.Fatal(err)
	}
	if l, err := os.Readlink(s.real("/usr/lib64")); err != nil || l != "lib" {
		t.Fatalf("/usr/lib64 is not a symlink to lib: %q %v", l, err)
	}
	for p, want := range map[string]string{"/usr/lib/libonly.so.1": "only", "/usr/lib/glib-2.0/include/glibconfig.h": "g",
		"/usr/lib/pkgconfig/dup.pc": "libdir=${exec_prefix}/lib", "/usr/lib64/libonly.so.1": "only", "/usr/lib/libdup.so.1": "dup"} {
		if b, err := os.ReadFile(s.real(p)); err != nil || string(b) != want {
			t.Errorf("%s after the merge: %q %v", p, b, err)
		}
	}
	m1 := manifests()
	if !slices.Equal(m1["glibc"], []string{"/usr/lib/ld-linux-x86-64.so.2"}) ||
		!slices.Equal(m1["only"], []string{"/usr/lib/glib-2.0/include/glibconfig.h", "/usr/lib/libonly.so", "/usr/lib/libonly.so.1"}) ||
		!slices.Equal(m1["other"], m0["other"]) {
		t.Errorf("manifests after the merge: %q", m1)
	}
	if _, err := s.PlanMerge("/usr/lib64", "/usr/lib", false); err == nil {
		t.Error("planned a merge of a merged directory")
	}

	if _, err := s.Undo(tx.ID, false); err != nil {
		t.Fatal(err)
	}
	if got := snapshotTree(t, s); !reflect.DeepEqual(got, before) {
		for k, v := range before {
			if got[k] != v {
				t.Errorf("after undo %s: %q, before %q", k, got[k], v)
			}
		}
		for k := range got {
			if _, ok := before[k]; !ok {
				t.Errorf("after undo, new: %s", k)
			}
		}
	}
	if !reflect.DeepEqual(manifests(), m0) {
		t.Errorf("manifests after undo: %q", manifests())
	}
}

// TestShadowedMerged: with /usr/lib64 a symlink to lib, a library in
// /usr/lib is not hidden by "itself" in /usr/lib64.
func TestShadowedMerged(t *testing.T) {
	s := newRoot(t)
	os.MkdirAll(s.real("/usr/lib"), 0o755)
	os.RemoveAll(s.real("/usr/lib64"))
	if err := os.Symlink("lib", s.real("/usr/lib64")); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(s.real("/usr/lib/libx.so.1"), []byte("old"), 0o644)
	p, err := s.PlanInstall(&Package{Name: "x", Version: "2"}, stage(t, map[string]string{"usr/lib/libx.so.1": "new"}), PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if sh := s.Shadowed(p); len(sh) != 0 {
		t.Errorf("Shadowed = %v", sh)
	}
}
