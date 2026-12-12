package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/IgorCielniak/lpm/internal/backend"
	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/export"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/store"
	"github.com/IgorCielniak/lpm/internal/ui"
)

func init() {
	register(&command{Name: "config", Dry: dryRefused, DrySub: map[string]dryMode{"": readOnly, "list": readOnly, "ls": readOnly, "show": readOnly, "get": readOnly, "path": readOnly}, Lock: true, Args: "[list | get <key> | set <key> <value> | unset <key> | path]",
		Help: `Show or change settings in lpm.toml without opening the file

  lpm config                    every setting with its effective value
  lpm config get parallel
  lpm config set parallel 8
  lpm config set auto_update_age 7d
  lpm config unset proxy        back to the default

Values are checked before the file is written; comments and the rest of the file are kept.
home, bin_dir and export_mode are better changed with ` + "`lpm setup`" + `, which also moves
existing data (set them here with --force).`,
		Run: cmdConfig})
	register(&command{Name: "prefer", Lock: true, Args: "[<package> <source|native> | --clear <package>]",
		Help: `Pin a package to a source when it is installed by bare name

  lpm prefer python3 debian     lpm install python3 now means debian:python3
  lpm prefer htop native        always use the host package manager for htop
  lpm prefer --clear python3
  lpm prefer                    list preferences

An explicit source:name, -s, --native or --foreign on the command line still wins.`,
		Run: cmdPrefer})
}

// ---------------------------------------------------------------- config

func cmdConfig(a *App) error {
	sub, args := "list", []string(nil)
	if len(a.Opts.Pos) > 0 {
		sub, args = a.Opts.Pos[0], a.Opts.Pos[1:]
	}
	def := func() (*config.SettingDef, error) {
		if len(args) == 0 {
			return nil, fmt.Errorf("usage: lpm config %s <key>", sub)
		}
		d := config.LookupSetting(args[0])
		if d == nil {
			return nil, fmt.Errorf("unknown setting %q (see `lpm config list`)", args[0])
		}
		return d, nil
	}
	switch sub {
	case "list", "ls", "show":
		file := a.Cfg.FileSettings()
		defs := config.DefaultSettings()
		w := ui.Table(os.Stdout)
		for i := range config.SettingDefs {
			d := &config.SettingDefs[i]
			v, dv := d.Get(&a.Cfg.Settings), d.Get(&defs)
			note := ""
			switch {
			case !file[d.Key]:
				note = ui.Dim("(default, not in file)")
			case v == dv:
				note = ui.Dim("(default)")
			}
			fmt.Fprintf(w, "%s\t%s\t%s\n", d.Key, showValue(d, v), note)
		}
		return w.Flush()
	case "get":
		d, err := def()
		if err != nil {
			return err
		}
		fmt.Println(d.Get(&a.Cfg.Settings))
		return nil
	case "path":
		fmt.Println(a.Cfg.Paths.ConfigFile())
		return nil
	case "set":
		d, err := def()
		if err != nil {
			return err
		}
		if len(args) != 2 {
			return fmt.Errorf("usage: lpm config set %s <value>", d.Key)
		}
		lit, err := d.Literal(args[1])
		if err != nil {
			return err
		}
		if err := a.checkSetting(d.Key, args[1]); err != nil {
			return err
		}
		if err := a.Cfg.Edit(func(e *config.Editor) error { e.Set("settings", d.Key, lit); return nil }); err != nil {
			return err
		}
		fmt.Printf("%s = %s\n", d.Key, lit)
		return nil
	case "unset", "reset":
		d, err := def()
		if err != nil {
			return err
		}
		if err := a.checkSetting(d.Key, ""); err != nil {
			return err
		}
		found := false
		if err := a.Cfg.Edit(func(e *config.Editor) error { found = e.Unset("settings", d.Key); return nil }); err != nil {
			return err
		}
		defs := config.DefaultSettings()
		if !found {
			ui.Info("%s is not set in %s (default: %s)", d.Key, a.Cfg.Paths.ConfigFile(), showValue(d, d.Get(&defs)))
			return nil
		}
		fmt.Printf("%s = %s (default)\n", d.Key, showValue(d, d.Get(&defs)))
		return nil
	}
	return fmt.Errorf("unknown config subcommand %q (list, get, set, unset, path)", sub)
}

