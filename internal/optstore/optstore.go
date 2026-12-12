// Package optstore manages the /opt software layout used on Linux From Scratch
// systems that have no distribution package manager:
//
//	/opt/NAME/VERSION/   one version, installed with --prefix=/opt/NAME/VERSION
//	/opt/NAME/current    symlink to the active VERSION
//	/opt/scripts/NAME/   a local script (no versions)
//
// Linking puts symlinks into /usr/local (commands, libraries, headers, pkg-config
// files, man pages, desktop files, completions, GSettings schemas, icons), always
// through /opt/NAME/current, so switching versions is one symlink. Files that must
// sit at a fixed system path are listed in the version's optlink.extra file
// ("RELATIVE-PATH /ABSOLUTE/TARGET" per line); paths listed in optlink.skip are
// never linked.
//
// The on-disk records are those of the optlink shell tool (/var/lib/optlink/
// NAME.links, one link per line), so lpm and optlink can be used interchangeably.
package optstore

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// Layout holds the three directory trees the layout uses, and the system
// hooks run after links change. Tests point the directories at a temporary
// tree and replace the hooks.
type Layout struct {
	Opt   string // /opt
	Local string // /usr/local
	DB    string // /var/lib/optlink
	// CheckDirs are searched for broken links into Opt (Local is always searched).
	CheckDirs []string
	// System prefixes the system directories packages are integrated into
	// (/usr/share/dbus-1, /usr/lib/udev; "" = /). PixbufLoaders and GIOModules
	// are gdk-pixbuf's loader and GIO's module directories ("" = none).
	System        string
	PixbufLoaders string
	GIOModules    string
	// LibDirs replaces the dynamic loader's search directories in the library
	// check (tests; nil = /usr/local/lib, /etc/ld.so.conf and the defaults).
	LibDirs []string

	Hooks Hooks
}

// Hooks are the system commands run around link changes. A nil hook is skipped.
type Hooks struct {
	Ldconfig      func() error               // after shared libraries were linked or unlinked
	RefreshCaches func(local string)         // GSettings schemas, icon caches
	System        func(changed []string)     // after links in system directories changed (see systemRefresh)
	Snapshot      func(reason string) string // before a change; returns a message to show
}

// Default returns the system layout. LPM_OPT_ROOT prefixes all of its paths
// (a test or staging root).
func Default() *Layout {
	root := strings.TrimSuffix(os.Getenv("LPM_OPT_ROOT"), "/")
	l := &Layout{
		Opt:       root + "/opt",
		Local:     root + "/usr/local",
		DB:        root + "/var/lib/optlink",
		CheckDirs: []string{root + "/etc", root + "/usr/lib/udev"},
	}
	l.System = root
	l.PixbufLoaders = detectDir(root, "gdk-pixbuf-2.0", "gdk_pixbuf_moduledir",
		"/usr/lib64/gdk-pixbuf-2.0/2.10.0/loaders", "/usr/lib/gdk-pixbuf-2.0/2.10.0/loaders")
	l.GIOModules = detectDir(root, "gio-2.0", "giomoduledir", "/usr/lib64/gio/modules", "/usr/lib/gio/modules")
	if root == "" {
		l.Hooks = SystemHooks()
	}
	return l
}

// detectDir finds a system directory: pkg-config's variable of pkg, else the
// first fallback that exists (both under root); "" when there is none.
func detectDir(root, pkg, variable string, fallback ...string) string {
	if root == "" {
		if out, err := exec.Command("pkg-config", "--variable="+variable, pkg).Output(); err == nil {
			if d := strings.TrimSpace(string(out)); d != "" && isDir(d) {
				return d
			}
		}
	}
	for _, d := range fallback {
		if isDir(root + d) {
			return root + d
		}
	}
	return ""
}

// systemDirs are the system directories files of a package are linked into
// (besides /usr/local) when the directory exists: D-Bus services and policies,
// udev rules and hwdb, gdk-pixbuf loaders, GIO modules.
func (l *Layout) systemDirs() [][2]string {
	return [][2]string{
		{"share/dbus-1/services/*.service", l.System + "/usr/share/dbus-1/services"},
		{"share/dbus-1/system.d/*.conf", l.System + "/usr/share/dbus-1/system.d"},
		{"lib/udev/rules.d/*.rules", l.System + "/usr/lib/udev/rules.d"},
		{"lib/udev/hwdb.d/*.hwdb", l.System + "/usr/lib/udev/hwdb.d"},
		{"lib/gdk-pixbuf-2.0/2.10.0/loaders/*.so", l.PixbufLoaders},
		{"lib64/gdk-pixbuf-2.0/2.10.0/loaders/*.so", l.PixbufLoaders},
		{"lib/gio/modules/*.so", l.GIOModules},
		{"lib64/gio/modules/*.so", l.GIOModules},
	}
}

// SystemHooks runs ldconfig and refreshes the schema and icon caches under
// /usr/local/share. The snapshot hook is set by the caller (lpm: package sysnap).
func SystemHooks() Hooks {
	return Hooks{
		Ldconfig: func() error {
			out, err := exec.Command("ldconfig").CombinedOutput()
			if err != nil {
				return fmt.Errorf("ldconfig: %v: %s", err, strings.TrimSpace(string(out)))
			}
			return nil
		},
		RefreshCaches: RefreshCaches,
		System:        RefreshSystem,
	}
}

