package store

import (
	"sort"
	"sync"
	"time"
)

// Change is one package changed by a transaction. From is "" for a new
// package, To is "" for a removed one.
type Change struct {
	Name string `json:"name"`
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
}

// Tx describes a store transaction for listeners (history, user hooks).
type Tx struct {
	Store      string    `json:"store"`
	Op         string    `json:"op"` // install, remove, repair, rollback, build, …
	Changes    []Change  `json:"changes"`
	Generation int       `json:"generation"` // generation after the transaction
	Start      time.Time `json:"start"`
	End        time.Time `json:"end"`
	Err        string    `json:"error,omitempty"`
}

var (
	listenMu sync.Mutex
	before   []func(*Store, *Tx) error
	after    []func(*Store, *Tx)
)

// OnBeforeTransaction registers fn to run before a transaction changes a
// store. An error aborts the transaction.
func OnBeforeTransaction(fn func(*Store, *Tx) error) {
	listenMu.Lock()
	defer listenMu.Unlock()
	before = append(before, fn)
}

// OnTransaction registers fn to run after every transaction (also failed
// ones: Tx.Err is set).
func OnTransaction(fn func(*Store, *Tx)) {
	listenMu.Lock()
	defer listenMu.Unlock()
	after = append(after, fn)
}

func (s *Store) transaction(op string, plan *Plan, run func() error) error {
	tx := &Tx{Store: s.Src.Name, Op: op, Start: time.Now()}
	for _, p := range plan.Install {
		c := Change{Name: p.Name, To: p.Version}
		if old := s.State.Packages[p.Name]; old != nil {
			c.From = old.Pkg.Version
		}
		tx.Changes = append(tx.Changes, c)
	}
	for _, n := range plan.Remove {
		c := Change{Name: n}
		if old := s.State.Packages[n]; old != nil {
			c.From = old.Pkg.Version
		}
		tx.Changes = append(tx.Changes, c)
	}
	sort.Slice(tx.Changes, func(i, j int) bool { return tx.Changes[i].Name < tx.Changes[j].Name })
	listenMu.Lock()
	b := append([]func(*Store, *Tx) error{}, before...)
	a := append([]func(*Store, *Tx){}, after...)
	listenMu.Unlock()
	for _, fn := range b {
		if err := fn(s, tx); err != nil {
			return err
		}
	}
	err := run()
	tx.End = time.Now()
	tx.Generation = s.State.Generation
	if err != nil {
		tx.Err = err.Error()
	}
	for _, fn := range a {
		fn(s, tx)
	}
	return err
}
