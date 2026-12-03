package export

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/IgorCielniak/getod/internal/config"
	"github.com/IgorCielniak/getod/internal/db"
)

// IsAlias reports whether an export runs a command under another name
// (`getod alias`).
func IsAlias(s *db.Shim) bool { return s.Name != s.Target }

// Alias exports target (a store command, or a host program when target.Path
// is set) as name, in the given export mode. It refuses to replace another
// export, a file getod did not create or (without force) a host command.
// The alias belongs to target's package: removing that package removes it.
func Alias(g *db.Global, p config.Paths, mode, name string, target db.Shim, force bool) error {
	if name == "" || name == "." || name == ".." || filepath.Base(name) != name {
		return fmt.Errorf("invalid command name %q", name)
	}
	if strings.HasPrefix(name, "getod") || strings.HasPrefix(name, "lpm") { // the multicall binary treats these as itself
		return fmt.Errorf("alias names cannot start with \"getod\" or \"lpm\"")
	}
	mode = Mode(mode)
	path := filepath.Join(p.Bin, name)
	old := g.Shims[name]
	if old != nil && !force {
		if IsAlias(old) {
			return fmt.Errorf("%s is already an alias for %s:%s (use --force to replace it)", name, old.Source, old.Target)
		}
		return fmt.Errorf("%s is already exported from %s:%s (use --force to replace it)", name, old.Source, old.Package)
	}
	if _, err := os.Lstat(path); err == nil && !owned(g, name, path) {
		return fmt.Errorf("%s exists and was not created by getod", path)
	}
	if !force {
		if host := hostCommand(name, p.Bin); host != "" {
			return fmt.Errorf("the host already has %s (use --force to shadow it)", host)
		}
	}
	sh := &db.Shim{Name: name, Source: target.Source, Package: target.Package, Target: target.Target, Path: target.Path, Mode: mode}
	aliasFiles := mode == "alias"
	if old != nil {
		removeArtifact(p, old)
		aliasFiles = aliasFiles || Mode(old.Mode) == "alias"
	}
	os.MkdirAll(p.Bin, 0o755)
	if err := writeArtifact(p, sh); err != nil {
		return err
	}
	g.Shims[name] = sh
	if aliasFiles {
		return WriteAliases(g, p)
	}
	return nil
}

// Unalias removes an alias created by Alias.
func Unalias(g *db.Global, p config.Paths, name string) error {
	sh := g.Shims[name]
	if sh == nil || !IsAlias(sh) {
		if sh != nil {
			return fmt.Errorf("%s is not an alias but a command exported from %s:%s (see `getod unexport`)", name, sh.Source, sh.Package)
		}
		return fmt.Errorf("no alias %q", name)
	}
	removeArtifact(p, sh)
	delete(g.Shims, name)
	if Mode(sh.Mode) == "alias" {
		return WriteAliases(g, p)
	}
	return nil
}

// Aliases returns every alias, sorted by name.
func Aliases(g *db.Global) []*db.Shim {
	var out []*db.Shim
	for _, s := range g.Shims {
		if IsAlias(s) {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