// RefreshSystem tells the system about changed files in its directories:
// the system bus rereads its policies, udev its rules and hwdb, gdk-pixbuf
// and GIO their module caches. Missing tools are skipped; failures are
// reported.
func RefreshSystem(changed []string) {
	ReloadDaemons(changed)
	has := func(part string) string {
		for _, c := range changed {
			if strings.Contains(c, part) {
				return c
			}
		}
		return ""
	}
	if has("/udev/hwdb.d/") != "" {
		run("udevadm", "hwdb", "--update")
	}
	if has("/gdk-pixbuf-2.0/") != "" {
		run("gdk-pixbuf-query-loaders", "--update-cache")
	}
	if c := has("/gio/modules/"); c != "" {
		run("gio-querymodules", filepath.Dir(c))
	}
}

// ReloadDaemons tells running daemons about changed files they read: the
// system bus its policies, udev its rules.
func ReloadDaemons(changed []string) {
	has := func(part string) string {
		for _, c := range changed {
			if strings.Contains(c, part) {
				return c
			}
		}
		return ""
	}
	if has("/dbus-1/system.d/") != "" {
		run("dbus-send", "--system", "--type=method_call", "--dest=org.freedesktop.DBus", "/", "org.freedesktop.DBus.ReloadConfig")
	}
	if has("/udev/rules.d/") != "" {
		run("udevadm", "control", "--reload")
	}
}

// run runs a tool if it is installed, reporting a failure.
func run(argv ...string) {
	if _, err := exec.LookPath(argv[0]); err != nil {
		return
	}
	if out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "lpm: %s: %v: %s\n", strings.Join(argv, " "), err, strings.TrimSpace(string(out)))
	}
}

// RefreshCaches rebuilds the GSettings schemas and icon caches below dir
// (/usr/local, /usr).
func RefreshCaches(local string) {
	if d := filepath.Join(local, "share/glib-2.0/schemas"); isDir(d) {
		if p, err := exec.LookPath("glib-compile-schemas"); err == nil {
			if err := exec.Command(p, d).Run(); err != nil {
				fmt.Fprintf(os.Stderr, "lpm: glib-compile-schemas %s failed: %v\n", d, err)
			}
		}
	}
	tool := ""
	for _, t := range []string{"gtk4-update-icon-cache", "gtk-update-icon-cache"} {
		if p, err := exec.LookPath(t); err == nil {
			tool = p
			break
		}
	}
	if tool == "" {
		return
	}
	themes, _ := filepath.Glob(filepath.Join(local, "share/icons/*"))
	for _, t := range themes {
		if !isDir(t) {
			continue
		}
		if fileExists(filepath.Join(t, "index.theme")) || filepath.Base(t) == "hicolor" {
			exec.Command(tool, "-q", "-t", "-f", t).Run()
		}
	}
}

var nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)

// ValidName reports whether name can be a package or script name.
func ValidName(name string) bool { return nameRE.MatchString(name) && name != "scripts" }

func checkName(name string) error {
	if !ValidName(name) {
		return fmt.Errorf("invalid name: %q", name)
	}
	return nil
}

// Root returns the path links of name point through: /opt/scripts/NAME for a
// script, /opt/NAME/current for a package.
func (l *Layout) Root(name string) (string, error) {
	if err := checkName(name); err != nil {
		return "", err
	}
	if s := filepath.Join(l.Opt, "scripts", name); isDir(s) {
		return s, nil
	}
	cur := filepath.Join(l.Opt, name, "current")
	if fi, err := os.Lstat(cur); err == nil && fi.Mode()&fs.ModeSymlink != 0 && isDir(cur) {
		return cur, nil
	}
	return "", fmt.Errorf("%s: no %s/scripts/%s and no %s/%s/current", name, l.Opt, name, l.Opt, name)
}

// Link is one planned symlink: Target (in /usr/local or an extra path) points
// to Root/Rel.
type Link struct {
	Rel    string
	Target string
}

// Plan lists the links name should have, and the paths optlink.skip excludes.
func (l *Layout) Plan(name string) (root string, links []Link, skipped []string, err error) {
	root, err = l.Root(name)
	if err != nil {
		return "", nil, nil, err
	}
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", nil, nil, err
	}
	links, skipped, err = l.planReal(real)
	return root, links, skipped, err
}

// PlanVersion lists the links name would have with VERSION current (lpm opt
// switch -n), and the paths optlink.skip excludes.
func (l *Layout) PlanVersion(name, version string) (links []Link, skipped []string, err error) {
	if err := checkName(name); err != nil {
		return nil, nil, err
	}
	dir := filepath.Join(l.Opt, name, version)
	if version == "" || version == "current" || strings.Contains(version, "/") || !isDir(dir) {
		return nil, nil, fmt.Errorf("no version %s", dir)
	}
	return l.planReal(dir)
}

func (l *Layout) planReal(real string) (links []Link, skipped []string, err error) {
	all, err := l.plan(real)
	if err != nil {
		return nil, nil, err
	}
	skip, err := readSkip(filepath.Join(real, "optlink.skip"))
	if err != nil {
		return nil, nil, err
	}
	for _, k := range all {
		if skipped1(skip, k.Rel) {
			skipped = append(skipped, k.Rel)
			continue
		}
		links = append(links, k)
	}
	return links, skipped, nil
}

// skipped1 reports whether optlink.skip lists rel or a directory above it.
func skipped1(skip map[string]bool, rel string) bool {
	for p := rel; p != "." && p != "/" && p != ""; p = filepath.Dir(p) {
		if skip[p] {
			return true
		}
	}
	return false
}

// walkFiles lists the files and symlinks below dir, sorted.
func walkFiles(dir string) []string {
	var found []string
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			found = append(found, p)
		}
		return nil
	})
	sort.Strings(found)
	return found
}

// glob lists the non-hidden entries matching pattern (relative to real), sorted.
func glob(real, pattern string) []string {
	m, _ := filepath.Glob(filepath.Join(real, pattern))
	out := m[:0]
	for _, p := range m {
		if !strings.HasPrefix(filepath.Base(p), ".") {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

func (l *Layout) plan(real string) ([]Link, error) {
	var links []Link
	rel := func(p string) string { return strings.TrimPrefix(p, real+"/") }
	add := func(r, target string) { links = append(links, Link{Rel: r, Target: target}) }

	for _, d := range []string{"bin", "sbin"} {
		for _, f := range glob(real, d+"/*") {
			add(rel(f), filepath.Join(l.Local, d, filepath.Base(f)))
		}
	}
	// lib64: meson's default libdir on a multilib-style LFS (/usr/lib64)
	for _, pat := range []string{"lib/*.so", "lib/*.so.*", "lib64/*.so", "lib64/*.so.*"} {
		for _, f := range glob(real, pat) {
			add(rel(f), filepath.Join(l.Local, "lib", filepath.Base(f)))
		}
	}
	for _, pat := range []string{"lib/pkgconfig/*.pc", "lib64/pkgconfig/*.pc", "share/pkgconfig/*.pc"} {
		for _, f := range glob(real, pat) {
			add(rel(f), filepath.Join(l.Local, "lib/pkgconfig", filepath.Base(f)))
		}
	}
	for _, f := range glob(real, "include/*") {
		if fi, err := os.Lstat(f); err == nil && fi.IsDir() {
			// header directories are shared namespaces (X11/, xcb/, libdrm/…):
			// one link per file, so several packages can add headers to them
			for _, h := range walkFiles(f) {
				add(rel(h), filepath.Join(l.Local, rel(h)))
			}
			continue
		}
		add(rel(f), filepath.Join(l.Local, "include", filepath.Base(f)))
	}
	for _, f := range glob(real, "share/man/man*/*") {
		add(rel(f), filepath.Join(l.Local, rel(f)))
	}
	// shared data directories other programs search in /usr/local/share: polkit's actions and
	// rules (polkitd reads /usr/local/share/polkit-1), gettext's ITS rules (msgfmt, building
	// packages that translate .policy/.metainfo files), freedesktop thumbnailers (tumbler)
	for _, d := range []string{"applications", "pixmaps", "metainfo", "bash-completion/completions",
		"zsh/site-functions", "fish/vendor_completions.d", "polkit-1/actions", "polkit-1/rules.d",
		"gettext/its", "thumbnailers"} {
		for _, f := range glob(real, "share/"+d+"/*") {
			add(rel(f), filepath.Join(l.Local, "share", d, filepath.Base(f)))
		}
	}
	for _, pat := range []string{"share/glib-2.0/schemas/*.xml", "share/glib-2.0/schemas/*.override"} {
		for _, f := range glob(real, pat) {
			add(rel(f), filepath.Join(l.Local, rel(f)))
		}
	}
	if icons := filepath.Join(real, "share/icons"); isDir(icons) {
		var found []string
		filepath.WalkDir(icons, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if (d.Type().IsRegular() || d.Type()&fs.ModeSymlink != 0) && d.Name() != "icon-theme.cache" {
				found = append(found, p)
			}
			return nil
		})
		sort.Strings(found)
		for _, f := range found {
			add(rel(f), filepath.Join(l.Local, rel(f)))
		}
	}
	for _, sd := range l.systemDirs() {
		if sd[1] == "" || !isDir(sd[1]) {
			continue
		}
		for _, f := range glob(real, sd[0]) {
			add(rel(f), filepath.Join(sd[1], filepath.Base(f)))
		}
	}
	extra, err := readExtra(real)
	if err != nil {
		return nil, err
	}
	// optlink.extra may name a target the automatic links already have
	seen := map[string]bool{}
	var out []Link
	for _, k := range append(links, extra...) {
		if !seen[k.Target] {
			seen[k.Target] = true
			out = append(out, k)
		}
	}
	return out, nil
}

// readExtra parses optlink.extra: "RELATIVE-PATH /ABSOLUTE/TARGET" per line.
func readExtra(real string) ([]Link, error) {
	p := filepath.Join(real, "optlink.extra")
	f, err := os.Open(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Link
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		r := fields[0]
		target := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(sc.Text()), r))
		if !strings.HasPrefix(target, "/") || strings.HasPrefix(r, "/") || strings.Contains(r, "..") {
			return nil, fmt.Errorf("bad line in %s: %s", p, sc.Text())
		}
		if _, err := os.Stat(filepath.Join(real, r)); err != nil {
			return nil, fmt.Errorf("%s: %s does not exist in %s", p, r, real)
		}
		out = append(out, Link{Rel: r, Target: target})
	}
	return out, sc.Err()
}