func showValue(d *config.SettingDef, v string) string {
	if v == "" {
		return ui.Dim(`""`)
	}
	return v
}

// checkSetting refuses settings whose change needs more than a new value.
func (a *App) checkSetting(key, val string) error {
	force := a.Opts.Bool("force", "f")
	switch key {
	case "home", "bin_dir":
		if !force {
			flag := map[string]string{"home": "--home", "bin_dir": "--bin"}[key]
			return fmt.Errorf("use `lpm setup %s DIR`, which also moves existing data (or --force to only change the setting)", flag)
		}
	case "export_mode":
		if !force && len(a.Global.Shims) > 0 {
			return errors.New("use `lpm setup --export MODE`, which also converts existing exports (or --force to only change the setting)")
		}
	case "build_source":
		if val != "" && a.Cfg.Source(val) == nil {
			return fmt.Errorf("unknown source %q", val)
		}
	}
	return nil
}

// ---------------------------------------------------------------- prefer

func cmdPrefer(a *App) error {
	if c := a.Opts.Value("clear"); c != "" || a.Opts.Bool("clear") {
		names := a.Opts.Pos
		if c != "" {
			names = append([]string{c}, names...)
		}
		if len(names) == 0 {
			return errors.New("usage: lpm prefer --clear <package>")
		}
		return a.Cfg.Edit(func(e *config.Editor) error {
			for _, n := range names {
				if !e.Unset("prefer", n) {
					ui.Warn("no preference for %s", n)
				}
			}
			return nil
		})
	}
	switch len(a.Opts.Pos) {
	case 0:
		names := make([]string, 0, len(a.Cfg.Prefer))
		for n := range a.Cfg.Prefer {
			names = append(names, n)
		}
		sort.Strings(names)
		w := ui.Table(os.Stdout)
		for _, n := range names {
			fmt.Fprintf(w, "%s\t%s\n", n, a.Cfg.Prefer[n])
		}
		return w.Flush()
	case 2:
		name, src := a.Opts.Pos[0], a.Opts.Pos[1]
		if strings.ContainsAny(name, ":<>= ") {
			return fmt.Errorf("give a bare package name, not %q", name)
		}
		if src != "native" {
			s := a.Cfg.Source(src)
			if s == nil {
				return fmt.Errorf("unknown source %q (see `lpm sources`)", src)
			}
			if ix, err := a.Index(src); err == nil && !ix.HasName(name) && len(ix.Providers(name)) == 0 {
				ui.Warn("%s has no package %s (yet)", src, name)
			}
		}
		if err := a.Cfg.Edit(func(e *config.Editor) error { e.Set("prefer", name, config.Literal(src)); return nil }); err != nil {
			return err
		}
		ui.Info("lpm install %s → %s:%s", name, src, name)
		return nil
	}
	return errors.New("usage: lpm prefer <package> <source|native> | --clear <package>")
}

// applyPrefer routes a bare name to its preferred source (`lpm prefer`).
// Explicit choices on the command line win.
func (a *App) applyPrefer(sp *Spec, forceNative bool) {
	if sp.Source != "" || forceNative || a.Opts.Value("s", "source") != "" {
		return
	}
	p := a.Cfg.Prefer[sp.Name]
	if p == "" || (p == "native" && a.Opts.Bool("foreign")) {
		return
	}
	if p != "native" && a.Cfg.Source(p) == nil {
		ui.Warn("preferred source %q of %s does not exist; ignoring (lpm prefer --clear %s)", p, sp.Name, sp.Name)
		return
	}
	sp.Source = p
}

// ---------------------------------------------------------------- network

// newFetch builds the download client from the network settings, --offline
// and LPM_OFFLINE=1.
func newFetch(cfg *config.Config, fl *Flags) *fetch.Client {
	f := fetch.New()
	s := &cfg.Settings
	f.Retries = s.Retries
	f.Offline = s.Offline || fl.Bool("offline") || os.Getenv("LPM_OFFLINE") == "1"
	if s.Proxy != "" {
		if err := f.SetProxy(s.Proxy); err != nil {
			ui.Warn("%v", err)
		}
	}
	if s.Timeout != "" {
		d, _ := config.ParseDuration(s.Timeout) // validated when the file was loaded
		f.SetTimeout(d)
	}
	return f
}

