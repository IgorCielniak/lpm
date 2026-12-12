package hostcmd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/IgorCielniak/lpm/internal/cli"
	"github.com/IgorCielniak/lpm/internal/optstore"
	"github.com/IgorCielniak/lpm/internal/sysstore"
	"github.com/IgorCielniak/lpm/internal/ui"
)

// sysAfter tells the system about changed files: the triggers a change to
// them makes due (the dynamic linker's cache, MIME, schemas, icon caches,
// loaders, modules…), then the daemons that read them (D-Bus, udev).
func sysAfter(changed []string) {
	runTriggers(sysstore.Due(changed), false)
	optstore.ReloadDaemons(changed)
}

// runTriggers runs each trigger (dry: shows what would run). A trigger whose
// program is not installed is reported and skipped. It returns how many
// failed.
func runTriggers(runs []sysstore.TriggerRun, dry bool) (failed int) {
	for _, r := range runs {
		cmd := r.Command()
		if _, err := findTool(r.Tool); err != nil {
			ui.Warn("trigger %s (%s): %s is not installed: not run", r.Name, r.Dir, r.Tool)
			failed++
			continue
		}
		if dry {
			fmt.Printf("  would run %s: %s\n", r.Name, cmd)
			continue
		}
		c := exec.Command("sh", "-c", cmd)
		c.Env = append(os.Environ(), "PATH="+toolPath())
		out, err := c.CombinedOutput()
		if err != nil {
			ui.Warn("trigger %s: %s: %v: %s", r.Name, cmd, err, strings.TrimSpace(string(out)))
			failed++
		}
	}
	return failed
}

// sysTriggers is lpm sys triggers [--run] [NAME...]: the files triggers
// make from the files of many packages, whether they are current; --run
// runs the ones that are stale or missing (or the named ones).
func (a app) sysTriggers(s *sysstore.Store, names []string, needRoot func() error) error {
	want := map[string]bool{}
	for _, n := range names {
		found := false
		for _, t := range sysstore.Triggers {
			if t.Name == n {
				found = true
			}
		}
		if !found {
			return fmt.Errorf("no trigger %s (lpm sys triggers lists them)", n)
		}
		want[n] = true
	}
	states := s.TriggerStates(findTool)
	verbose := a.Opts.Bool("v", "verbose")
	var due []sysstore.TriggerRun
	problems := 0
	for _, st := range states {
		if len(want) > 0 && !want[st.Name] {
			continue
		}
		bad := (st.State == sysstore.TriggerStale || st.State == sysstore.TriggerMissing && !st.Optional) && st.Cmd != ""
		if bad {
			problems++
		}
		if st.Cmd != "" && (len(want) > 0 || bad || st.State == sysstore.TriggerMissing) && st.State != sysstore.TriggerIdle &&
			!(st.NoTool && st.Optional) {
			due = append(due, st.TriggerRun)
		}
		if st.State == sysstore.TriggerIdle && !verbose && len(want) == 0 {
			continue
		}
		what := ""
		switch st.State {
		case sysstore.TriggerOK:
			what = fmt.Sprintf("%s from %s", ui.NOf(st.Outputs, "file"), ui.NOf(st.Inputs, "input"))
			if st.Inputs == 0 {
				what = ui.NOf(st.Outputs, "file") + ", made by hand"
			}
		case sysstore.TriggerStale:
			what = fmt.Sprintf("older than %s", st.Newest)
		case sysstore.TriggerMissing:
			what = fmt.Sprintf("not made, %s to make it from", ui.NOf(st.Inputs, "input"))
			if st.Optional {
				what += " (optional)"
			}
		case sysstore.TriggerIdle:
			what = "nothing here"
		}
		if st.NoTool && st.Inputs > 0 {
			what += "; " + st.Tool + " is not installed"
		}
		mark := ui.Mark(!bad)
		if st.State == sysstore.TriggerMissing && st.Optional {
			mark = "-"
		}
		fmt.Printf("  %s %-18s %-36s %-8s %s\n", mark, st.Name, st.Dir, st.State, ui.Dim(what))
		if verbose {
			fmt.Printf("      %s%s\n", st.Note, ui.Dim(cmdOr(st.Command())))
		}
	}
	if !a.Opts.Bool("run") {
		if problems > 0 {
			ui.Info("%s stale or not made: sudo lpm sys triggers --run makes them", ui.NOf(problems, "trigger"))
			return &cli.ExitError{Code: 1}
		}
		return nil
	}
	if len(due) == 0 {
		ui.Info("nothing to run")
		return nil
	}
	if !a.Dry() {
		if err := needRoot(); err != nil {
			return err
		}
		if s.Root != "/" {
			return fmt.Errorf("triggers run on the host's root only (this store is %s)", s.Root)
		}
	}
	if n := runTriggers(due, a.Dry()); n > 0 {
		return fmt.Errorf("%s of %d did not run", ui.NOf(n, "trigger"), len(due))
	}
	if !a.Dry() {
		ui.Info("ran %s", ui.NOf(len(due), "trigger"))
	}
	return nil
}

// toolPath is PATH with the system's sbin directories (ldconfig, iconvconfig
// are there; a user's PATH may not have them).
func toolPath() string {
	p := os.Getenv("PATH")
	for _, d := range []string{"/usr/sbin", "/sbin"} {
		if !slices.Contains(filepath.SplitList(p), d) {
			p += string(filepath.ListSeparator) + d
		}
	}
	return p
}

// findTool finds a trigger's program in toolPath.
func findTool(name string) (string, error) {
	for _, d := range filepath.SplitList(toolPath()) {
		if fi, err := os.Stat(filepath.Join(d, name)); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return filepath.Join(d, name), nil
		}
	}
	return "", exec.ErrNotFound
}

func cmdOr(c string) string {
	if c == "" {
		return " (run by hand)"
	}
	return ": " + c
}
