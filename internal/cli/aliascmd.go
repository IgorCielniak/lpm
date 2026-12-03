package cli

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/IgorCielniak/getod/internal/db"
	"github.com/IgorCielniak/getod/internal/export"
	"github.com/IgorCielniak/getod/internal/runtime"
	"github.com/IgorCielniak/getod/internal/store"
	"github.com/IgorCielniak/getod/internal/ui"
)

func init() {
	register(&command{name: "alias", lock: true, args: "[<name> <source:command | command>] [--force]",
		help: `Export a store command under another name

  getod alias python3.12 alpine:python3
  getod alias py2 debian:python2.7
  getod alias rgrep rg                    another name for an exported command
  getod alias                             list aliases

The alias works in every export mode (shim, symlink, alias) and goes away with its package.
An existing export, a file getod did not create or (without --force) a host command of the
same name is never replaced. Remove an alias with getod unalias.`,
		run: cmdAlias})
	register(&command{name: "unalias", lock: true, args: "<name>...",
		help: "Remove command aliases created with getod alias", run: cmdUnalias})
}

func cmdAlias(a *App) error {
	switch len(a.Opts.Pos) {
	case 0:
		w := ui.Table(os.Stdout)
		for _, s := range export.Aliases(a.Global) {
			target := s.Source + ":" + s.Target
			if s.Path != "" {
				target = s.Path
			}
			fmt.Fprintf(w, "%s\t→ %s\t%s\n", s.Name, target, ui.Dim("("+s.Package+")"))
		}
		return w.Flush()
	case 2:
	default:
		return errors.New("usage: getod alias <name> <source:command>")
	}
	name, spec := a.Opts.Pos[0], a.Opts.Pos[1]
	target, err := a.aliasTarget(spec)
	if err != nil {
		return err
	}
	if target.Target == name && target.Path == "" {
		return fmt.Errorf("%s would be an alias for itself; use getod export", name)
	}
	if err := export.Alias(a.Global, a.Cfg.Paths, a.Cfg.Settings.ExportMode, name, target, a.Opts.Bool("force", "f")); err != nil {
		return err
	}
	if err := a.saveGlobal(); err != nil {
		return err
	}
	ui.Info("%s → %s:%s", name, target.Source, target.Target)
	if !inPath(a.Cfg.Paths.Bin) && export.Mode(a.Cfg.Settings.ExportMode) != "alias" {
		ui.Warn("%s is not in PATH", a.Cfg.Paths.Bin)
	}
	return nil
}

// aliasTarget resolves source:command (a command in a store) or a bare
// command getod already exports.
func (a *App) aliasTarget(spec string) (db.Shim, error) {
	srcName, cmd, ok := strings.Cut(spec, ":")
	if !ok {
		sh := a.Global.Shims[spec]
		if sh == nil {
			return db.Shim{}, fmt.Errorf("%s is not a command getod exports; use source:command", spec)
		}
		return *sh, nil
	}
	if cmd == "" || strings.Contains(cmd, "/") {
		return db.Shim{}, fmt.Errorf("invalid command %q", cmd)
	}
	s := a.Cfg.Source(srcName)
	if s == nil {
		return db.Shim{}, fmt.Errorf("unknown source %q", srcName)
	}
	if !store.Exists(a.Cfg.Paths, s.Name) {
		return db.Shim{}, fmt.Errorf("%s has no store; install the package first", s.Name)
	}
	st, err := store.Open(a.Env, s)
	if err != nil {
		return db.Shim{}, err
	}
	owner := ""
	for _, d := range []string{"usr/bin/", "bin/", "usr/sbin/", "sbin/", "usr/games/", "usr/local/bin/"} {
		if owner = st.Owner(d + cmd); owner != "" {
			break
		}
	}
	if owner == "" {
		if _, err := runtime.Which(st.Root, cmd); err != nil {
			return db.Shim{}, fmt.Errorf("%s: no command %s in the store", s.Name, cmd)
		}
	}
	return db.Shim{Source: s.Name, Package: owner, Target: cmd}, nil
}

func cmdUnalias(a *App) error {
	if len(a.Opts.Pos) == 0 {
		return errors.New("usage: getod unalias <name>...")
	}
	for _, n := range a.Opts.Pos {
		if err := export.Unalias(a.Global, a.Cfg.Paths, n); err != nil {
			return err
		}
		ui.Info("removed alias %s", n)
	}
	return a.saveGlobal()
}
