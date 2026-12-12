package hostcmd

import (
	"fmt"
	"sort"
	"strings"

	"github.com/IgorCielniak/lpm/internal/cli"
	"github.com/IgorCielniak/lpm/internal/ui"
)

// sysMergeLib64 merges /usr/lib64 into /usr/lib (lpm sys merge-lib64).
func (a app) sysMergeLib64() error {
	s := a.sysStore()
	plan, err := s.PlanMerge("/usr/lib64", "/usr/lib", a.Opts.Bool("keep-usr-lib"))
	if err != nil {
		return err
	}
	fmt.Printf("%s /usr/lib64 into /usr/lib: %s move, %s both have alike go from /usr/lib64 (kept in the backup)\n",
		ui.Bold("merge"), ui.NOf(len(plan.Moves), "path"), ui.NOf(len(plan.Drops), "path"))
	for _, d := range plan.Drops {
		a.Env.Logf("alike: /usr/lib64/%s", d)
	}
	if len(plan.Differ) > 0 {
		fmt.Printf("  both have these, differently (--keep-usr-lib keeps /usr/lib's, /usr/lib64's goes to the backup):\n")
		for _, d := range plan.Differ {
			fmt.Printf("    %s\n", d)
		}
	}
	var names []string
	for n := range plan.After {
		names = append(names, n)
	}
	sort.Strings(names)
	if len(names) > 0 {
		fmt.Printf("  the manifests of %s name /usr/lib64 paths: they become /usr/lib ones\n", strings.Join(names, ", "))
	}
	fmt.Println("  then /usr/lib64 is a symlink to lib (/lib64, the loader's directory, stays as it is)")
	if len(plan.Differ) > 0 && !plan.KeepInto {
		return fmt.Errorf("both directories have %s, differently: compare them, then run again with --keep-usr-lib to keep /usr/lib's", ui.NOf(len(plan.Differ), "file"))
	}
	if a.Dry() {
		return nil
	}
	if !ui.Confirm("Merge (lpm sys undo reverts it)?") {
		return &cli.ExitError{Code: 1}
	}
	release, err := a.LockState()
	if err != nil {
		return err
	}
	defer release()
	tx, err := s.Merge(plan)
	if tx != nil {
		cli.ShowSnapshot(tx.Snapshot)
	}
	if err != nil {
		return err
	}
	ui.Info("merged: /usr/lib64 is a symlink to lib (transaction %s: `lpm sys undo %s` goes back)", tx.ID, tx.ID)
	return nil
}
