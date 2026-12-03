package store

import (
	"errors"
	"testing"

	"github.com/IgorCielniak/getod/internal/config"
	"github.com/IgorCielniak/getod/internal/pkg"
)

func TestTransactionEvents(t *testing.T) {
	s := &Store{Src: &config.Source{Name: "x"}, State: &State{Packages: map[string]*Installed{
		"a": {Pkg: &pkg.Package{Name: "a", Version: "1"}}, "b": {Pkg: &pkg.Package{Name: "b", Version: "2"}}}}}
	listenMu.Lock()
	ob, oa := before, after
	listenMu.Unlock()
	t.Cleanup(func() {
		listenMu.Lock()
		before, after = ob, oa
		listenMu.Unlock()
	})
	var got *Tx
	OnTransaction(func(_ *Store, tx *Tx) { got = tx })
	veto := errors.New("vetoed")
	block := false
	OnBeforeTransaction(func(_ *Store, tx *Tx) error {
		if block {
			return veto
		}
		return nil
	})
	plan := &Plan{Install: []*pkg.Package{{Name: "a", Version: "3"}, {Name: "c", Version: "1"}}, Remove: []string{"b"}}
	if err := s.transaction("install", plan, func() error { s.State.Generation = 7; return nil }); err != nil {
		t.Fatal(err)
	}
	want := []Change{{"a", "1", "3"}, {"b", "2", ""}, {"c", "", "1"}}
	if got == nil || got.Generation != 7 || got.Op != "install" || len(got.Changes) != 3 {
		t.Fatalf("%+v", got)
	}
	for i := range want {
		if got.Changes[i] != want[i] {
			t.Fatalf("change %d: %+v", i, got.Changes[i])
		}
	}
	block = true
	ran := false
	if err := s.transaction("remove", plan, func() error { ran = true; return nil }); !errors.Is(err, veto) || ran {
		t.Fatal("before-listener must be able to abort")
	}
}
