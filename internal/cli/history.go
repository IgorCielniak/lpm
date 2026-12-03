package cli

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/IgorCielniak/getod/internal/backend"
	"github.com/IgorCielniak/getod/internal/config"
	"github.com/IgorCielniak/getod/internal/db"
	"github.com/IgorCielniak/getod/internal/export"
	"github.com/IgorCielniak/getod/internal/store"
	"github.com/IgorCielniak/getod/internal/ui"
)

func init() {
	register(&command{name: "history", args: "[ID] [--limit N] [--json] [-s source] [-v]",
		help: `Show the transaction log, newest first

Every store transaction (install, upgrade, remove, rollback, undo, repair,
reinstall, build) and every host program or native install/removal is
appended to history.jsonl in the getod data directory. Changes read
+new, -removed, name old→new, ~reinstalled. 'getod history ID' shows one
entry in full; --limit 0 shows everything.`,
		run: cmdHistory})
	register(&command{name: "undo", lock: true, args: "[-s source] [-n] [-y] [--no-scripts]",
		help: `Revert the most recent store transaction

The store is returned to the generation before that transaction, with the
packages taken from the download cache (as 'getod rollback' does). Repeated
undos walk further back; transactions already undone and undos themselves
are skipped. Host programs and native packages are not reverted.`,
		run: cmdUndo})
	store.OnTransaction(func(s *store.Store, tx *store.Tx) {
		e := histEntry{Tx: *tx, Cmd: cmdLine()}
		if tx.Op == "undo" && tx.Err == "" {
			e.Undoes, undoing = undoing, 0
		}
		if err := appendHistory(s.Env.Paths, e); err != nil {
			s.Env.Warnf("history: %v", err)
		}
	})
}

// histEntry is one line of history.jsonl. ID is the 1-based line number
// (assigned when reading; the file is append-only).
type histEntry struct {
	ID int `json:"id,omitempty"`
	store.Tx
	Cmd    []string `json:"cmd,omitempty"`
	Undoes int      `json:"undoes,omitempty"` // ID of the transaction an undo reverted
}

// undoing is the history ID the running `getod undo` reverts.
var undoing int

func cmdLine() []string {
	if len(os.Args) > 1 {
		return append([]string{}, os.Args[1:]...)
	}
	return nil
}

func historyPath(p config.Paths) string { return filepath.Join(p.Data, "history.jsonl") }

