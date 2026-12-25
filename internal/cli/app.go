// Package cli implements lpm's command-line interface.
package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/pprof"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/IgorCielniak/lpm/internal/backend"
	_ "github.com/IgorCielniak/lpm/internal/backend/all"
	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/db"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/hostindex"
	"github.com/IgorCielniak/lpm/internal/native"
	"github.com/IgorCielniak/lpm/internal/pkg"
	"github.com/IgorCielniak/lpm/internal/runtime"
	"github.com/IgorCielniak/lpm/internal/sysnap"
	"github.com/IgorCielniak/lpm/internal/trace"
	"github.com/IgorCielniak/lpm/internal/ui"
)

// Version is set at build time.
var Version = "0.1.0-dev"

// App holds per-invocation state.
type App struct {
	Cfg    *config.Config
	Env    *backend.Env
	Ctx    context.Context
	Global *db.Global
	Opts   *Flags

	nativeOnce sync.Once
	nativeDet  *native.Detection
	nativeSum  *pkg.Index
	nativeSumT bool
	lock       *db.Lock
	indexes    map[string]*pkg.Index
	snaps      *sysnap.Manager
}

// Flags are parsed command-line options.
type Flags struct {
	Pos      []string
	Bools    map[string]bool
	Values   map[string]string
	Multi    map[string][]string // every value of an option given more than once, in order
	Trailing []string            // after "--"
}

func (f *Flags) Bool(names ...string) bool {
	for _, n := range names {
		if f.Bools[n] {
			return true
		}
	}
	return false
}

func (f *Flags) Value(names ...string) string {
	for _, n := range names {
		if v, ok := f.Values[n]; ok {
			return v
		}
	}
	return ""
}

// All returns every value given for an option (--fragment a --fragment b).
func (f *Flags) All(name string) []string {
	if v := f.Multi[name]; len(v) > 0 {
		return v
	}
	if v, ok := f.Values[name]; ok {
		return []string{v}
	}
	return nil
}

func (f *Flags) Int(def int, names ...string) int {
	if v := f.Value(names...); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

// RegisterValueFlags names options that take a value (--keep N) for every
// command; a command lists in Switches those that are plain switches there.
func RegisterValueFlags(names ...string) {
	for _, n := range names {
		valueFlags[n] = true
	}
}

// options that take a value
var valueFlags = map[string]bool{
	"s": true, "source": true, "limit": true, "to": true, "as": true, "runtime": true, "arch": true,
	"url": true, "backend": true, "suite": true, "components": true, "priority": true, "flavor": true,
	"keys": true, "file": true,
}

// parseFlags parses args; stopAtFirst stops option parsing at the first
// positional argument (used by `run`). switches are options that take no
// value for this command even if valueFlags lists them for another one.
func parseFlags(args []string, stopAtFirst bool, switches ...string) (*Flags, error) {
	f := &Flags{Bools: map[string]bool{}, Values: map[string]string{}, Multi: map[string][]string{}}
	takesValue := func(name string) bool { return valueFlags[name] && !slices.Contains(switches, name) }
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			f.Trailing = args[i+1:]
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			f.Pos = append(f.Pos, a)
			if stopAtFirst {
				f.Trailing = args[i+1:]
				break
			}
			continue
		}
		name := strings.TrimLeft(a, "-")
		val, hasVal := "", false
		if k, v, ok := strings.Cut(name, "="); ok {
			name, val, hasVal = k, v, true
		}
		if !strings.HasPrefix(a, "--") && len(name) > 1 && !hasVal && !takesValue(name) {
			// combined short flags: -yq
			for _, c := range name {
				f.Bools[string(c)] = true
			}
			continue
		}
		if takesValue(name) {
			if !hasVal {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("option %s needs a value", a)
				}
				i++
				val = args[i]
			}
			f.Values[name] = val
			f.Multi[name] = append(f.Multi[name], val)
			continue
		}
		if hasVal {
			f.Values[name] = val
			f.Multi[name] = append(f.Multi[name], val)
			continue
		}
		f.Bools[name] = true
	}
	return f, nil
}

// Command is an lpm command. Packages with more commands (kernelcmd,
// lfscmd) register theirs with Register from an init function.
type Command struct {
	Name    string
	Aliases []string
	Args    string
	Help    string
	Lock    bool // take lpm's state lock before running
	Stop    bool // stop option parsing at first positional
	// Switches: options that are plain switches here though another
	// command registered them as taking a value (x --keep vs gc --keep N)
	Switches []string
	Run      func(a *App) error
	// Dry says what -n/--dry-run means for the command; DrySub per
	// subcommand (the first positional argument, or the first two: "repo
	// sync"; "" is none, and one it does not name gets Dry); DryFor, when
	// set, decides per invocation instead.
	// A command that declares nothing refuses -n: none ignores it by accident.
	Dry    DryMode
	DrySub map[string]DryMode
	DryFor func(f *Flags) DryMode
}

