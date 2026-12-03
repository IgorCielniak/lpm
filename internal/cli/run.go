package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/IgorCielniak/getod/internal/config"
	"github.com/IgorCielniak/getod/internal/export"
	"github.com/IgorCielniak/getod/internal/runtime"
	"github.com/IgorCielniak/getod/internal/store"
	"github.com/IgorCielniak/getod/internal/ui"
)

func init() {
	register(&command{name: "run", stop: true, args: "<source:command | command> [args...]",
		help: "Run a command from a store\n\nWithout a source prefix the command is looked up in every store.\nOptions must come before the command: getod run --runtime proot arch:htop",
		run:  cmdRun})
	register(&command{name: "shell", aliases: []string{"enter", "sh"}, args: "<source> [--root]",
		help: "Open an interactive shell inside a store (--root: fake root, for debugging)", run: cmdShell})
	register(&command{name: "__exec", stop: true, args: "<source> <command> [args...]",
		help: "internal: entry point used by shims", run: cmdExec})
	register(&command{name: "export", lock: true, args: "<package...> [--force]",
		help: "Create command shims and desktop entries for installed packages", run: cmdExport})
	register(&command{name: "unexport", lock: true, args: "<package...>",
		help: "Remove command shims and desktop entries of packages", run: cmdUnexport})
}

func (a *App) runtimeFor(s *config.Source) (runtime.Kind, error) {
	pref := a.Opts.Value("runtime")
	if pref == "" {
		pref = s.Runtime
	}
	if pref == "" || pref == "auto" {
		pref = a.Cfg.Settings.Runtime
	}
	return runtime.Choose(pref)
}

func (a *App) execIn(s *config.Source, argv []string, asRoot bool) error {
	// hot path (every exported command): no store state is read
	root := filepath.Join(a.Cfg.Paths.StoreDir(s.Name), "root")
	if _, err := os.Stat(root); err != nil {
		return fmt.Errorf("store %s does not exist (install something from it first)", s.Name)
	}
	kind, err := a.runtimeFor(s)
	if err != nil {
		return err
	}
	if kind != runtime.Direct {
		if _, err := runtime.Which(root, argv[0]); err != nil && !strings.Contains(argv[0], "/") {
			return err
		}
	}
	spec := runtime.Spec{Root: root, Argv: argv, AsRoot: asRoot, Termux: a.Cfg.Paths.Termux, Exec: true}
	code, err := runtime.Run(kind, spec)
	if err != nil {
		return err
	}
	if code != 0 {
		return &exitError{code: code}
	}
	return nil
}

func cmdRun(a *App) error {
	if len(a.Opts.Pos) == 0 {
		return errors.New("usage: getod run <source:command> [args...]")
	}
	target := a.Opts.Pos[0]
	args := a.Opts.Trailing
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	var src *config.Source
	cmd := target
	if i := strings.IndexByte(target, ':'); i > 0 {
		src = a.Cfg.Source(target[:i])
		if src == nil {
			return fmt.Errorf("unknown source %q", target[:i])
		}
		cmd = target[i+1:]
	} else {
		if sh := a.Global.Shims[cmd]; sh != nil {
			src = a.Cfg.Source(sh.Source)
		} else {
			for _, s := range a.Cfg.EnabledSources() {
				if !store.Exists(a.Cfg.Paths, s.Name) {
					continue
				}
				st, err := store.Open(a.Env, s)
				if err != nil {
					continue
				}
				if _, err := runtime.Which(st.Root, cmd); err == nil {
					src = s
					break
				}
			}
		}
		if src == nil {
			return fmt.Errorf("%s: not found in any store", cmd)
		}
	}
	return a.execIn(src, append([]string{cmd}, args...), false)
}

func cmdExec(a *App) error {
	if len(a.Opts.Pos) == 0 || len(a.Opts.Trailing) == 0 {
		return errors.New("usage: getod __exec <source> <command> [args...]")
	}
	s := a.Cfg.Source(a.Opts.Pos[0])
	if s == nil {
		return fmt.Errorf("unknown source %q", a.Opts.Pos[0])
	}
	return a.execIn(s, a.Opts.Trailing, false)
}

func cmdShell(a *App) error {
	if len(a.Opts.Pos) == 0 {
		return errors.New("usage: getod shell <source>")
	}
	s := a.Cfg.Source(a.Opts.Pos[0])
	if s == nil {
		return fmt.Errorf("unknown source %q", a.Opts.Pos[0])
	}
	st, err := store.Open(a.Env, s)
	if err != nil {
		return err
	}
	shell := "/bin/sh"
	for _, c := range []string{"/bin/bash", "/usr/bin/bash", "/bin/sh"} {
		if _, err := runtime.Which(st.Root, c); err == nil {
			shell = c
			break
		}
	}
	os.Setenv("PS1", fmt.Sprintf("[getod:%s] \\w \\$ ", s.Name))
	ui.Info("Entering %s store (exit to leave)", s.Name)
	return a.execIn(s, []string{shell}, a.Opts.Bool("root"))
}

func cmdExport(a *App) error {
	if len(a.Opts.Pos) == 0 {
		return errors.New("usage: getod export <package...>")
	}
	for _, arg := range a.Opts.Pos {
		sp, err := a.spec(arg)
		if err != nil {
			return err
		}
		st, err := a.storeOf(sp)
		if err != nil {
			return err
		}
		if st == nil {
			return fmt.Errorf("%s is not installed in any store", sp.Name)
		}
		a.exportPackage(st, st.State.Packages[sp.Name], a.Opts.Bool("force", "f"))
	}
	return a.saveGlobal()
}

func cmdUnexport(a *App) error {
	if len(a.Opts.Pos) == 0 {
		return errors.New("usage: getod unexport <package...>")
	}
	for _, arg := range a.Opts.Pos {
		sp, err := a.spec(arg)
		if err != nil {
			return err
		}
		st, err := a.storeOf(sp)
		if err != nil {
			return err
		}
		if st == nil {
			return fmt.Errorf("%s is not installed in any store", sp.Name)
		}
		rm := export.RemoveShims(a.Global, a.Cfg.Paths, st.Src.Name, sp.Name)
		export.RemoveDesktop(a.Global, st.Src.Name, sp.Name)
		ui.Info("removed %d shim(s) for %s:%s", len(rm), st.Src.Name, sp.Name)
	}
	return a.saveGlobal()
}
