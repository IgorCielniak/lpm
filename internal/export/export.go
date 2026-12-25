// Package export makes store programs available on the host: command shims
// in the bin directory and .desktop launchers with their icons.
package export

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/IgorCielniak/lpm/internal/archive"
	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/db"
)

const shimMarker = "# lpm-shim"

// Markers written by v0.3.x, when the project was briefly called getod:
// still recognised so those shims and shell startup lines are not
// duplicated or orphaned.
const (
	getodShimMarker = "# getod-shim"
	getodRCMarker   = "# added by getod (aliases for exported commands)"
	getodHookMarker = "# added by getod (command-not-found hook)"
)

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

// ShimScript returns the shim text for a store command.
func ShimScript(lpm, source, pkgName, cmd string) string {
	s := &db.Shim{Source: source, Package: pkgName, Target: cmd}
	return fmt.Sprintf("#!/bin/sh\n%s source=%s package=%s\nexec %s \"$@\"\n", shimMarker, source, pkgName, command(lpm, s))
}

// IsShim reports whether path is an lpm-generated shim script or a symlink
// to the lpm binary.
func IsShim(path string) bool {
	if t, err := os.Readlink(path); err == nil {
		b := filepath.Base(t)
		return t == Exe() || b == "lpm" || strings.HasPrefix(b, "lpm-") || b == "getod" || strings.HasPrefix(b, "getod-")
	}
	b := make([]byte, 128)
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	n, _ := f.Read(b)
	return strings.Contains(string(b[:n]), shimMarker) || strings.Contains(string(b[:n]), getodShimMarker)
}

// owned reports whether path is an lpm export we may replace: a shim, a
// symlink to lpm, or the program link recorded for name.
func owned(g *db.Global, name, path string) bool {
	if IsShim(path) {
		return true
	}
	if old := g.Shims[name]; old != nil && old.Path != "" {
		if t, err := os.Readlink(path); err == nil && t == old.Path {
			return true
		}
	}
	return false
}

// Result summarises an export.
type Result struct {
	Created []string
	Skipped map[string]string // name -> reason
}

// Mode normalises an export mode.
func Mode(m string) string {
	switch m {
	case "symlink", "alias":
		return m
	}
	return "shim"
}

// Shims exports store commands. A name exported by something else is kept
// unless force; files lpm did not create are never touched; host commands
// are not shadowed unless force.
func Shims(g *db.Global, p config.Paths, mode, source, pkgName string, cmds []string, force bool) Result {
	targets := map[string]string{}
	for _, c := range cmds {
		targets[c] = ""
	}
	return export(g, p, mode, source, pkgName, targets, force)
}

// ProgramShims exports host programs (command -> executable path).
func ProgramShims(g *db.Global, p config.Paths, mode, key string, cmds map[string]string, force bool) Result {
	return export(g, p, mode, "program", key, cmds, force)
}

func export(g *db.Global, p config.Paths, mode, source, pkgName string, targets map[string]string, force bool) Result {
	mode = Mode(mode)
	res := Result{Skipped: map[string]string{}}
	os.MkdirAll(p.Bin, 0o755)
	names := make([]string, 0, len(targets))
	for c := range targets {
		names = append(names, c)
	}
	sort.Strings(names)
	aliasChanged := false
	for _, c := range names {
		path := filepath.Join(p.Bin, c)
		if old := g.Shims[c]; old != nil && (old.Source != source || old.Package != pkgName) && !force {
			res.Skipped[c] = "already provided by " + old.Source + ":" + old.Package
			continue
		}
		if _, err := os.Lstat(path); err == nil && !owned(g, c, path) {
			res.Skipped[c] = path + " exists and was not created by lpm"
			continue
		}
		if !force {
			if host := hostCommand(c, p.Bin); host != "" {
				res.Skipped[c] = "the host already has " + host
				continue
			}
		}
		sh := &db.Shim{Name: c, Source: source, Package: pkgName, Target: c, Path: targets[c], Mode: mode}
		if old := g.Shims[c]; old != nil && Mode(old.Mode) != mode {
			removeArtifact(p, old)
			aliasChanged = aliasChanged || Mode(old.Mode) == "alias"
		}
		if err := writeArtifact(p, sh); err != nil {
			res.Skipped[c] = err.Error()
			continue
		}
		g.Shims[c] = sh
		res.Created = append(res.Created, c)
		aliasChanged = aliasChanged || mode == "alias"
	}
	if aliasChanged {
		WriteAliases(g, p)
	}
	return res
}

