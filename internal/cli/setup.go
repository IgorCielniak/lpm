package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/export"
	"github.com/IgorCielniak/lpm/internal/native"
	"github.com/IgorCielniak/lpm/internal/runtime"
	"github.com/IgorCielniak/lpm/internal/ui"
)

func init() {
	register(&command{Name: "setup", Aliases: []string{"configure"}, Lock: true,
		Args: "[--home DIR] [--bin DIR] [--export shim|symlink|alias] [--build-source SOURCE] [--command-not-found]",
		Help: `Change where lpm keeps things and how commands are exported

  --home DIR       stores, cache and programs live under DIR (e.g. /opt/lpm). The directory
                   is created (with sudo if needed) and owned by you; existing data is moved.
  --bin DIR        where exported commands go (default ~/.local/bin)
  --export MODE    shim    small scripts in the bin directory (default; works everywhere)
                   symlink links to the lpm binary (or to a program), lpm dispatches on the name
                   alias   shell aliases in a file sourced from ~/.bashrc, ~/.zshrc and fish
                           (interactive shells only; scripts will not see them)
  --build-source   store used for source builds (default: fedora, else alpine)
  --command-not-found
                   suggest lpm packages when a command is missing (bash, zsh, fish)

Without options it prints the current setup.`,
		Run: cmdSetup})
}

func init() {
	valueFlags["home"] = true
	valueFlags["bin"] = true
	valueFlags["export"] = true
	valueFlags["build-source"] = true
}

// MainArgv is the program entry: when invoked through a symlink with another
// name (export_mode = symlink), it runs that exported command.
func MainArgv(argv []string) int {
	if len(argv) > 1 && argv[1] == runtime.RootSandboxArg {
		return runtime.RootSandboxMain(argv[2:]) // before anything touches the disk
	}
	config.GetodEnv()
	base := filepath.Base(argv[0])
	if base == BinfmtName {
		return BinfmtMain(argv[1:])
	}
	// "getod…": a binary installed as getod (v0.3.x) and updated in place
	if !strings.HasPrefix(base, "lpm") && !strings.HasPrefix(base, "getod") && base != "main" && !strings.HasSuffix(base, ".test") {
		return multicall(base, argv[1:])
	}
	return Main(argv[1:])
}

func multicall(name string, args []string) int {
	fl := &Flags{Bools: map[string]bool{}, Values: map[string]string{}}
	a, err := newApp(fl)
	if err != nil {
		ui.Error("%v", err)
		return 1
	}
	sh := a.Global.Shims[name]
	if sh == nil {
		ui.Error("lpm: %q is not a command lpm exported (see `lpm list`)", name)
		return 127
	}
	if sh.Path != "" {
		if err := syscall.Exec(sh.Path, append([]string{name}, args...), os.Environ()); err != nil {
			ui.Error("%s: %v", sh.Path, err)
			return 126
		}
	}
	src := a.Cfg.Source(sh.Source)
	if src == nil {
		ui.Error("source %q of %s no longer exists", sh.Source, name)
		return 1
	}
	if err := a.execIn(src, append([]string{sh.Target}, args...), false); err != nil {
		var ee *ExitError
		if errors.As(err, &ee) {
			return ee.Code
		}
		ui.Error("%v", err)
		return 1
	}
	return 0
}

func cmdSetup(a *App) error {
	changed := false
	if h := a.Opts.Value("home"); h != "" {
		if err := a.moveHome(h); err != nil {
			return err
		}
		changed = true
	}
	if b := a.Opts.Value("bin"); b != "" {
		abs, err := filepath.Abs(b)
		if err != nil {
			return err
		}
		if err := ensureOwnedDir(abs); err != nil {
			return err
		}
		for _, s := range a.Global.Shims { // remove from the old place
			p := filepath.Join(a.Cfg.Paths.Bin, s.Name)
			if export.IsShim(p) || (s.Path != "" && readlink(p) == s.Path) {
				os.Remove(p)
			}
		}
		a.Cfg.Settings.BinDir = abs
		a.Cfg.Paths.Bin = abs
		n := export.RewriteShims(a.Global, a.Cfg.Paths)
		ui.Info("exports now go to %s (%d moved)", abs, n)
		if !inPath(abs) {
			ui.Warn("%s is not in PATH; add `export PATH=\"%s:$PATH\"` to your shell profile", abs, abs)
		}
		changed = true
	}
	if m := a.Opts.Value("export"); m != "" {
		if export.Mode(m) != m {
			return fmt.Errorf("unknown export mode %q (shim, symlink or alias)", m)
		}
		a.Cfg.Settings.ExportMode = m
		n := export.SetMode(a.Global, a.Cfg.Paths, m)
		ui.Info("export mode %s (%d exports converted)", m, n)
		if m == "alias" {
			files, err := export.EnsureShellRC(a.Cfg.Paths)
			if err != nil {
				return err
			}
			for _, f := range files {
				ui.Info("added a line to %s that loads lpm's aliases", f)
			}
			sh, _ := export.AliasFiles(a.Cfg.Paths)
			ui.Info("open a new shell (or `. %s`) to use them; aliases are not visible to scripts", sh)
		}
		changed = true
	}
	if a.Opts.Bool("command-not-found") {
		files, err := export.EnsureHookRC(a.Cfg.Paths, export.Exe())
		if err != nil {
			return err
		}
		for _, f := range files {
			ui.Info("added the command-not-found hook to %s", f)
		}
		if len(files) == 0 {
			ui.Info("the command-not-found hook is already set up")
		}
	}
	if b := a.Opts.Value("build-source"); b != "" {
		if a.Cfg.Source(b) == nil {
			return fmt.Errorf("unknown source %q", b)
		}
		a.Cfg.Settings.BuildSource = b
		changed = true
	}
	if changed {
		if err := a.Cfg.Save(); err != nil {
			return err
		}
		if err := a.saveGlobal(); err != nil {
			return err
		}
	}
	p := a.Cfg.Paths
	fmt.Printf("%-13s %s\n", "config", p.ConfigFile())
	fmt.Printf("%-13s %s\n", "home", p.Data)
	fmt.Printf("%-13s %s\n", "cache", p.Cache)
	fmt.Printf("%-13s %s\n", "exports", p.Bin)
	fmt.Printf("%-13s %s\n", "export mode", export.Mode(a.Cfg.Settings.ExportMode))
	fmt.Printf("%-13s %s\n", "build source", a.buildSourceName())
	return nil
}