// command is the name the files of this package use.
type command = Command

// DryMode is what -n/--dry-run means for a command or one of its subcommands.
type DryMode int

const (
	// DryRefused: the command changes things and has no dry run; -n is an
	// error before anything happens (the zero value: the safe default)
	DryRefused DryMode = iota
	// DryRun: with -n the command shows what it would do and changes nothing
	DryRun
	// ReadOnly: the command never changes the system (caches and an output
	// file named with -o aside), so -n changes nothing either
	ReadOnly
)

// the names the files of this package use
type dryMode = DryMode

const (
	dryRefused = DryRefused
	dryRun     = DryRun
	readOnly   = ReadOnly
)

func (m DryMode) String() string {
	return [...]string{"refused", "dry-run", "read-only"}[m]
}

// dryModeFor is the dry mode of an invocation of c.
func (c *command) dryModeFor(f *Flags) dryMode {
	if c.DryFor != nil {
		return c.DryFor(f)
	}
	if c.DrySub != nil {
		sub := ""
		if len(f.Pos) > 0 {
			sub = f.Pos[0]
		}
		if len(f.Pos) > 1 { // two levels: "repo sync"
			if m, ok := c.DrySub[sub+" "+f.Pos[1]]; ok {
				return m
			}
		}
		if m, ok := c.DrySub[sub]; ok {
			return m
		}
	}
	return c.Dry
}

// Unless returns a DryFor that is m, or dryRefused when one of the options
// is given (doctor --fix, self-update without --check …).
func Unless(m DryMode, opts ...string) func(*Flags) DryMode {
	return func(f *Flags) dryMode {
		if f.Bool(opts...) || f.Value(opts...) != "" {
			return dryRefused
		}
		return m
	}
}

// Dry reports whether this run is a dry run (-n, --dry-run).
func (a *App) Dry() bool { return a.Opts.Bool("dry-run", "n") }

func (a *App) dry() bool { return a.Dry() }

var commands []*command

// Register adds a command; a name or alias registered twice panics.
func Register(c *Command) {
	if findCommand(c.Name) != nil {
		panic("lpm: command " + c.Name + " registered twice")
	}
	for _, al := range c.Aliases {
		if findCommand(al) != nil {
			panic("lpm: command alias " + al + " registered twice")
		}
	}
	commands = append(commands, c)
}

func register(c *command) { Register(c) }

func findCommand(name string) *command {
	for _, c := range commands {
		if c.Name == name {
			return c
		}
		for _, al := range c.Aliases {
			if al == name {
				return c
			}
		}
	}
	return nil
}

// Main runs lpm and returns the process exit code.
func Main(args []string) int {
	if p := os.Getenv("LPM_CPUPROFILE"); p != "" {
		if f, err := os.Create(p); err == nil {
			pprof.StartCPUProfile(f)
			defer func() { pprof.StopCPUProfile(); f.Close() }()
		}
	}
	fetch.Version = Version
	args = hoistGlobalFlags(args)
	if len(args) == 0 {
		usage()
		return 0
	}
	name := args[0]
	if name == "-h" || name == "--help" || name == "help" {
		if len(args) > 1 {
			if c := findCommand(args[1]); c != nil {
				fmt.Printf("usage: lpm %s %s\n\n%s\n", c.Name, c.Args, c.Help)
				return 0
			}
		}
		usage()
		return 0
	}
	if name == "-v" || name == "--version" {
		name = "version"
	}
	c := findCommand(name)
	if c == nil {
		return runPlugin(name, args[1:]) // lpm-<name> on PATH
	}
	fl, err := parseFlags(args[1:], c.Stop, c.Switches...)
	if err != nil {
		ui.Error("%v", err)
		return 2
	}
	if fl.Bool("h", "help") {
		fmt.Printf("usage: lpm %s %s\n\n%s\n", c.Name, c.Args, c.Help)
		return 0
	}
	if fl.Bool("dry-run", "n") && c.dryModeFor(fl) == dryRefused {
		what := c.Name
		if len(fl.Pos) > 0 && (c.DryFor != nil || c.DrySub != nil) {
			what += " " + fl.Pos[0]
			if _, two := c.DrySub[strings.Join(fl.Pos[:min(2, len(fl.Pos))], " ")]; two && len(fl.Pos) > 1 {
				what += " " + fl.Pos[1]
			}
		}
		ui.Error("lpm %s has no dry run (-n): it would change things, so nothing was done", what)
		return 2
	}
	app, err := newApp(fl)
	if err != nil {
		ui.Error("%v", err)
		return 1
	}
	defer app.close()
	if c.Lock {
		if _, err := app.LockState(); err != nil {
			if errors.Is(err, context.Canceled) {
				ui.Error("interrupted")
				return 130
			}
			ui.Error("%v", err)
			return 1
		}
		// the state as it is now: newApp read it before the lock, and an lpm
		// that held the lock meanwhile (a long build) may have saved since;
		// saving the old copy would drop what it recorded (its exported commands)
		g, err := db.LoadGlobal(app.Cfg.Paths.DBFile())
		if err != nil {
			ui.Error("%v", err)
			return 1
		}
		app.Global = g
	}
	if err := c.Run(app); err != nil {
		var ee *ExitError
		if errors.As(err, &ee) {
			return ee.Code
		}
		if errors.Is(err, context.Canceled) {
			ui.Error("interrupted")
			return 130
		}
		ui.Error("%v", err)
		return 1
	}
	return 0
}

