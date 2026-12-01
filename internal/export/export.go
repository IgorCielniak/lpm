// Package export makes store programs available on the host: command shims
// in the bin directory and .desktop launchers with their icons.
package export

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/IgorCielniak/lpm/internal/archive"
	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/db"
)

const shimMarker = "# lpm-shim"

var binDirs = []string{"usr/bin/", "bin/", "usr/sbin/", "sbin/", "usr/games/", "usr/local/bin/"}

// Commands returns the command names a package installs.
func Commands(files []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, f := range files {
		for _, d := range binDirs {
			if strings.HasPrefix(f, d) && !strings.Contains(f[len(d):], "/") && f[len(d):] != "" {
				n := f[len(d):]
				if !seen[n] {
					seen[n] = true
					out = append(out, n)
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

// Exe returns the absolute path of the running lpm binary.
func Exe() string {
	p, err := os.Executable()
	if err != nil {
		return "lpm"
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// ShimScript returns the shim text for a command.
func ShimScript(lpm, source, pkgName, cmd string) string {
	return fmt.Sprintf("#!/bin/sh\n%s source=%s package=%s\nexec %s __exec %s %s \"$@\"\n",
		shimMarker, source, pkgName, shq(lpm), shq(source), shq(cmd))
}

// IsShim reports whether path is an lpm-generated shim.
func IsShim(path string) bool {
	b := make([]byte, 128)
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	n, _ := f.Read(b)
	return strings.Contains(string(b[:n]), shimMarker)
}

// Result summarises an export.
type Result struct {
	Created []string
	Skipped map[string]string // name -> reason
}

// Shims creates shims for cmds. A name already exported from another source
// is kept unless force; non-lpm files are never overwritten.
func Shims(g *db.Global, p config.Paths, source, pkgName string, cmds []string, force bool) Result {
	res := Result{Skipped: map[string]string{}}
	os.MkdirAll(p.Bin, 0o755)
	lpm := Exe()
	for _, c := range cmds {
		path := filepath.Join(p.Bin, c)
		if old := g.Shims[c]; old != nil && (old.Source != source || old.Package != pkgName) && !force {
			res.Skipped[c] = "already provided by " + old.Source + ":" + old.Package
			continue
		}
		if _, err := os.Lstat(path); err == nil && !IsShim(path) {
			res.Skipped[c] = path + " exists and is not an lpm shim"
			continue
		}
		if !force {
			if host := hostCommand(c, p.Bin); host != "" {
				res.Skipped[c] = "the host already has " + host
				continue
			}
		}
		if err := os.WriteFile(path+".tmp", []byte(ShimScript(lpm, source, pkgName, c)), 0o755); err != nil {
			res.Skipped[c] = err.Error()
			continue
		}
		os.Rename(path+".tmp", path)
		g.Shims[c] = &db.Shim{Name: c, Source: source, Package: pkgName, Target: c}
		res.Created = append(res.Created, c)
	}
	return res
}

// RemoveShims deletes all shims belonging to source:pkgName (or the whole
// source if pkgName is "").
func RemoveShims(g *db.Global, p config.Paths, source, pkgName string) []string {
	var removed []string
	for name, s := range g.Shims {
		if s.Source == source && (pkgName == "" || s.Package == pkgName) {
			path := filepath.Join(p.Bin, name)
			if IsShim(path) {
				os.Remove(path)
			}
			delete(g.Shims, name)
			removed = append(removed, name)
		}
	}
	sort.Strings(removed)
	return removed
}

// RewriteShims regenerates every shim (e.g. after lpm moved).
func RewriteShims(g *db.Global, p config.Paths) int {
	lpm := Exe()
	n := 0
	for name, s := range g.Shims {
		path := filepath.Join(p.Bin, name)
		if _, err := os.Lstat(path); err == nil && !IsShim(path) {
			continue
		}
		if os.WriteFile(path, []byte(ShimScript(lpm, s.Source, s.Package, s.Target)), 0o755) == nil {
			n++
		}
	}
	return n
}

// ---------------------------------------------------------------- desktop

// Desktop exports .desktop files and icons of a package.
func Desktop(g *db.Global, p config.Paths, root, source, pkgName string, files []string) []string {
	var out []string
	lpm := Exe()
	key := source + ":" + pkgName
	for _, f := range files {
		switch {
		case strings.HasPrefix(f, "usr/share/applications/") && strings.HasSuffix(f, ".desktop"):
			src, err := archive.ResolveAll(root, f)
			if err != nil {
				continue
			}
			b, err := os.ReadFile(src)
			if err != nil {
				continue
			}
			text := rewriteDesktop(string(b), lpm, source)
			os.MkdirAll(p.Apps, 0o755)
			dst := filepath.Join(p.Apps, "lpm-"+source+"-"+filepath.Base(f))
			if os.WriteFile(dst, []byte(text), 0o644) == nil {
				g.Desktop[dst] = key
				out = append(out, dst)
			}
		case strings.HasPrefix(f, "usr/share/icons/") || strings.HasPrefix(f, "usr/share/pixmaps/"):
			src, err := archive.ResolveAll(root, f)
			if err != nil {
				continue
			}
			rel := strings.TrimPrefix(strings.TrimPrefix(f, "usr/share/icons/"), "usr/share/")
			if strings.HasPrefix(f, "usr/share/pixmaps/") {
				rel = "hicolor/48x48/apps/" + filepath.Base(f)
			}
			if strings.HasSuffix(rel, "index.theme") || strings.HasSuffix(rel, "icon-theme.cache") {
				continue
			}
			dst := filepath.Join(p.Icons, rel)
			if _, err := os.Stat(dst); err == nil {
				if g.Icons[dst] == "" {
					continue // icon from the host or the user: leave it alone
				}
			}
			b, err := os.ReadFile(src)
			if err != nil {
				continue
			}
			os.MkdirAll(filepath.Dir(dst), 0o755)
			if os.WriteFile(dst, b, 0o644) == nil {
				g.Icons[dst] = key
			}
		}
	}
	return out
}

func rewriteDesktop(s, lpm, source string) string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		switch {
		case strings.HasPrefix(line, "Exec="):
			exe := lpm
			if strings.ContainsAny(exe, " \t\"'\\$`") { // desktop-entry quoting rules
				exe = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "`", "\\`", "$", `\$`).Replace(exe) + `"`
			}
			line = "Exec=" + exe + " __exec " + source + " " + strings.TrimPrefix(line, "Exec=")
		case strings.HasPrefix(line, "TryExec="):
			continue
		case strings.HasPrefix(line, "Name=") && !strings.Contains(line, "("+source+")"):
			line += " (" + source + ")"
		case strings.HasPrefix(line, "DBusActivatable="):
			line = "DBusActivatable=false"
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// RemoveDesktop deletes exported desktop files and icons of source:pkgName.
func RemoveDesktop(g *db.Global, source, pkgName string) {
	key := source + ":" + pkgName
	for f, k := range g.Desktop {
		if k == key || (pkgName == "" && strings.HasPrefix(k, source+":")) {
			os.Remove(f)
			delete(g.Desktop, f)
		}
	}
	for f, k := range g.Icons {
		if k == key || (pkgName == "" && strings.HasPrefix(k, source+":")) {
			os.Remove(f)
			delete(g.Icons, f)
		}
	}
}

// hostCommand returns the host's own executable named cmd on PATH (ignoring
// lpm's shim directory), or "".
func hostCommand(cmd, binDir string) string {
	for _, d := range filepath.SplitList(os.Getenv("PATH")) {
		if d == "" || filepath.Clean(d) == filepath.Clean(binDir) {
			continue
		}
		p := filepath.Join(d, cmd)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 && !IsShim(p) {
			return p
		}
	}
	return ""
}
