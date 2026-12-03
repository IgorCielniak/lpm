package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// v0.3.0 and v0.3.1 called the project getod and moved an lpm install's
// directories to getod's names (leaving the lpm paths as symlinks). This
// file undoes that, so those installs come back as lpm.

// GetodEnv makes GETOD_* variables work as LPM_* (an explicit LPM_* wins).
func GetodEnv() {
	for _, kv := range os.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		if rest, ok := strings.CutPrefix(k, "GETOD_"); ok && rest != "" {
			if _, set := os.LookupEnv("LPM_" + rest); !set {
				os.Setenv("LPM_"+rest, v)
			}
		}
	}
}

// migrateGetod moves getod's directories back to lpm's names. The getod path
// is left as a symlink, so absolute paths recorded by v0.3.x (shims, desktop
// entries, wrappers) keep working; getod.toml becomes lpm.toml.
func migrateGetod(p Paths) {
	if strings.HasSuffix(os.Args[0], ".test") {
		return // never move a developer's real directories from go test
	}
	g := pathsFor("getod")
	for _, d := range [][2]string{{g.Config, p.Config}, {g.Data, p.Data}, {g.Cache, p.Cache}} {
		from, to := d[0], d[1]
		if from == to {
			continue // LPM_ROOT: same layout under either name
		}
		fi, err := os.Lstat(from)
		if err != nil || !fi.IsDir() {
			continue // nothing there, or already the symlink this leaves
		}
		if ti, err := os.Lstat(to); err == nil {
			// v0.3.x left lpm → getod; anything else is real data: keep both
			if ti.Mode()&os.ModeSymlink == 0 {
				continue
			}
			if t, _ := filepath.EvalSymlinks(to); t != from {
				continue
			}
			if err := os.Remove(to); err != nil { // the symlink only
				continue
			}
		}
		if err := os.Rename(from, to); err != nil {
			fmt.Fprintf(os.Stderr, "warning: moving %s to %s: %v\n", from, to, err)
			continue
		}
		os.Symlink(to, from)
		fmt.Fprintf(os.Stderr, ":: getod is lpm again: moved %s to %s\n", from, to)
	}
	// getod.toml is the configuration v0.3.x renamed; an lpm.toml next to it
	// can only be a default an older lpm wrote meanwhile: keep it aside
	cfg, gcfg := filepath.Join(p.Config, "lpm.toml"), filepath.Join(p.Config, "getod.toml")
	if _, err := os.Stat(gcfg); err == nil {
		if _, err := os.Stat(cfg); err == nil {
			os.Rename(cfg, cfg+".old")
			fmt.Fprintf(os.Stderr, ":: using %s as lpm.toml (the other copy is lpm.toml.old)\n", gcfg)
		}
		os.Rename(gcfg, cfg)
	}
	if p.Root || p.Termux || os.Getenv("LPM_ROOT") != "" {
		return
	}
	// fish startup snippets
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, ".config/fish/conf.d")
	for _, n := range []string{"path", "aliases", "hook"} {
		o, nw := filepath.Join(dir, "getod-"+n+".fish"), filepath.Join(dir, "lpm-"+n+".fish")
		if b, err := os.ReadFile(o); err == nil && strings.Contains(string(b), "added by getod") {
			if _, err := os.Stat(nw); err != nil {
				os.Rename(o, nw)
			}
		}
	}
}