func readlink(p string) string {
	t, _ := os.Readlink(p)
	return t
}

// ensureOwnedDir creates dir (with privilege escalation when needed) and
// makes sure the current user can write to it.
func ensureOwnedDir(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err == nil {
		if unixWritable(dir) {
			return nil
		}
	}
	u, err := user.Current()
	if err != nil {
		return err
	}
	esc, err := native.Escalator("auto")
	if err != nil {
		return fmt.Errorf("cannot create %s: %w", dir, err)
	}
	ui.Info("creating %s with %s (it will be owned by %s)", dir, strings.Join(esc, " "), u.Username)
	for _, argv := range [][]string{
		append(append([]string{}, esc...), "mkdir", "-p", dir),
		append(append([]string{}, esc...), "chown", u.Uid+":"+u.Gid, dir),
	} {
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s: %w", strings.Join(argv, " "), err)
		}
	}
	if !unixWritable(dir) {
		return fmt.Errorf("%s is not writable", dir)
	}
	return nil
}

func unixWritable(dir string) bool {
	f, err := os.CreateTemp(dir, ".lpm-write-test")
	if err != nil {
		return false
	}
	f.Close()
	os.Remove(f.Name())
	return true
}

// moveHome relocates stores, programs, the state database and the cache.
func (a *App) moveHome(h string) error {
	dst, err := filepath.Abs(h)
	if err != nil {
		return err
	}
	if os.Getenv("LPM_ROOT") != "" {
		return errors.New("LPM_ROOT is set; unset it to configure a home directory")
	}
	old := a.Cfg.Paths
	if filepath.Clean(dst) == filepath.Clean(old.Data) {
		ui.Info("home is already %s", dst)
		return nil
	}
	if err := ensureOwnedDir(dst); err != nil {
		return err
	}
	moves := [][2]string{}
	if ents, err := os.ReadDir(old.Data); err == nil {
		for _, e := range ents {
			if e.Name() == "lock" || e.Name() == "cache" {
				continue
			}
			moves = append(moves, [2]string{filepath.Join(old.Data, e.Name()), filepath.Join(dst, e.Name())})
		}
	}
	if _, err := os.Stat(old.Cache); err == nil && filepath.Clean(old.Cache) != filepath.Join(dst, "cache") {
		moves = append(moves, [2]string{old.Cache, filepath.Join(dst, "cache")})
	}
	for _, m := range moves {
		if _, err := os.Lstat(m[1]); err == nil {
			return fmt.Errorf("%s already exists; move or delete it first", m[1])
		}
	}
	for _, m := range moves {
		ui.Info("moving %s → %s", m[0], m[1])
		if err := moveTree(m[0], m[1]); err != nil {
			return err
		}
	}
	a.Cfg.Settings.Home = dst
	a.Cfg.ApplyLocations()
	if err := a.Cfg.Paths.Ensure(); err != nil {
		return err
	}
	// the proot wrapper embeds absolute paths: regenerate it
	if _, err := os.Stat(filepath.Join(dst, "tools", "proot")); err == nil {
		os.Remove(filepath.Join(dst, "tools", "proot"))
		if err := a.ensureProot(); err != nil {
			ui.Warn("proot wrapper: %v (run `lpm doctor --fix`)", err)
		}
	}
	export.RewriteShims(a.Global, a.Cfg.Paths)
	ui.Info("home is now %s", dst)
	return nil
}

// moveTree renames src to dst, copying across filesystems when needed.
func moveTree(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	} else if !errors.Is(err, syscall.EXDEV) {
		return err
	}
	cmd := exec.Command("cp", "-a", src, dst)
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("copy %s: %w", src, err)
	}
	// stores may contain read-only directories
	filepath.Walk(src, func(p string, fi os.FileInfo, err error) error {
		if err == nil && fi.IsDir() {
			os.Chmod(p, 0o755)
		}
		return nil
	})
	return os.RemoveAll(src)
}