// readSkip parses optlink.skip: one relative path per line, # comments.
func readSkip(p string) (map[string]bool, error) {
	skip := map[string]bool{}
	f, err := os.Open(p)
	if errors.Is(err, fs.ErrNotExist) {
		return skip, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		skip[line] = true
	}
	return skip, sc.Err()
}

// Conflict is a target path that exists and is not this package's own link.
type Conflict struct {
	Target, Is string
}

func (c Conflict) String() string { return fmt.Sprintf("%s exists (-> %s)", c.Target, c.Is) }

// ConflictError lists the conflicts that stopped a link; nothing was changed.
type ConflictError struct {
	Name      string
	Conflicts []Conflict
}

func (e *ConflictError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s: not linked because of conflicts (nothing changed):", e.Name)
	for _, c := range e.Conflicts {
		b.WriteString("\n  " + c.String())
	}
	return b.String()
}

// LinkResult reports what Link did.
type LinkResult struct {
	Root     string
	Made     int // new links
	Total    int // links the package has
	Skipped  []string
	Removed  int    // links to files the package no longer has (Reinstall)
	Snapshot string // message from the snapshot hook
}

// Link creates the links of name. If any target exists and is not already
// this package's link, nothing is changed and a *ConflictError is returned.
func (l *Layout) Link(name string) (*LinkResult, error) {
	res, err := l.link(name, true)
	return res, err
}

func (l *Layout) link(name string, snapshot bool) (*LinkResult, error) {
	root, plan, skipped, err := l.Plan(name)
	if err != nil {
		return nil, err
	}
	if len(plan) == 0 {
		return nil, fmt.Errorf("%s: nothing to link in %s", name, root)
	}
	// a directory above a target that is a whole-directory link into /opt
	// (how header directories were linked before) becomes a real directory
	// with one link per file, for whichever package owns it
	for _, k := range plan {
		if err := l.splitDirLinks(k.Target); err != nil {
			return nil, err
		}
	}
	var conflicts []Conflict
	for _, k := range plan {
		want := root + "/" + k.Rel
		fi, err := os.Lstat(k.Target)
		if err != nil {
			continue
		}
		if fi.Mode()&fs.ModeSymlink == 0 {
			conflicts = append(conflicts, Conflict{k.Target, "regular file"})
		} else if t, _ := os.Readlink(k.Target); t != want {
			conflicts = append(conflicts, Conflict{k.Target, t})
		}
	}
	if len(conflicts) > 0 {
		return nil, &ConflictError{Name: name, Conflicts: conflicts}
	}
	res := &LinkResult{Root: root, Total: len(plan), Skipped: skipped}
	if snapshot && l.Hooks.Snapshot != nil {
		res.Snapshot = l.Hooks.Snapshot("lpm-link-" + name)
	}
	recorded, err := l.Recorded(name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	set := map[string]bool{}
	for _, t := range recorded {
		set[t] = true
	}
	var made []string
	for _, k := range plan {
		set[k.Target] = true
		if _, err := os.Lstat(k.Target); err == nil {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(k.Target), 0o755); err != nil {
			return res, err
		}
		if err := os.Symlink(root+"/"+k.Rel, k.Target); err != nil {
			return res, fmt.Errorf("could not create %s: %w", k.Target, err)
		}
		res.Made++
		made = append(made, k.Target)
	}
	if err := l.writeRecord(name, set); err != nil {
		return res, err
	}
	l.afterChange(made)
	return res, nil
}

// splitDirLinks replaces each directory above target (below l.Local) that is
// a symlink into /opt by a real directory holding one link per file, and
// updates the owner's record. The same files stay reachable at the same paths.
func (l *Layout) splitDirLinks(target string) error {
	var above []string
	for d := filepath.Dir(target); strings.HasPrefix(d, l.Local+"/"); d = filepath.Dir(d) {
		above = append(above, d)
	}
	for i := len(above) - 1; i >= 0; i-- { // outermost first
		d := above[i]
		fi, err := os.Lstat(d)
		if err != nil || fi.Mode()&fs.ModeSymlink == 0 {
			continue
		}
		owner, _, err := l.Owner(d)
		if err != nil {
			return fmt.Errorf("%s is a symlink in the way of %s: %v", d, target, err)
		}
		recorded, err := l.Recorded(owner)
		if err != nil || !contains(recorded, d) {
			return fmt.Errorf("%s points into /opt/%s but is not in its record (lpm opt check)", d, owner)
		}
		dest, _ := os.Readlink(d)
		if !filepath.IsAbs(dest) {
			dest = filepath.Join(filepath.Dir(d), dest)
		}
		if !isDir(dest) {
			return fmt.Errorf("%s -> %s is not a directory", d, dest)
		}
		files := walkFiles(dest)
		if err := os.Remove(d); err != nil {
			return err
		}
		set := map[string]bool{}
		for _, t := range recorded {
			if t != d {
				set[t] = true
			}
		}
		for _, f := range files {
			t := d + strings.TrimPrefix(f, dest)
			if err := os.MkdirAll(filepath.Dir(t), 0o755); err != nil {
				return err
			}
			if err := os.Symlink(f, t); err != nil {
				return fmt.Errorf("could not create %s: %w", t, err)
			}
			set[t] = true
		}
		if err := l.writeRecord(owner, set); err != nil {
			return err
		}
	}
	return nil
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// pruneIncludeDirs removes directories below include/ that became empty.
func (l *Layout) pruneIncludeDirs(removed string) {
	inc := filepath.Join(l.Local, "include")
	for d := filepath.Dir(removed); strings.HasPrefix(d, inc+"/"); d = filepath.Dir(d) {
		if os.Remove(d) != nil { // not empty (or not there): stop
			break
		}
	}
}

func isLib(local, target string) bool {
	return filepath.Dir(target) == filepath.Join(local, "lib") && strings.Contains(filepath.Base(target), ".so")
}

func (l *Layout) afterChange(changed []string) {
	libs := false
	for _, c := range changed {
		if isLib(l.Local, c) {
			libs = true
		}
	}
	if libs && l.Hooks.Ldconfig != nil {
		if err := l.Hooks.Ldconfig(); err != nil {
			fmt.Fprintln(os.Stderr, "lpm:", err)
		}
	}
	if l.Hooks.RefreshCaches != nil {
		l.Hooks.RefreshCaches(l.Local)
	}
	if len(changed) > 0 && l.Hooks.System != nil {
		l.Hooks.System(changed)
	}
}

func (l *Layout) recordPath(name string) string { return filepath.Join(l.DB, name+".links") }

// Recorded returns the links recorded for name.
func (l *Layout) Recorded(name string) ([]string, error) {
	if err := checkName(name); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(l.recordPath(name))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		if line != "" {
			out = append(out, line)
		}
	}
	return out, nil
}

func (l *Layout) writeRecord(name string, set map[string]bool) error {
	if err := os.MkdirAll(l.DB, 0o755); err != nil {
		return err
	}
	lines := make([]string, 0, len(set))
	for t := range set {
		lines = append(lines, t)
	}
	sort.Strings(lines)
	tmp := l.recordPath(name) + ".new"
	if err := os.WriteFile(tmp, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, l.recordPath(name))
}

// UnlinkResult reports what Unlink did.
type UnlinkResult struct {
	Removed  int
	Snapshot string
}

// Unlink removes the recorded links of name that still point into its /opt
// directory, and forgets the record.
func (l *Layout) Unlink(name string) (*UnlinkResult, error) {
	recorded, err := l.Recorded(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s: no links recorded", name)
	}
	if err != nil {
		return nil, err
	}
	res := &UnlinkResult{}
	if l.Hooks.Snapshot != nil {
		res.Snapshot = l.Hooks.Snapshot("lpm-unlink-" + name)
	}
	pkgDir := filepath.Join(l.Opt, name) + "/"
	scriptDir := filepath.Join(l.Opt, "scripts", name) + "/"
	var removed []string
	for _, t := range recorded {
		fi, err := os.Lstat(t)
		if err != nil || fi.Mode()&fs.ModeSymlink == 0 {
			continue
		}
		dest, _ := os.Readlink(t)
		if strings.HasPrefix(dest, pkgDir) || strings.HasPrefix(dest, scriptDir) {
			if os.Remove(t) == nil {
				res.Removed++
				removed = append(removed, t)
				l.pruneIncludeDirs(t)
			}
		}
	}
	if err := os.Remove(l.recordPath(name)); err != nil {
		return res, err
	}
	l.afterChange(removed)
	return res, nil
}

// Remove deletes one version of name from /opt, or with version "" the whole
// package after removing its links. The current version is not removed on its
// own (switch to another first). Files a build installed into /etc or /var stay.
// CheckRemoveVersion checks that version of name can be removed (it exists
// and is not the current one) without removing it (lpm opt remove -n).
func (l *Layout) CheckRemoveVersion(name, version string) error {
	if err := checkName(name); err != nil {
		return err
	}
	dir := filepath.Join(l.Opt, name)
	if version == "" || version == "current" || strings.Contains(version, "/") || !isDir(filepath.Join(dir, version)) {
		return fmt.Errorf("no version %s", filepath.Join(dir, version))
	}
	if cur, _ := os.Readlink(filepath.Join(dir, "current")); cur == version {
		return fmt.Errorf("%s %s is the current version: switch to another first, or remove the whole package", name, version)
	}
	return nil
}

func (l *Layout) Remove(name, version string) (*UnlinkResult, error) {
	if err := checkName(name); err != nil {
		return nil, err
	}
	dir := filepath.Join(l.Opt, name)
	if !isDir(dir) {
		return nil, fmt.Errorf("%s is not installed", dir)
	}
	snap := func(reason string) *UnlinkResult {
		res := &UnlinkResult{}
		if l.Hooks.Snapshot != nil {
			res.Snapshot = l.Hooks.Snapshot(reason)
		}
		return res
	}
	if version != "" {
		if err := l.CheckRemoveVersion(name, version); err != nil {
			return nil, err
		}
		res := snap("lpm-remove-" + name + "-" + version)
		return res, os.RemoveAll(filepath.Join(dir, version))
	}
	var res *UnlinkResult
	if _, err := l.Recorded(name); err == nil {
		if res, err = l.Unlink(name); err != nil {
			return res, err
		}
	} else {
		res = snap("lpm-remove-" + name)
	}
	return res, os.RemoveAll(dir)
}

// Switch makes version the current one of name, links the files the new
// version adds and removes the links of files it no longer has (an old
// library's full name, say), which would otherwise dangle.
func (l *Layout) Switch(name, version string) (*LinkResult, error) {
	if err := checkName(name); err != nil {
		return nil, err
	}
	if version == "" || version == "current" || strings.Contains(version, "/") || !isDir(filepath.Join(l.Opt, name, version)) {
		return nil, fmt.Errorf("no version %s", filepath.Join(l.Opt, name, version))
	}
	msg := ""
	if l.Hooks.Snapshot != nil {
		msg = l.Hooks.Snapshot("lpm-switch-" + name)
	}
	if err := l.setCurrent(name, version); err != nil {
		return nil, err
	}
	res, err := l.link(name, false)
	if res != nil {
		res.Snapshot = msg
	}
	if err != nil {
		return res, err
	}
	res.Removed, err = l.pruneDangling(name)
	return res, err
}

// setCurrent points /opt/NAME/current at version (atomically).
func (l *Layout) setCurrent(name, version string) error {
	cur := filepath.Join(l.Opt, name, "current")
	tmp := cur + ".new"
	os.Remove(tmp)
	if err := os.Symlink(version, tmp); err != nil {
		return err
	}
	return os.Rename(tmp, cur)
}

// Package describes one entry of /opt.
type Package struct {
	Name     string
	Script   bool
	Managed  bool // has a current link (or is a script)
	Current  string
	Versions []string
	Links    int // recorded links (-1: none recorded)
}

// List returns the packages and scripts in /opt, sorted by name.
func (l *Layout) List() ([]Package, error) {
	ents, err := os.ReadDir(l.Opt)
	if err != nil {
		return nil, err
	}
	var out []Package
	links := func(name string) int {
		r, err := l.Recorded(name)
		if err != nil {
			return -1
		}
		return len(r)
	}
	for _, e := range ents {
		name := e.Name()
		dir := filepath.Join(l.Opt, name)
		if name == "scripts" || !isDir(dir) || strings.HasPrefix(name, ".") {
			continue
		}
		p := Package{Name: name, Links: -1}
		if cur, err := os.Readlink(filepath.Join(dir, "current")); err == nil {
			p.Managed, p.Current = true, cur
			vs, _ := os.ReadDir(dir)
			for _, v := range vs {
				if v.Name() != "current" && isDir(filepath.Join(dir, v.Name())) {
					p.Versions = append(p.Versions, v.Name())
				}
			}
			if ValidName(name) {
				p.Links = links(name)
			}
		}
		out = append(out, p)
	}
	scripts, _ := os.ReadDir(filepath.Join(l.Opt, "scripts"))
	for _, e := range scripts {
		if isDir(filepath.Join(l.Opt, "scripts", e.Name())) && ValidName(e.Name()) {
			out = append(out, Package{Name: e.Name(), Script: true, Managed: true, Links: links(e.Name())})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Script != out[j].Script {
			return !out[i].Script
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// Owner returns the package or script a linked path belongs to.
func (l *Layout) Owner(p string) (name string, script bool, err error) {
	t, err := os.Readlink(p)
	if err != nil {
		return "", false, fmt.Errorf("%s is not a symlink", p)
	}
	if !path.IsAbs(t) {
		t = filepath.Join(filepath.Dir(p), t)
	}
	if rest, ok := strings.CutPrefix(t, filepath.Join(l.Opt, "scripts")+"/"); ok {
		return strings.SplitN(rest, "/", 2)[0], true, nil
	}
	if rest, ok := strings.CutPrefix(t, l.Opt+"/"); ok {
		return strings.SplitN(rest, "/", 2)[0], false, nil
	}
	return "", false, fmt.Errorf("%s does not point into %s", p, l.Opt)
}

// Problem is one inconsistency found by Check.
type Problem struct {
	Kind   string // broken, not-linked, missing-link, missing-lib
	Path   string
	Detail string
}

func (p Problem) String() string {
	switch p.Kind {
	case "broken":
		return fmt.Sprintf("broken: %s -> %s", p.Path, p.Detail)
	case "not-linked":
		return fmt.Sprintf("not linked: %s (lpm opt link %s)", p.Path, p.Path)
	case "missing-lib":
		return fmt.Sprintf("missing library: %s needs %s", p.Path, p.Detail)
	default:
		return fmt.Sprintf("missing link: %s (%s)", p.Path, p.Detail)
	}
}

// Check finds broken links into /opt, packages without recorded links, and
// recorded links that disappeared.
func (l *Layout) Check() ([]Problem, error) {
	var probs []Problem
	for _, dir := range append([]string{l.Local}, l.CheckDirs...) {
		if !isDir(dir) {
			continue
		}
		dev := deviceOf(dir)
		filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() && p != dir && deviceOf(p) != dev {
				return fs.SkipDir
			}
			if d.Type()&fs.ModeSymlink == 0 {
				return nil
			}
			t, err := os.Readlink(p)
			if err != nil || !strings.HasPrefix(t, l.Opt+"/") {
				return nil
			}
			if _, err := os.Stat(p); err != nil {
				probs = append(probs, Problem{"broken", p, t})
			}
			return nil
		})
	}
	pkgs, err := l.List()
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, p := range pkgs {
		if p.Managed && p.Links < 0 {
			probs = append(probs, Problem{"not-linked", p.Name, ""})
		}
	}
	records, _ := filepath.Glob(filepath.Join(l.DB, "*.links"))
	sort.Strings(records)
	for _, r := range records {
		name := strings.TrimSuffix(filepath.Base(r), ".links")
		targets, err := l.Recorded(name)
		if err != nil {
			continue
		}
		for _, t := range targets {
			if fi, err := os.Lstat(t); err != nil || fi.Mode()&fs.ModeSymlink == 0 {
				probs = append(probs, Problem{"missing-link", t, filepath.Base(r)})
			}
		}
	}
	missing, err := l.MissingLibs()
	if err != nil {
		return probs, err
	}
	for _, m := range missing {
		probs = append(probs, Problem{"missing-lib", m.File, m.Lib})
	}
	return probs, nil
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// deviceOf returns the device a path is on (to stay on one filesystem, like find -xdev).
func deviceOf(p string) uint64 {
	var st syscall.Stat_t
	if err := syscall.Lstat(p, &st); err != nil {
		return 0
	}
	return uint64(st.Dev)
}

var versionRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+~-]*$`)

// ValidVersion reports whether v can be a version directory name.
func ValidVersion(v string) bool { return versionRE.MatchString(v) && v != "current" }

// Install copies the staged prefix tree src to /opt/NAME/VERSION, makes it
// current and links it. When linking fails (a target is taken) everything is
// put back: the new version directory is removed and the previous current
// version (if any) is current again. With rootOwned the copy is chowned to
// root, for trees built by an unprivileged user.
func (l *Layout) Install(name, version, src string, rootOwned bool) (*LinkResult, error) {
	if err := checkName(name); err != nil {
		return nil, err
	}
	if !ValidVersion(version) {
		return nil, fmt.Errorf("invalid version %q", version)
	}
	if !isDir(src) {
		return nil, fmt.Errorf("%s is not a directory", src)
	}
	if isDir(filepath.Join(l.Opt, "scripts", name)) {
		return nil, fmt.Errorf("%s is a script in %s/scripts", name, l.Opt)
	}
	dest := filepath.Join(l.Opt, name, version)
	if _, err := os.Lstat(dest); err == nil {
		return nil, fmt.Errorf("%s already exists (remove it or build another version)", dest)
	}
	msg := ""
	if l.Hooks.Snapshot != nil {
		msg = l.Hooks.Snapshot("lpm-install-" + name)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return nil, err
	}
	tmp, err := copyIn(src, dest, rootOwned)
	if err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, dest); err != nil {
		os.RemoveAll(tmp)
		return nil, err
	}
	cur := filepath.Join(l.Opt, name, "current")
	prev, prevErr := os.Readlink(cur)
	undo := func() {
		if prevErr == nil {
			l.setCurrent(name, prev)
		} else {
			os.Remove(cur)
		}
		os.RemoveAll(dest)
		if ents, _ := os.ReadDir(filepath.Dir(dest)); len(ents) == 0 {
			os.Remove(filepath.Dir(dest))
		}
	}
	if err := l.setCurrent(name, version); err != nil {
		undo()
		return nil, err
	}
	res, err := l.link(name, false)
	if err != nil {
		undo()
		return nil, err
	}
	res.Snapshot = msg
	// a new version that is now current: links of files the old one had but this
	// one has not (an old library's full name) would dangle
	res.Removed, err = l.pruneDangling(name)
	return res, err
}

// copyIn copies src next to dest (dest.lpm-tmp, owned by root when asked) and
// returns that path.
func copyIn(src, dest string, rootOwned bool) (string, error) {
	tmp := dest + ".lpm-tmp"
	os.RemoveAll(tmp)
	if out, err := exec.Command("cp", "-a", "--reflink=auto", "--", src, tmp).CombinedOutput(); err != nil {
		os.RemoveAll(tmp)
		return "", fmt.Errorf("copying to %s: %v: %s", tmp, err, strings.TrimSpace(string(out)))
	}
	if rootOwned {
		if out, err := exec.Command("chown", "-hR", "0:0", "--", tmp).CombinedOutput(); err != nil {
			os.RemoveAll(tmp)
			return "", fmt.Errorf("chown %s: %v: %s", tmp, err, strings.TrimSpace(string(out)))
		}
	}
	return tmp, nil
}

// exchange swaps the directories a and b: atomically where the filesystem
// can (renameat2 RENAME_EXCHANGE), else with three renames via a.lpm-swap.
func exchange(a, b string) error {
	err := unix.Renameat2(unix.AT_FDCWD, a, unix.AT_FDCWD, b, unix.RENAME_EXCHANGE)
	if err == nil || !(errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EOPNOTSUPP)) {
		return err
	}
	return exchangeByRename(a, b)
}

// exchangeByRename swaps a and b with three renames (not atomic).
func exchangeByRename(a, b string) error {
	swap := a + ".lpm-swap"
	if err := os.Rename(b, swap); err != nil {
		return err
	}
	if err := os.Rename(a, b); err != nil {
		os.Rename(swap, b)
		return err
	}
	return os.Rename(swap, a)
}

// Reinstall replaces an installed version of name by a new build of the same
// version (lpm build --native --rebuild): the new tree is swapped in for the
// old one. When that version is current, files it adds are linked and links to
// files it no longer has are removed; the result is nil when it is not current
// (nothing to link). If linking fails the old tree is put back.
func (l *Layout) Reinstall(name, version, src string, rootOwned bool) (*LinkResult, error) {
	if err := checkName(name); err != nil {
		return nil, err
	}
	if !ValidVersion(version) {
		return nil, fmt.Errorf("invalid version %q", version)
	}
	if !isDir(src) {
		return nil, fmt.Errorf("%s is not a directory", src)
	}
	dest := filepath.Join(l.Opt, name, version)
	if !isDir(dest) {
		return nil, fmt.Errorf("%s is not installed", dest)
	}
	msg := ""
	if l.Hooks.Snapshot != nil {
		msg = l.Hooks.Snapshot("lpm-rebuild-" + name)
	}
	tmp, err := copyIn(src, dest, rootOwned)
	if err != nil {
		return nil, err
	}
	if err := exchange(tmp, dest); err != nil {
		os.RemoveAll(tmp)
		return nil, fmt.Errorf("replacing %s: %w", dest, err)
	}
	// tmp now holds the old tree
	if cur, _ := os.Readlink(filepath.Join(l.Opt, name, "current")); cur != version {
		return nil, os.RemoveAll(tmp)
	}
	res, err := l.link(name, false)
	if err != nil {
		if exchange(tmp, dest) == nil {
			os.RemoveAll(tmp)
		}
		return nil, err
	}
	res.Removed, err = l.pruneDangling(name)
	res.Snapshot = msg
	if rmErr := os.RemoveAll(tmp); err == nil {
		err = rmErr
	}
	return res, err
}

// pruneDangling removes the recorded links of name that point into its /opt
// directory at files that no longer exist, and drops them from the record, as
// it does recorded links that are gone already.
func (l *Layout) pruneDangling(name string) (int, error) {
	recorded, err := l.Recorded(name)
	if err != nil {
		return 0, err
	}
	pkgDir := filepath.Join(l.Opt, name) + "/"
	set := map[string]bool{}
	n, gone := 0, 0
	var removed []string
	for _, t := range recorded {
		set[t] = true
		fi, err := os.Lstat(t)
		if errors.Is(err, fs.ErrNotExist) {
			// recorded but no longer there (ldconfig removes dangling library links):
			// this runs after link(), which recreated every link the version still has
			delete(set, t)
			gone++
			continue
		}
		if err != nil || fi.Mode()&fs.ModeSymlink == 0 {
			continue
		}
		dest, _ := os.Readlink(t)
		if !strings.HasPrefix(dest, pkgDir) {
			continue
		}
		if _, err := os.Stat(t); errors.Is(err, fs.ErrNotExist) {
			if os.Remove(t) == nil {
				delete(set, t)
				n++
				removed = append(removed, t)
				l.pruneIncludeDirs(t)
			}
		}
	}
	if n == 0 && gone == 0 {
		return 0, nil
	}
	if err := l.writeRecord(name, set); err != nil {
		return n, err
	}
	if n > 0 {
		l.afterChange(removed)
	}
	return n, nil
}

// OldVersions lists the versions of name that Clean(keep) would remove: all
// but the current one and the keep most recently installed others.
func (l *Layout) OldVersions(name string, keep int) ([]string, error) {
	if err := checkName(name); err != nil {
		return nil, err
	}
	dir := filepath.Join(l.Opt, name)
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	cur, _ := os.Readlink(filepath.Join(dir, "current"))
	type v struct {
		name string
		t    int64
	}
	var vs []v
	for _, e := range ents {
		if !e.IsDir() || e.Name() == cur || e.Name() == "current" || strings.Contains(e.Name(), ".lpm-") {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			return nil, err
		}
		vs = append(vs, v{e.Name(), fi.ModTime().UnixNano()})
	}
	sort.Slice(vs, func(i, j int) bool { return vs[i].t > vs[j].t }) // newest first
	var old []string
	for i, x := range vs {
		if i >= keep {
			old = append(old, x.name)
		}
	}
	sort.Strings(old)
	return old, nil
}