// command returns the shell command an export runs.
func command(lpm string, s *db.Shim) string {
	if s.Path != "" {
		return shq(s.Path)
	}
	return shq(lpm) + " __exec " + shq(s.Source) + " " + shq(s.Target)
}

func writeArtifact(p config.Paths, s *db.Shim) error {
	path := filepath.Join(p.Bin, s.Name)
	switch Mode(s.Mode) {
	case "symlink":
		target := Exe() // multicall: lpm looks at the name it was run as
		if s.Path != "" {
			target = s.Path
		}
		os.Remove(path)
		return os.Symlink(target, path)
	case "alias":
		// no file: the aliases file is regenerated by the caller
		if fi, err := os.Lstat(path); err == nil && fi.Mode().IsRegular() && IsShim(path) {
			os.Remove(path)
		}
		return nil
	}
	var script string
	if s.Path != "" {
		script = fmt.Sprintf("#!/bin/sh\n%s source=%s package=%s\nexec %s \"$@\"\n", shimMarker, s.Source, s.Package, shq(s.Path))
	} else {
		// fall back to lpm on PATH if the binary moved since the shim was written
		// root's exports run for every user: they name the system's stores
		system := ""
		if p.Root {
			system = "LPM_SYSTEM=1 "
		}
		script = fmt.Sprintf("#!/bin/sh\n%s source=%s package=%s\nl=%s\n[ -x \"$l\" ] || l=$(command -v lpm) || { echo \"lpm: cannot find the lpm binary (run lpm doctor --fix)\" >&2; exit 127; }\n%sexec \"$l\" __exec %s %s \"$@\"\n",
			shimMarker, s.Source, s.Package, shq(Exe()), system, shq(s.Source), shq(s.Target))
	}
	if err := os.WriteFile(path+".tmp", []byte(script), 0o755); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func removeArtifact(p config.Paths, s *db.Shim) {
	path := filepath.Join(p.Bin, s.Name)
	if Mode(s.Mode) == "alias" {
		return
	}
	if _, err := os.Lstat(path); err == nil {
		if IsShim(path) {
			os.Remove(path)
		} else if t, err := os.Readlink(path); err == nil && s.Path != "" && t == s.Path {
			os.Remove(path)
		}
	}
}

// RemoveShims deletes all exports belonging to source:pkgName (or the whole
// source if pkgName is "").
func RemoveShims(g *db.Global, p config.Paths, source, pkgName string) []string {
	var removed []string
	aliases := false
	for name, s := range g.Shims {
		if s.Source == source && (pkgName == "" || s.Package == pkgName) {
			removeArtifact(p, s)
			aliases = aliases || Mode(s.Mode) == "alias"
			delete(g.Shims, name)
			removed = append(removed, name)
		}
	}
	if aliases {
		WriteAliases(g, p)
	}
	sort.Strings(removed)
	return removed
}

// SetMode re-creates every export in a new mode. Returns how many changed.
func SetMode(g *db.Global, p config.Paths, mode string) int {
	mode = Mode(mode)
	n := 0
	for _, s := range g.Shims {
		if Mode(s.Mode) == mode {
			continue
		}
		removeArtifact(p, s)
		s.Mode = mode
		if writeArtifact(p, s) == nil {
			n++
		}
	}
	WriteAliases(g, p)
	return n
}

// RewriteShims regenerates every export (e.g. after lpm moved).
func RewriteShims(g *db.Global, p config.Paths) int {
	n := 0
	for name, s := range g.Shims {
		path := filepath.Join(p.Bin, name)
		if _, err := os.Lstat(path); err == nil && !owned(g, name, path) {
			continue
		}
		if writeArtifact(p, s) == nil {
			n++
		}
	}
	WriteAliases(g, p)
	return n
}

// ---------------------------------------------------------------- aliases

const rcMarker = "# added by lpm (aliases for exported commands)"

// AliasFiles returns the POSIX and fish alias files.
func AliasFiles(p config.Paths) (sh, fish string) {
	return filepath.Join(p.Config, "aliases.sh"), filepath.Join(p.Config, "aliases.fish")
}

// WriteAliases regenerates the alias files from the alias-mode exports.
func WriteAliases(g *db.Global, p config.Paths) error {
	shPath, fishPath := AliasFiles(p)
	lpm := Exe()
	var names []string
	for n, s := range g.Shims {
		if Mode(s.Mode) == "alias" {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	var sh, fish strings.Builder
	sh.WriteString("# generated by lpm — do not edit; regenerated on every export\n")
	fish.WriteString("# generated by lpm — do not edit; regenerated on every export\n")
	for _, n := range names {
		cmd := command(lpm, g.Shims[n])
		fmt.Fprintf(&sh, "alias %s=%s\n", n, shq(cmd))
		fmt.Fprintf(&fish, "alias %s %s\n", n, shq(cmd))
	}
	if err := os.WriteFile(shPath, []byte(sh.String()), 0o644); err != nil {
		return err
	}
	return os.WriteFile(fishPath, []byte(fish.String()), 0o644)
}

// EnsureShellRC makes bash, zsh and fish load the alias files. It touches
// only files that already exist (fish: its conf.d) and returns the changed ones.
func EnsureShellRC(p config.Paths) ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	shPath, fishPath := AliasFiles(p)
	var changed []string
	line := fmt.Sprintf("[ -f %s ] && . %s  %s\n", shq(shPath), shq(shPath), rcMarker)
	for _, rc := range []string{".bashrc", ".zshrc"} {
		f := filepath.Join(home, rc)
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		if strings.Contains(string(b), rcMarker) || strings.Contains(string(b), getodRCMarker) {
			continue
		}
		sep := ""
		if len(b) > 0 && b[len(b)-1] != '\n' {
			sep = "\n"
		}
		fh, err := os.OpenFile(f, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			return changed, err
		}
		_, err = fh.WriteString(sep + line)
		fh.Close()
		if err != nil {
			return changed, err
		}
		changed = append(changed, f)
	}
	if fi, err := os.Stat(filepath.Join(home, ".config/fish")); err == nil && fi.IsDir() {
		conf := filepath.Join(home, ".config/fish/conf.d/lpm-aliases.fish")
		if _, err := os.Stat(conf); err != nil {
			os.MkdirAll(filepath.Dir(conf), 0o755)
			src := fmt.Sprintf("%s\ntest -f %s; and source %s\n", rcMarker, shq(fishPath), shq(fishPath))
			if err := os.WriteFile(conf, []byte(src), 0o644); err == nil {
				changed = append(changed, conf)
			}
		}
	}
	return changed, nil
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
			term := ""
			if strings.Contains(string(b), "\nTerminal=true") {
				term = terminalLink(g, p, key, strings.TrimSuffix(filepath.Base(f), ".desktop"))
			}
			text := rewriteDesktopWith(string(b), lpm, source, term)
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
	if IconPaths() {
		for _, d := range out {
			absoluteIcon(d, p.Icons)
		}
	}
	return out
}

// IconPaths reports whether exported entries need their icon as a file path:
// Sailfish OS's home screen does not look up icon names in the user's icon
// directory (its own entries use theme names, Android apps' entries absolute
// paths), so lpm's icons there stayed blank.
var IconPaths = func() bool { _, err := os.Stat("/etc/sailfish-release"); return err == nil }

// absoluteIcon replaces Icon=NAME in an exported entry with the path of that
// icon under icons (a scalable SVG first, launcher icons are large; else the
// biggest PNG), when lpm has it; other entries are left alone.
func absoluteIcon(entry, icons string) {
	b, err := os.ReadFile(entry)
	if err != nil {
		return
	}
	lines := strings.Split(string(b), "\n")
	changed := false
	for i, line := range lines {
		name, ok := strings.CutPrefix(line, "Icon=")
		if !ok || name == "" || strings.Contains(name, "/") {
			continue
		}
		best, bestSize := "", -1
		if f := filepath.Join(icons, "hicolor", "scalable", "apps", name+".svg"); fileExists(f) && svgTiny(f) {
			best, bestSize = f, 1<<30
		}
		pngs, _ := filepath.Glob(filepath.Join(icons, "hicolor", "*x*", "apps", name+".png"))
		for _, f := range pngs {
			var w int
			fmt.Sscanf(filepath.Base(filepath.Dir(filepath.Dir(f))), "%dx", &w)
			if w > bestSize {
				best, bestSize = f, w
			}
		}
		if f := filepath.Join(icons, "hicolor", "scalable", "apps", name+".svg"); best == "" && fileExists(f) {
			best = f // no PNG: an imperfect SVG beats a blank icon
		}
		if best != "" {
			lines[i] = "Icon=" + best
			changed = true
		}
	}
	if changed {
		os.WriteFile(entry, []byte(strings.Join(lines, "\n")), 0o644)
	}
}

// TerminalLauncher is the terminal that runs Terminal=true entries on hosts
// whose launcher ignores that key: Sailfish OS's home screen starts such an
// entry without a window, so it is wrapped in fingerterm -e. "" leaves the
// entries as they are (desktops that honour Terminal=).
var TerminalLauncher = func() string {
	if p, err := exec.LookPath("fingerterm"); err == nil {
		return p
	}
	return ""
}

// terminalLink is the command a terminal program's entry runs in on hosts
// whose launcher ignores Terminal=true (TerminalLauncher): a link to the
// terminal named after the program (btop-terminal), because Sailfish's home
// screen matches a running window to an entry by the program name it starts:
// every entry starting fingerterm just brought the open Terminal forward.
// The link belongs to the package (removed with its entries); "" when the
// host needs no wrapping.
func terminalLink(g *db.Global, p config.Paths, key, name string) string {
	term := TerminalLauncher()
	if term == "" {
		return ""
	}
	link := filepath.Join(p.Data, "terminal", name+"-terminal")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		return term
	}
	os.Remove(link)
	if err := os.Symlink(term, link); err != nil {
		return term
	}
	g.Desktop[link] = key
	return link
}

func rewriteDesktop(s, lpm, source string) string {
	term := ""
	if strings.Contains(s, "\nTerminal=true") {
		term = TerminalLauncher()
	}
	return rewriteDesktopWith(s, lpm, source, term)
}

// rewriteDesktopWith rewrites a package's entry to run through lpm; term,
// when set, is the terminal a Terminal=true entry runs in (fingerterm -e).
func rewriteDesktopWith(s, lpm, source, term string) string {
	if !strings.Contains(s, "\nTerminal=true") {
		term = ""
	}
	var out []string
	for _, line := range strings.Split(s, "\n") {
		switch {
		case strings.HasPrefix(line, "Exec="):
			exe := lpm
			if strings.ContainsAny(exe, " \t\"'\\$`") { // desktop-entry quoting rules
				exe = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "`", "\\`", "$", `\$`).Replace(exe) + `"`
			}
			line = "Exec=" + exe + " __exec " + source + " " + strings.TrimPrefix(line, "Exec=")
			if term != "" {
				// fingerterm -e takes one string and splits it at spaces: the plain
				// command, without the file arguments (%U, %f) it cannot pass on
				var words []string
				for _, w := range splitExec(strings.TrimPrefix(line, "Exec=")) {
					if !(len(w) == 2 && w[0] == '%') {
						words = append(words, w)
					}
				}
				line = "Exec=" + desktopQuote(term) + " -e " + `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "`", "\\`", "$", `\$`).Replace(strings.Join(words, " ")) + `"`
			}
		case strings.HasPrefix(line, "Terminal=") && term != "":
			line = "Terminal=false"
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

// ProgramDesktop exports a host program's desktop entry. exec replaces the
// program in Exec= lines (keeping arguments such as %U) unless empty; icon,
// if set, becomes an absolute Icon=. The file is owned by program:key.
func ProgramDesktop(g *db.Global, p config.Paths, key, id string, content []byte, exec, icon string) (string, error) {
	var out []string
	for _, line := range strings.Split(string(content), "\n") {
		switch {
		case strings.HasPrefix(line, "Exec=") && exec != "":
			args := ""
			if f := splitExec(strings.TrimPrefix(line, "Exec=")); len(f) > 1 {
				args = " " + strings.Join(f[1:], " ")
			}
			line = "Exec=" + desktopQuote(exec) + args
		case strings.HasPrefix(line, "TryExec="):
			continue
		case strings.HasPrefix(line, "Icon=") && icon != "":
			line = "Icon=" + icon
		case strings.HasPrefix(line, "DBusActivatable="):
			line = "DBusActivatable=false"
		case strings.HasPrefix(line, "X-AppImage-") || strings.HasPrefix(line, "X-AppImage_"):
			continue
		}
		out = append(out, line)
	}
	if err := os.MkdirAll(p.Apps, 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(p.Apps, "lpm-"+id+".desktop")
	if err := os.WriteFile(dst, []byte(strings.Join(out, "\n")), 0o644); err != nil {
		return "", err
	}
	g.Desktop[dst] = "program:" + key
	return dst, nil
}

// splitExec splits an Exec= value into words, honouring double quotes.
func splitExec(s string) []string {
	var out []string
	var cur strings.Builder
	inQ, have := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && inQ && i+1 < len(s):
			cur.WriteByte(c)
			cur.WriteByte(s[i+1])
			i++
		case c == '"':
			inQ = !inQ
			cur.WriteByte(c)
			have = true
		case (c == ' ' || c == '\t') && !inQ:
			if have {
				out = append(out, cur.String())
				cur.Reset()
				have = false
			}
		default:
			cur.WriteByte(c)
			have = true
		}
	}
	if have {
		out = append(out, cur.String())
	}
	return out
}

func desktopQuote(exe string) string {
	if strings.ContainsAny(exe, " \t\"'\\$`") {
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "`", "\\`", "$", `\$`).Replace(exe) + `"`
	}
	return exe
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

const hookMarker = "# added by lpm (command-not-found hook)"

// EnsureHookRC adds the command-not-found hook to existing bash/zsh startup
// files and fish's conf.d; returns the files it changed.
func EnsureHookRC(p config.Paths, lpm string) ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	var changed []string
	for rc, shell := range map[string]string{".bashrc": "bash", ".zshrc": "zsh"} {
		f := filepath.Join(home, rc)
		b, err := os.ReadFile(f)
		if err != nil || strings.Contains(string(b), hookMarker) || strings.Contains(string(b), getodHookMarker) {
			continue
		}
		sep := ""
		if len(b) > 0 && b[len(b)-1] != '\n' {
			sep = "\n"
		}
		line := fmt.Sprintf("%s[ -x %s ] && eval \"$(%s hook %s)\"  %s\n", sep, shq(lpm), shq(lpm), shell, hookMarker)
		fh, err := os.OpenFile(f, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			return changed, err
		}
		_, err = fh.WriteString(line)
		fh.Close()
		if err != nil {
			return changed, err
		}
		changed = append(changed, f)
	}
	if fi, err := os.Stat(filepath.Join(home, ".config/fish")); err == nil && fi.IsDir() {
		conf := filepath.Join(home, ".config/fish/conf.d/lpm-hook.fish")
		if _, err := os.Stat(conf); err != nil {
			os.MkdirAll(filepath.Dir(conf), 0o755)
			src := fmt.Sprintf("%s\ntest -x %s; and %s hook fish | source\n", hookMarker, shq(lpm), shq(lpm))
			if os.WriteFile(conf, []byte(src), 0o644) == nil {
				changed = append(changed, conf)
			}
		}
	}
	return changed, nil
}

// svgTiny reports whether an SVG icon only uses what Sailfish's renderer (Qt,
// SVG Tiny 1.2) draws: patterns, filters, masks and foreign objects come out
// black or missing there (btop's striped logo was a black "b"), so the PNG
// is used instead. Unreadable files count as drawable (the old choice).
func svgTiny(p string) bool {
	b, err := os.ReadFile(p)
	if err != nil {
		return true
	}
	for _, tag := range []string{"<pattern", "<filter", "<mask", "<foreignObject", "<feGaussianBlur"} {
		if strings.Contains(string(b), tag) {
			return false
		}
	}
	return true
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }
