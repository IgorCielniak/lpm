package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	"github.com/IgorCielniak/getod/internal/config"
	"github.com/IgorCielniak/getod/internal/pkg"
	"github.com/IgorCielniak/getod/internal/store"
)

func TestHistoryRoundTrip(t *testing.T) {
	p := config.Paths{Data: t.TempDir()}
	if all, err := readHistory(p); err != nil || len(all) != 0 {
		t.Fatalf("missing file: %v %v", all, err)
	}
	appendHistory(p, histEntry{Tx: store.Tx{Store: "alpine", Op: "install", Generation: 1,
		Changes: []store.Change{{Name: "jq", To: "1.7"}}}, Cmd: []string{"install", "jq"}})
	f, _ := os.OpenFile(historyPath(p), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("{torn\n")
	f.Close()
	appendHistory(p, histEntry{Tx: store.Tx{Store: "alpine", Op: "undo", Generation: 2}, Undoes: 1})
	all, err := readHistory(p)
	if err != nil || len(all) != 2 {
		t.Fatalf("%v %v", all, err)
	}
	if all[0].ID != 1 || all[1].ID != 3 || all[1].Undoes != 1 || all[0].Cmd[1] != "jq" || all[0].Changes[0].To != "1.7" {
		t.Fatalf("entries: %+v", all)
	}
}

func TestSummarizeChanges(t *testing.T) {
	ch := []store.Change{{Name: "a", From: "1", To: "2"}, {Name: "b", To: "3"}, {Name: "c", From: "1"}, {Name: "d", From: "4", To: "4"}}
	if got := summarizeChanges("install", ch, 0); got != "a 1→2, +b, -c, ~d" {
		t.Errorf("got %q", got)
	}
	if got := summarizeChanges("install", ch, 2); got != "a 1→2, +b, … 2 more" {
		t.Errorf("got %q", got)
	}
	if got := summarizeChanges("remove", []store.Change{{Name: "htop"}}, 0); got != "-htop" {
		t.Errorf("native remove: %q", got)
	}
}

func TestPickUndo(t *testing.T) {
	e := func(id int, st, op string, gen int, err string, undoes int, ch ...store.Change) histEntry {
		if ch == nil {
			ch = []store.Change{{Name: "x", To: "1"}}
		}
		return histEntry{ID: id, Tx: store.Tx{Store: st, Op: op, Generation: gen, Err: err, Changes: ch}, Undoes: undoes}
	}
	all := []histEntry{
		e(1, "alpine", "install", 1, "", 0),
		e(2, "arch", "install", 1, "", 0),
		e(3, "alpine", "install", 2, "", 0),
		e(4, "alpine", "install", 2, "boom", 0),                                            // failed
		e(5, "program", "install", 0, "", 0),                                               // not a store
		e(6, "alpine", "reinstall", 3, "", 0, store.Change{Name: "x", From: "1", To: "1"}), // no version change
		e(7, "alpine", "install", 4, "", 0),
		e(8, "alpine", "undo", 5, "", 7),
	}
	id := func(h *histEntry) int {
		if h == nil {
			return 0
		}
		return h.ID
	}
	if got := id(pickUndo(all, "", nil)); got != 3 {
		t.Errorf("newest revertible = #%d, want #3", got)
	}
	if got := id(pickUndo(all, "arch", nil)); got != 2 {
		t.Errorf("-s arch = #%d", got)
	}
	if got := id(pickUndo(all, "", func(s string) bool { return s != "alpine" })); got != 2 {
		t.Errorf("gone stores are skipped: #%d", got)
	}
	all = append(all, e(9, "alpine", "undo", 6, "", 3))
	if got := id(pickUndo(all, "alpine", nil)); got != 1 {
		t.Errorf("after undoing #3: #%d", got)
	}
	// the store is destroyed and created again: older entries are out of reach
	all = append(all, e(10, "alpine", "install", 1, "", 0), e(11, "alpine", "install", 2, "", 0), e(12, "alpine", "undo", 3, "", 11))
	if got := id(pickUndo(all, "alpine", nil)); got != 10 {
		t.Errorf("recreated store: #%d, want #10", got)
	}
	if lastGeneration(all, "alpine") != 3 || lastGeneration(all, "arch") != 1 || lastGeneration(all, "void") != 0 {
		t.Error("lastGeneration")
	}
}

func TestLockSpec(t *testing.T) {
	ix := &pkg.Index{Backend: "apk", Packages: []*pkg.Package{{Name: "jq", Version: "1.7"}, {Name: "jq", Version: "1.8"}, {Name: "tree", Version: "2.1"}}}
	ix.Build()
	cases := []struct {
		p        lockPkg
		inst     map[string]string
		spec     string
		warn, ok bool
	}{
		{lockPkg{Name: "jq", Version: "1.7"}, nil, "alpine:jq=1.7", false, true},
		{lockPkg{Name: "tree", Version: "2.0"}, nil, "alpine:tree", true, true},
		{lockPkg{Name: "tree", Version: "2.0"}, map[string]string{"tree": "2.0"}, "alpine:tree=2.0", false, true},
		{lockPkg{Name: "gone", Version: "1"}, nil, "", true, false},
	}
	for _, c := range cases {
		spec, warn, ok := lockSpec("alpine", c.p, ix, c.inst)
		if spec != c.spec || (warn != "") != c.warn || ok != c.ok {
			t.Errorf("%+v: %q %q %v", c.p, spec, warn, ok)
		}
	}
	if buildRef("main@abc1234") != "abc1234" || buildRef("v1.2") != "v1.2" {
		t.Error("buildRef")
	}
}

func TestUnreferencedCache(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"a/keep.apk", "a/keep.apk.sig2", "a/old.apk", "a/old.apk.sig", "b/x.deb", "a/y.part"} {
		os.MkdirAll(filepath.Join(dir, filepath.Dir(f)), 0o755)
		os.WriteFile(filepath.Join(dir, f), []byte("12345"), 0o644)
	}
	files, size := unreferencedCache(dir, map[string]bool{filepath.Join(dir, "a/keep.apk"): true})
	for i := range files {
		files[i], _ = filepath.Rel(dir, files[i])
	}
	sort.Strings(files)
	if want := []string{"a/old.apk", "a/old.apk.sig", "a/y.part", "b/x.deb"}; !reflect.DeepEqual(files, want) || size != 20 {
		t.Fatalf("%v %d", files, size)
	}
	if genRanges([]int{1, 2, 3, 5, 7, 8}) != "1-3, 5, 7-8" {
		t.Error(genRanges([]int{1, 2, 3, 5, 7, 8}))
	}
}