// ExitError ends lpm with Code without printing an error (a check that
// found problems: lpm kernel check, lpm recipes audit).
type ExitError struct{ Code int }

func (e *ExitError) Error() string { return fmt.Sprintf("exit status %d", e.Code) }

func newApp(fl *Flags) (*App, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	ui.SetColor(cfg.Settings.Color)
	if fl.Bool("no-color") {
		ui.Color = false
	}
	ui.Yes = fl.Bool("y", "yes", "noconfirm")
	ui.Quiet = fl.Bool("q", "quiet")
	if err := applyGlobalFlags(fl); err != nil { // --color, LPM_YES, --json
		return nil, err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	_ = cancel
	env := &backend.Env{Fetch: newFetch(cfg, fl), Paths: cfg.Paths, Parallel: cfg.Settings.Parallel, Log: os.Stderr,
		Verbose: fl.Bool("v", "verbose")}
	runtime.ExtraProot = filepath.Join(cfg.Paths.Data, "tools", "proot")
	runtime.ProbeCache = filepath.Join(cfg.Paths.Cache, "bwrap-probe")
	g, err := db.LoadGlobal(cfg.Paths.DBFile())
	if err != nil {
		return nil, err
	}
	return &App{Cfg: cfg, Env: env, Ctx: ctx, Global: g, Opts: fl, indexes: map[string]*pkg.Index{}}, nil
}

// lockState takes lpm's state lock (Paths.LockFile) for this process,
// waiting while another lpm holds it (Ctrl-C stops waiting). Commands that
// change state hold it from start to end (command.lock); lpm build --native on
// LFS holds it only while installing, so builds run side by side. Already held:
// a no-op. The returned function releases it (if this call took it).
func (a *App) LockState() (func(), error) {
	if a.lock != nil {
		return func() {}, nil
	}
	what := "lpm " + strings.Join(os.Args[1:], " ")
	l, err := db.Wait(a.Ctx, a.Cfg.Paths.LockFile(), what, 0, func(holder string) {
		ui.Info("waiting for %s to finish (Ctrl-C stops)", holderText(holder))
	})
	if err != nil {
		return func() {}, err
	}
	a.lock = l
	return func() {
		if a.lock == l {
			l.Release()
			a.lock = nil
		}
	}, nil
}

// holderText turns a lock's "PID what" into "what (PID n)".
func holderText(h string) string {
	if pid, what, ok := strings.Cut(h, " "); ok {
		return fmt.Sprintf("%s (PID %s)", what, pid)
	}
	return h
}

func (a *App) close() {
	if a.lock != nil {
		a.lock.Release()
	}
}

func (a *App) saveGlobal() error { return db.Save(a.Cfg.Paths.DBFile(), a.Global) }

// Native returns the detected native package manager (may have nil Manager).
func (a *App) Native() *native.Detection {
	a.nativeOnce.Do(func() { a.nativeDet = native.Detect(a.Cfg.Paths.Termux) })
	return a.nativeDet
}

func (a *App) nativeRunner() (*native.Runner, error) {
	d := a.Native()
	if d.Manager == nil {
		return nil, fmt.Errorf("no native package manager detected (%s)", d.Reason)
	}
	return &native.Runner{M: d.Manager, Escalate: a.Cfg.Settings.Escalate, Yes: ui.Yes, DryRun: a.dry(),
		Before: func(action string) { ShowSnapshot(a.Snapshots().Before("native-" + action)) }}, nil
}

// Index loads the cached index of a source.
func (a *App) Index(src string) (*pkg.Index, error) {
	if ix := a.indexes[src]; ix != nil {
		return ix, nil
	}
	defer trace.Span("load index " + src)()
	ix, err := backend.LoadIndex(a.Cfg.Paths, src)
	if err != nil {
		return nil, err
	}
	a.indexes[src] = ix
	return ix, nil
}

// preload loads the indexes of srcs concurrently (gob decoding dominates
// search/info latency).
func (a *App) preload(srcs []*config.Source) {
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, s := range srcs {
		if a.indexes[s.Name] != nil {
			continue
		}
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			ix, err := backend.LoadIndex(a.Cfg.Paths, name)
			if err != nil {
				return
			}
			mu.Lock()
			a.indexes[name] = ix
			mu.Unlock()
		}(s.Name)
	}
	wg.Wait()
}

