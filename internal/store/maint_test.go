package store

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/IgorCielniak/getod/internal/backend"
)

func TestVerifyAndReinstall(t *testing.T) {
	f := newFixture(t)
	f.add("app", "1", "", map[string]string{"usr/bin/app": "app1", "usr/share/app/data": "d",
		"usr/bin/app-link": "->app", "usr/bin/opt-link": "->/usr/lib/optional.so", "etc/mtab": "->/proc/self/mounts"})
	st := f.install("app")
	res, err := st.Verify(nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Packages != 1 || res.Files == 0 {
		t.Fatalf("result: %+v", res)
	}
	if len(res.Issues) != 1 || res.Issues[0] != (Issue{"app", "usr/bin/opt-link", IssueDangling}) || res.Issues[0].Serious() {
		t.Fatalf("a clean store reports only the dangling optional link: %+v", res.Issues)
	}
	// damage: delete a file, turn another into a directory, break a directory
	os.Remove(filepath.Join(st.Root, "usr/bin/app"))
	os.Remove(filepath.Join(st.Root, "usr/share/app/data"))
	os.Mkdir(filepath.Join(st.Root, "usr/share/app/data"), 0o755)
	res, _ = st.Verify([]string{"app", "unknown"})
	got := map[string]string{}
	for _, is := range res.Issues {
		got[is.Path] = is.Kind
	}
	want := map[string]string{"usr/bin/app": IssueMissing, "usr/share/app/data": IssueIsDir,
		"usr/bin/app-link": IssueDangling, "usr/bin/opt-link": IssueDangling}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("issues %v, want %v", got, want)
	}
	os.Remove(filepath.Join(st.Root, "usr/share/app/data"))

	if _, err := st.PlanReinstall([]string{"nope"}); err == nil {
		t.Fatal("reinstalling a missing package must fail")
	}
	plan, err := st.PlanReinstall([]string{"app"})
	if err != nil || len(plan.Install) != 1 || !plan.Explicit["app"] {
		t.Fatalf("plan %+v %v", plan, err)
	}
	if err := st.Apply(context.Background(), plan, ApplyOpts{Op: "reinstall", NoScripts: true}); err != nil {
		t.Fatal(err)
	}
	if v, ok := f.read(st, "usr/bin/app"); !ok || v != "app1" {
		t.Fatalf("reinstall did not restore the file: %q", v)
	}
	if res, _ := st.Verify(nil); len(res.Issues) != 1 {
		t.Fatalf("after reinstall: %+v", res.Issues)
	}
	if !st.State.Packages["app"].Explicit || st.State.Generation != 2 {
		t.Fatalf("state after reinstall: gen %d", st.State.Generation)
	}
}

func TestGenerationsPruneAndCacheRefs(t *testing.T) {
	f := newFixture(t)
	p1 := f.add("app", "1", "", map[string]string{"usr/bin/app": "1"})
	f.install("app")
	p2 := f.add("app", "2", "", map[string]string{"usr/bin/app": "2"})
	f.upgrade()
	p3 := f.add("app", "3", "", map[string]string{"usr/bin/app": "3"})
	st := f.upgrade()
	if g := st.Generations(); !reflect.DeepEqual(g, []int{1, 2, 3}) {
		t.Fatalf("generations %v", g)
	}
	if pr := st.PrunableGenerations(2); !reflect.DeepEqual(pr, []int{1}) {
		t.Fatalf("prunable(2) = %v", pr)
	}
	if pr := st.PrunableGenerations(0); !reflect.DeepEqual(pr, []int{1, 2}) {
		t.Fatalf("prunable(0) keeps the current one: %v", pr)
	}
	refs := map[string]bool{}
	st.CacheRefs(refs, map[int]bool{1: true})
	for _, c := range []struct {
		file string
		want bool
	}{
		{backend.CacheFile(f.env.Paths, "t", p1), false},
		{backend.CacheFile(f.env.Paths, "t", p2), true},
		{backend.CacheFile(f.env.Paths, "t", p3), true},
	} {
		if refs[c.file] != c.want {
			t.Errorf("%s referenced=%v want %v", filepath.Base(c.file), refs[c.file], c.want)
		}
	}
	if err := st.RemoveGeneration(1); err != nil {
		t.Fatal(err)
	}
	if err := st.RemoveGeneration(3); err == nil {
		t.Fatal("the current generation must not be removable")
	}
	if g := st.Generations(); !reflect.DeepEqual(g, []int{2, 3}) {
		t.Fatalf("after prune: %v", g)
	}
}

func TestSetExplicit(t *testing.T) {
	f := newFixture(t)
	f.add("lib", "1", "", map[string]string{"usr/lib/lib.so": "x"})
	f.add("app", "1", "lib", map[string]string{"usr/bin/app": "x"})
	st := f.install("app")
	changed, err := st.SetExplicit([]string{"lib", "app"}, true)
	if err != nil || !reflect.DeepEqual(changed, []string{"lib"}) {
		t.Fatalf("changed %v err %v", changed, err)
	}
	if !f.store().State.Packages["lib"].Explicit {
		t.Fatal("explicit flag not saved")
	}
	if _, err := st.SetExplicit([]string{"ghost"}, false); err == nil {
		t.Fatal("unknown package must fail")
	}
}
