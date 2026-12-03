package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// The project was called lpm before v0.3. LegacyEnv makes LPM_* variables
// still work as GETOD_* (an explicit GETOD_* value wins).
func LegacyEnv() {
	for _, kv := range os.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		if rest, ok := strings.CutPrefix(k, "LPM_"); ok && rest != "" {
			if _, set := os.LookupEnv("GETOD_" + rest); !set {
				os.Setenv("GETOD_"+rest, v)
			}
		}
	}
}

// migrateLegacy moves an lpm installation's directories to getod's names on
// first run. The old path is left as a symlink to the new one, so absolute
// paths recorded in shims, desktop entries, wrappers and the database keep
// working. The config file lpm.toml becomes getod.toml.
func migrateLegacy(p Paths) {
	if strings.HasSuffix(os.Args[0], ".test") {
		return // never move a developer's real directories from go test
	}
	old := pathsFor("lpm")
	for _, d := range [][2]string{{old.Config, p.Config}, {old.Data, p.Data}, {old.Cache, p.Cache}} {
		if d[0] == d[1] {
			continue // GETOD_ROOT: same layout under either name
		}
		fi, err := os.Lstat(d[0])
		if err != nil || !fi.IsDir() {
			continue // nothing there, or already a symlink from an earlier run
		}
		if _, err := os.Lstat(d[1]); err == nil {
			continue
		}
		if err := os.Rename(d[0], d[1]); err != nil {
			fmt.Fprintf(os.Stderr, "warning: moving %s to %s: %v\n", d[0], d[1], err)
			continue
		}
		os.Symlink(d[1], d[0])
		fmt.Fprintf(os.Stderr, ":: lpm is now getod: moved %s to %s\n", d[0], d[1])
	}
	cfg := filepath.Join(p.Config, "getod.toml")
	if _, err := os.Stat(cfg); err != nil {
		os.Rename(filepath.Join(p.Config, "lpm.toml"), cfg)
	}
	if p.Root || p.Termux || os.Getenv("GETOD_ROOT") != "" {
		return
	}
	// fish startup snippets
	home, _ := os.UserHomeDir()
	for _, n := range []string{"path", "aliases", "hook"} {
		dir := filepath.Join(home, ".config/fish/conf.d")
		o, nw := filepath.Join(dir, "lpm-"+n+".fish"), filepath.Join(dir, "getod-"+n+".fish")
		if b, err := os.ReadFile(o); err == nil && strings.Contains(string(b), "added by lpm") {
			if _, err := os.Stat(nw); err != nil {
				os.Rename(o, nw)
			}
		}
	}
}