// nativeSummary returns the native repositories' summary (nil if the
// manager's metadata cannot be read). Loaded once per invocation.
func (a *App) nativeSummary() *pkg.Index {
	if a.nativeSumT {
		return a.nativeSum
	}
	a.nativeSumT = true
	if d := a.Native(); d.Manager != nil {
		if sm, err := hostindex.Summary(d.Manager, a.Cfg.Paths); err == nil {
			a.nativeSum = sm
		} else {
			a.Env.Logf("native index: %v", err)
		}
	}
	return a.nativeSum
}

// nativeSelected reports whether -s includes "native" (or is absent).
func (a *App) nativeSelected() bool {
	sel := a.Opts.Value("s", "source")
	if sel == "" {
		return true
	}
	for _, n := range strings.Split(sel, ",") {
		if strings.TrimSpace(n) == "native" {
			return true
		}
	}
	return false
}

// sourcesFor returns the sources selected by -s (comma separated) or all
// enabled ones. "native" in the list is accepted and skipped.
func (a *App) sourcesFor() ([]*config.Source, error) {
	sel := a.Opts.Value("s", "source")
	if sel == "" {
		return a.Cfg.EnabledSources(), nil
	}
	var out []*config.Source
	for _, n := range strings.Split(sel, ",") {
		if strings.TrimSpace(n) == "native" {
			continue
		}
		s := a.Cfg.Source(strings.TrimSpace(n))
		if s == nil {
			return nil, fmt.Errorf("unknown source %q (see `lpm sources`)", n)
		}
		out = append(out, s)
	}
	return out, nil
}

// syncedSources returns selected sources that have a cached index; it syncs
// automatically when none has been synced yet.
func (a *App) syncedSources() ([]*config.Source, error) {
	srcs, err := a.sourcesFor()
	if err != nil {
		return nil, err
	}
	var out, missing []*config.Source
	for _, s := range srcs {
		if _, err := os.Stat(backend.IndexPath(a.Cfg.Paths, s.Name)); err == nil {
			out = append(out, s)
		} else {
			missing = append(missing, s)
		}
	}
	if len(out) == 0 && len(missing) > 0 {
		ui.Info("No package indexes yet; running update first")
		if err := a.syncSources(missing); err != nil && len(missing) == len(srcs) {
			ui.Warn("%v", err)
		}
		return a.syncedSources()
	}
	return out, nil
}

func usage() {
	fmt.Printf(`lpm %s — universal Linux package manager

usage: lpm <command> [options] [args]

`, Version)
	sorted := append([]*command{}, commands...)
	sort.SliceStable(sorted, func(i, j int) bool { return false })
	for _, c := range sorted {
		if strings.HasPrefix(c.Name, "__") {
			continue
		}
		first, _, _ := strings.Cut(c.Help, "\n")
		fmt.Printf("  %-12s %s\n", c.Name, first)
	}
	fmt.Print(`
Package specs: name | source:name | name=1.2 | source:name>=1.2 | native:name

Global options:
  -y, --yes        answer yes to prompts      -q, --quiet     less output
  -v, --verbose    more output                 -n, --dry-run   show what would happen
  -s, --source S   restrict to source(s)        --no-color      disable colours
  --offline        never touch the network (cached indexes and packages only)
  --color WHEN     auto | always | never        LPM_YES=1       like -y, for unattended use
`)
	printPlugins()
	fmt.Print("\nRun 'lpm help <command>' for details.\n")
}

// hoistGlobalFlags moves global options written before the command
// ("lpm --color=never -y install x") to just after the command name, where
// option parsing handles them. A lone "lpm -v" still means version.
func hoistGlobalFlags(args []string) []string {
	var pre []string
	for len(args) > 1 {
		a := args[0]
		switch {
		case a == "--offline":
			os.Setenv("LPM_OFFLINE", "1")
		case a == "--no-color" || a == "-y" || a == "--yes" || a == "-q" || a == "--quiet" ||
			a == "-v" || a == "--verbose" || a == "--json" || strings.HasPrefix(a, "--color=") ||
			strings.HasPrefix(a, "--source="):
			pre = append(pre, a)
		case (a == "--color" || a == "-s" || a == "--source") && len(args) > 2:
			pre = append(pre, a, args[1])
			args = args[1:]
		default:
			goto done
		}
		args = args[1:]
	}
done:
	if len(pre) == 0 {
		return args
	}
	if len(args) == 0 { // only options: let usage() show
		return nil
	}
	out := append([]string{args[0]}, pre...)
	return append(out, args[1:]...)
}
