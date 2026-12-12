package hostcmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/IgorCielniak/lpm/internal/forge"
	"github.com/IgorCielniak/lpm/internal/optstore"
	"github.com/IgorCielniak/lpm/internal/ui"
)

// notRecorded is the verified line of a build lpm recorded but did not make.
const notRecorded = "not recorded (built before lpm recorded builds)"

// optAdopt records /opt builds made before lpm recorded builds, without
// building them again (lpm opt adopt NAME... [--origin SPEC]): a BUILD-INFO
// in the current version with the origin (its recipe, recipe:NAME, unless
// --origin names another: blfs:ID, github:owner/repo…) and the installed
// version as its ref, so lpm upgrade keeps it current from there. Nothing
// else in /opt changes.
func (a app) optAdopt(l *optstore.Layout, names []string, root func() error) error {
	if len(names) == 0 {
		return errors.New("usage: lpm opt adopt NAME... [--origin SPEC]")
	}
	originOpt := a.Opts.Value("origin")
	if originOpt != "" && len(names) != 1 {
		return errors.New("--origin names the origin of one package")
	}
	pkgs, err := l.List()
	if err != nil {
		return err
	}
	if !a.Dry() {
		if err := root(); err != nil {
			return err
		}
	}
	var out []adoptOutcome
	for _, n := range names {
		var cur string
		script := false
		for _, p := range pkgs {
			if p.Name == n && p.Managed {
				cur, script = p.Current, p.Script
			}
		}
		if cur == "" || script {
			out = append(out, adoptOutcome{n, "not a build in " + l.Opt + " (lpm opt list)", true})
			continue
		}
		label := n + " " + cur
		info := filepath.Join(l.Opt, n, cur, "BUILD-INFO")
		if old := readBuildInfo(info); old["origin"] != "" {
			out = append(out, adoptOutcome{label, "recorded already (origin " + old["origin"] + ")", false})
			continue
		}
		if _, err := os.Lstat(info); err == nil {
			out = append(out, adoptOutcome{label, info + " exists but names no origin: look at it first", true})
			continue
		}
		origin, note := originOpt, ""
		if origin == "" {
			origin = "recipe:" + n
		}
		switch kind, id, _ := strings.Cut(origin, ":"); kind {
		case "recipe":
			rec, err := a.findRecipe(id)
			if err != nil {
				out = append(out, adoptOutcome{label, "no recipe " + id + " (write one, or --origin blfs:ID, github:owner/repo…)", true})
				continue
			}
			if rec.Target == "system" {
				out = append(out, adoptOutcome{label, "the recipe " + id + " builds a system package, not /opt", true})
				continue
			}
			if rec.Version != cur {
				note = fmt.Sprintf("; the recipe builds %s: lpm upgrade offers it", rec.Version)
			}
		case "blfs":
			book, err := a.blfsIndex()
			if err != nil {
				out = append(out, adoptOutcome{label, err.Error(), true})
				continue
			}
			p := book.Pkgs[id]
			if p == nil {
				out = append(out, adoptOutcome{label, "BLFS " + book.Release + " has no package " + id, true})
				continue
			}
			if p.Version != cur {
				note = fmt.Sprintf("; BLFS %s has %s: lpm upgrade offers it", book.Release, p.Version)
			}
		default:
			if _, ok := forge.Parse(origin); !ok {
				out = append(out, adoptOutcome{label, "--origin " + origin + ": recipe:NAME, blfs:ID or a source lpm build takes (github:owner/repo…)", true})
				continue
			}
		}
		if a.Dry() {
			out = append(out, adoptOutcome{label, "would record it with origin " + origin + note, false})
			continue
		}
		text := fmt.Sprintf("recorded by lpm opt adopt on %s (built before lpm recorded builds; not rebuilt)\norigin   %s\nref      %s\nverified %s\n",
			time.Now().Format(time.RFC3339), origin, cur, notRecorded)
		if err := writeFileAtomic(info, []byte(text), 0o644); err != nil {
			out = append(out, adoptOutcome{label, err.Error(), true})
			continue
		}
		out = append(out, adoptOutcome{label, "recorded with origin " + origin + note, false})
	}
	err = reportAdopt(out, a.Dry())
	for _, o := range out {
		if !o.failed && !a.Dry() {
			a.autoPushRecipes() // their recipes, now with a build that records them
			break
		}
	}
	if err != nil {
		return err
	}
	if !a.Dry() {
		ui.Info("lpm upgrade now checks them; lpm opt builds NAME shows the record")
	}
	return nil
}

// writeFileAtomic writes a file through a temporary one beside it.
func writeFileAtomic(path string, b []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".lpm-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}