// offline returns an error when network access is disabled.
func (a *App) offline(what string) error {
	if a.Env.Fetch.Offline {
		return fmt.Errorf("offline mode: cannot %s (drop --offline or set offline = false)", what)
	}
	return nil
}

// refreshStale re-syncs the named sources whose index is older than the
// auto_update_age setting.
func (a *App) refreshStale(names []string) {
	age, _ := config.ParseDuration(a.Cfg.Settings.AutoUpdateAge)
	if age <= 0 || a.Env.Fetch.Offline || len(names) == 0 {
		return
	}
	var stale []*config.Source
	for _, n := range names {
		s := a.Cfg.Source(n)
		if s == nil {
			continue
		}
		if fi, err := os.Stat(backend.IndexPath(a.Cfg.Paths, n)); err == nil && time.Since(fi.ModTime()) > age {
			stale = append(stale, s)
		}
	}
	if len(stale) == 0 {
		return
	}
	ui.Info("Refreshing indexes older than %s (auto_update_age)", a.Cfg.Settings.AutoUpdateAge)
	if err := a.syncSources(stale); err != nil {
		ui.Warn("%v", err)
	}
	now := time.Now()
	for _, s := range stale {
		// an unchanged index is not rewritten: mark it as checked
		os.Chtimes(backend.IndexPath(a.Cfg.Paths, s.Name), now, now)
		delete(a.indexes, s.Name)
	}
}

// refreshStaleStores applies auto_update_age to the sources with a store
// (before an upgrade; --refresh syncs them anyway).
func (a *App) refreshStaleStores() {
	if a.Cfg.Settings.AutoUpdateAge == "" || a.Opts.Bool("refresh", "r") || a.Opts.Bool("native-only") {
		return
	}
	srcs, err := a.sourcesFor()
	if err != nil {
		return
	}
	var names []string
	for _, s := range srcs {
		if store.Exists(a.Cfg.Paths, s.Name) {
			names = append(names, s.Name)
		}
	}
	a.refreshStale(names)
}

// ---------------------------------------------------------------- plugins

// runPlugin runs `lpm-<name>` from PATH (git style) in place of lpm.
func runPlugin(name string, args []string) int {
	if name == "" || strings.HasPrefix(name, "-") || strings.ContainsAny(name, "/\\") {
		ui.Error("unknown command %q (see `lpm help`)", name)
		return 2
	}
	path, err := exec.LookPath("lpm-" + name)
	if err != nil {
		ui.Error("unknown command %q (see `lpm help`)", name)
		return 2
	}
	env := os.Environ()
	set := func(k, v string) { env = append(env, k+"="+v) }
	set("LPM_BIN", export.Exe())
	set("LPM_VERSION", Version)
	if cfg, err := config.Load(); err == nil {
		set("LPM_CONFIG", cfg.Paths.ConfigFile())
		set("LPM_DATA", cfg.Paths.Data)
		set("LPM_CACHE", cfg.Paths.Cache)
		set("LPM_BIN_DIR", cfg.Paths.Bin)
	}
	if err := syscall.Exec(path, append([]string{"lpm-" + name}, args...), env); err != nil {
		ui.Error("%s: %v", path, err)
		return 126
	}
	return 0
}

// plugins lists the lpm-* commands on PATH (name → path).
func plugins() map[string]string {
	out := map[string]string{}
	for _, d := range filepath.SplitList(os.Getenv("PATH")) {
		ents, err := os.ReadDir(d)
		if err != nil {
			continue
		}
		for _, e := range ents {
			n := e.Name()
			if !strings.HasPrefix(n, "lpm-") || len(n) == 4 || out[n[4:]] != "" || findCommand(n[4:]) != nil {
				continue
			}
			p := filepath.Join(d, n)
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
				out[n[4:]] = p
			}
		}
	}
	return out
}

func printPlugins() {
	ps := plugins()
	if len(ps) == 0 {
		return
	}
	names := make([]string, 0, len(ps))
	for n := range ps {
		names = append(names, n)
	}
	sort.Strings(names)
	fmt.Print("\nPlugins (lpm-* on PATH):\n")
	for _, n := range names {
		fmt.Printf("  %-12s %s\n", n, ui.Dim(ps[n]))
	}
}