func appendHistory(p config.Paths, e histEntry) error {
	e.ID = 0
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(p.Data, 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(historyPath(p), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// noteHistory records a change outside the stores (host programs, native
// packages); failures to write are only logged.
func (a *App) noteHistory(where, op string, changes []store.Change) {
	if len(changes) == 0 {
		return
	}
	now := time.Now()
	e := histEntry{Tx: store.Tx{Store: where, Op: op, Changes: changes, Start: now, End: now}, Cmd: cmdLine()}
	if err := appendHistory(a.Cfg.Paths, e); err != nil {
		a.Env.Logf("history: %v", err)
	}
}

// noteProgram records a host program install, upgrade (old != nil) or
// removal (to == "").
func (a *App) noteProgram(key string, old *db.Program, to string) {
	c := store.Change{Name: key, To: to}
	op := "install"
	if old != nil {
		c.From = old.Version
		op = "upgrade"
	}
	if to == "" {
		op = "remove"
	}
	a.noteHistory("program", op, []store.Change{c})
}

// noteNative records packages installed or removed with the host manager.
func (a *App) noteNative(op string, names []string) {
	var ch []store.Change
	for _, n := range names {
		ch = append(ch, store.Change{Name: n})
	}
	a.noteHistory("native", op, ch)
}

// readHistory returns all entries, oldest first. A missing file is empty.
func readHistory(p config.Paths) ([]histEntry, error) {
	f, err := os.Open(historyPath(p))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []histEntry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 64<<20)
	line := 0
	for sc.Scan() {
		line++
		var e histEntry
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue // a torn or foreign line: keep numbering stable
		}
		e.ID = line
		out = append(out, e)
	}
	return out, sc.Err()
}

// summarizeChanges renders changes compactly; max limits how many are
// listed (0 = all).
func summarizeChanges(op string, ch []store.Change, max int) string {
	var parts []string
	for _, c := range ch {
		var s string
		switch {
		case c.From == "" && c.To == "":
			if op == "remove" {
				s = "-" + c.Name
			} else {
				s = "+" + c.Name
			}
		case c.From == "":
			s = "+" + c.Name
		case c.To == "":
			s = "-" + c.Name
		case c.From == c.To:
			s = "~" + c.Name
		default:
			s = c.Name + " " + c.From + "→" + c.To
		}
		parts = append(parts, s)
	}
	if max > 0 && len(parts) > max {
		n := len(parts) - max
		parts = append(parts[:max:max], fmt.Sprintf("… %d more", n))
	}
	return strings.Join(parts, ", ")
}

func inSelection(sel, name string) bool {
	if sel == "" {
		return true
	}
	for _, s := range strings.Split(sel, ",") {
		if strings.TrimSpace(s) == name {
			return true
		}
	}
	return false
}

func cmdHistory(a *App) error {
	all, err := readHistory(a.Cfg.Paths)
	if err != nil {
		return err
	}
	if len(a.Opts.Pos) == 1 {
		id, err := strconv.Atoi(strings.TrimPrefix(a.Opts.Pos[0], "#"))
		if err != nil {
			return fmt.Errorf("usage: getod history [ID]")
		}
		for _, e := range all {
			if e.ID == id {
				return showHistoryEntry(a, e)
			}
		}
		return fmt.Errorf("no history entry %d", id)
	}
	sel := a.Opts.Value("s", "source")
	var rows []histEntry
	for i := len(all) - 1; i >= 0; i-- {
		if inSelection(sel, all[i].Store) {
			rows = append(rows, all[i])
		}
	}
	def := 25
	if a.Opts.Bool("json") {
		def = 0
	}
	if n := a.Opts.Int(def, "limit"); n > 0 && len(rows) > n {
		rows = rows[:n]
	}
	if a.Opts.Bool("json") {
		if rows == nil {
			rows = []histEntry{}
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(rows)
	}
	if len(rows) == 0 {
		ui.Info("No transactions recorded yet")
		return nil
	}
	max := 6
	if a.Env.Verbose {
		max = 0
	}
	undone := undoneIDs(all)
	w := ui.Table(os.Stdout)
	for _, e := range rows {
		mark := ""
		switch {
		case e.Err != "":
			mark = " " + ui.Red("✗ failed")
		case undone[e.ID]:
			mark = " " + ui.Dim("(undone)")
		case e.Undoes > 0:
			mark = " " + ui.Dim(fmt.Sprintf("(of #%d)", e.Undoes))
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s%s\n", ui.Dim(fmt.Sprintf("#%d", e.ID)), e.Start.Local().Format("2006-01-02 15:04"),
			ui.Magenta(e.Store), ui.Bold(e.Op), summarizeChanges(e.Op, e.Changes, max), mark)
	}
	return w.Flush()
}

func showHistoryEntry(a *App, e histEntry) error {
	if a.Opts.Bool("json") {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(e)
	}
	fmt.Printf("%s %s %s\n", ui.Bold(fmt.Sprintf("#%d", e.ID)), ui.Magenta(e.Store), ui.Bold(e.Op))
	fmt.Printf("  time        %s (%s)\n", e.Start.Local().Format("2006-01-02 15:04:05"), e.End.Sub(e.Start).Round(time.Millisecond))
	if e.Generation > 0 {
		fmt.Printf("  generation  %d\n", e.Generation)
	}
	if len(e.Cmd) > 0 {
		fmt.Printf("  command     getod %s\n", strings.Join(e.Cmd, " "))
	}
	if e.Undoes > 0 {
		fmt.Printf("  undoes      #%d\n", e.Undoes)
	}
	if e.Err != "" {
		fmt.Printf("  %s       %s\n", ui.Red("error"), e.Err)
	}
	for _, c := range e.Changes {
		line := summarizeChanges(e.Op, []store.Change{c}, 0)
		if c.From == "" && c.To != "" {
			line += " " + c.To
		}
		fmt.Printf("    %s\n", line)
	}
	return nil
}

// undoneIDs returns the IDs reverted by successful undos.
func undoneIDs(all []histEntry) map[int]bool {
	m := map[int]bool{}
	for _, e := range all {
		if e.Op == "undo" && e.Err == "" && e.Undoes > 0 {
			m[e.Undoes] = true
		}
	}
	return m
}

// revertible reports whether undo can act on e: a successful store
// transaction that changed package versions.
func revertible(e histEntry) bool {
	if e.Err != "" || e.Op == "undo" || e.Store == "program" || e.Store == "native" || e.Generation < 1 {
		return false
	}
	for _, c := range e.Changes {
		if c.From != c.To {
			return true
		}
	}
	return false
}

// pickUndo finds the newest transaction to revert. sel restricts stores
// (comma list); exists filters out stores that are gone. Entries older than
// a store's creation (its generation 1) belong to an earlier, destroyed
// store of the same name and are never picked.
func pickUndo(all []histEntry, sel string, exists func(string) bool) *histEntry {
	undone := undoneIDs(all)
	created := map[string]bool{}
	for i := len(all) - 1; i >= 0; i-- {
		e := all[i]
		if created[e.Store] {
			continue
		}
		if e.Err == "" && e.Generation == 1 {
			created[e.Store] = true
		}
		if undone[e.ID] || !revertible(e) || !inSelection(sel, e.Store) {
			continue
		}
		if exists != nil && !exists(e.Store) {
			continue
		}
		return &all[i]
	}
	return nil
}

// lastGeneration is the generation the newest successful transaction of
// store name left behind (0 if none).
func lastGeneration(all []histEntry, name string) int {
	for i := len(all) - 1; i >= 0; i-- {
		if e := all[i]; e.Store == name && e.Err == "" {
			return e.Generation
		}
	}
	return 0
}

func cmdUndo(a *App) error {
	all, err := readHistory(a.Cfg.Paths)
	if err != nil {
		return err
	}
	e := pickUndo(all, a.Opts.Value("s", "source"), func(n string) bool {
		return a.Cfg.Source(n) != nil && store.Exists(a.Cfg.Paths, n)
	})
	if e == nil {
		return errors.New("nothing to undo (see `getod history`)")
	}
	st, err := store.Open(a.Env, a.Cfg.Source(e.Store))
	if err != nil {
		return err
	}
	target := e.Generation - 1
	desc := fmt.Sprintf("#%d (%s %s, %s)", e.ID, e.Store, e.Op, e.Start.Local().Format("2006-01-02 15:04"))
	if last := lastGeneration(all, e.Store); last != st.State.Generation {
		return fmt.Errorf("cannot undo %s: %s is at generation %d but its history ends at generation %d (changed by an older getod?); use `getod rollback %s --to N`",
			desc, e.Store, st.State.Generation, last, e.Store)
	}
	if target < 1 {
		return fmt.Errorf("cannot undo %s: it created the %s store; remove the whole store with `getod destroy %s`", desc, e.Store, e.Store)
	}
	plan, err := st.PlanRollback(target)
	if err != nil {
		return fmt.Errorf("cannot undo %s: generation %d of %s is gone (pruned by `getod gc`?)", desc, target, e.Store)
	}
	var missing []string
	for _, p := range plan.Install {
		if _, err := os.Stat(backend.CacheFile(a.Cfg.Paths, e.Store, p)); err != nil {
			missing = append(missing, p.NV())
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("cannot undo %s: no longer in the package cache: %s", desc, strings.Join(missing, ", "))
	}
	fmt.Printf("Undoing %s: %s\n", desc, summarizeChanges(e.Op, e.Changes, 6))
	if plan.Empty() {
		ui.Info("%s already matches generation %d", e.Store, target)
		return nil
	}
	fmt.Printf("Returning %s to generation %d:\n", e.Store, target)
	printRollbackPlan(st, plan)
	if a.Opts.Bool("dry-run", "n") {
		return nil
	}
	if !ui.Confirm("Proceed?") {
		return &exitError{code: 1}
	}
	undoing = e.ID
	return a.applyRollback(st, plan, "undo")
}

func printRollbackPlan(st *store.Store, plan *store.Plan) {
	for _, p := range plan.Install {
		if old := st.State.Packages[p.Name]; old != nil {
			fmt.Printf("  %s %s %s\n", ui.Cyan("change"), p.Name, ui.Dim(old.Pkg.Version+" → ")+p.Version)
		} else {
			fmt.Printf("  %s %s %s\n", ui.Green("install"), p.Name, p.Version)
		}
	}
	for _, n := range plan.Remove {
		fmt.Printf("  %s %s %s\n", ui.Red("remove"), n, ui.Dim(st.State.Packages[n].Pkg.Version))
	}
}

// applyRollback applies a plan computed by PlanRollback from the package
// cache and refreshes the store's exported commands.
func (a *App) applyRollback(st *store.Store, plan *store.Plan, op string) error {
	name := st.Src.Name
	for _, n := range plan.Remove {
		export.RemoveShims(a.Global, a.Cfg.Paths, name, n)
		export.RemoveDesktop(a.Global, name, n)
	}
	if err := st.ApplyCached(plan, store.ApplyOpts{NoScripts: a.Opts.Bool("no-scripts"), Op: op}); err != nil {
		return err
	}
	for _, inst := range st.State.Packages {
		if inst.Explicit {
			export.Shims(a.Global, a.Cfg.Paths, a.Cfg.Settings.ExportMode, name, inst.Pkg.Name, export.Commands(commandFiles(st, inst)), false)
		}
	}
	return a.saveGlobal()
}
