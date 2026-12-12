package sysstore

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Trigger makes files from the files of many packages (the dynamic linker's
// cache from the libraries, the MIME database from each package's MIME
// types…). Those files are no package's: lpm leaves them out of packages
// and runs the trigger after a change to what it reads.
type Trigger struct {
	Name string // shown and given to lpm sys triggers --run
	// Dir: the directory the trigger works in, a pattern ("/usr/lib*/gio/
	// modules": one per directory that matches). Inputs and Outputs are
	// relative to it.
	Dir string
	// Inputs: patterns (path.Match; "**" for anything below) of what it
	// reads; a change to one of them makes it due. None: it is run by hand.
	Inputs []string
	// Outputs: patterns of the files it makes. A path that is an input is
	// not an output (MIME's packages/*.xml).
	Outputs []string
	Tool    string // the program it runs (looked up in PATH)
	Cmd     string // run with sh -c; {dir} is the directory (quoted). "": none
	// Optional: a missing output is not a problem (a cache the software
	// works without).
	Optional bool
	Note     string
}

// ManDBCmd makes man's index. mandb writes only into cache directories that
// are there: those man_db.conf maps a man directory of the system to are
// made first (the book makes none).
const ManDBCmd = `awk '$1 == "MANDB_MAP" { print $2, $3 }' /etc/man_db.conf | ` +
	`while read -r man cache; do [ -d "$man" ] && mkdir -p "$cache"; done; mandb -q`

// Triggers are the triggers lpm knows.
var Triggers = []Trigger{
	{Name: "ldconfig", Dir: "/", Inputs: []string{"usr/lib/*.so*", "usr/lib64/*.so*", "etc/ld.so.conf", "etc/ld.so.conf.d/*"},
		Outputs: []string{"etc/ld.so.cache", "var/cache/ldconfig/aux-cache"}, Tool: "ldconfig", Cmd: "ldconfig",
		Note: "the dynamic linker's cache of the libraries"},
	{Name: "gconv", Dir: "/usr/lib/gconv", Inputs: []string{"gconv-modules", "gconv-modules.d/*"},
		Outputs: []string{"gconv-modules.cache"}, Tool: "iconvconfig", Cmd: "iconvconfig", Optional: true,
		Note: "glibc's cache of its character set converters"},
	{Name: "locales", Dir: "/usr/lib/locale", Outputs: []string{"locale-archive"}, Tool: "localedef",
		Note: "the compiled locales: localedef makes each (localedef --list-archive lists them)"},
	{Name: "glib-schemas", Dir: "/usr/share/glib-2.0/schemas", Inputs: []string{"*.xml", "*.override"},
		Outputs: []string{"gschemas.compiled"}, Tool: "glib-compile-schemas", Cmd: "glib-compile-schemas {dir}",
		Note: "the compiled GSettings schemas"},
	{Name: "glib-schemas-local", Dir: "/usr/local/share/glib-2.0/schemas", Inputs: []string{"*.xml", "*.override"},
		Outputs: []string{"gschemas.compiled"}, Tool: "glib-compile-schemas", Cmd: "glib-compile-schemas {dir}",
		Note: "the compiled GSettings schemas of /opt builds"},
	{Name: "gio-modules", Dir: "/usr/lib*/gio/modules", Inputs: []string{"*.so"},
		Outputs: []string{"giomodule.cache"}, Tool: "gio-querymodules", Cmd: "gio-querymodules {dir}",
		Note: "GIO's cache of its modules"},
	{Name: "pixbuf-loaders", Dir: "/usr/lib*/gdk-pixbuf-2.0/2.10.0", Inputs: []string{"loaders/*.so"},
		Outputs: []string{"loaders.cache"}, Tool: "gdk-pixbuf-query-loaders",
		Cmd:  "GDK_PIXBUF_MODULEDIR={dir}/loaders GDK_PIXBUF_MODULE_FILE={dir}/loaders.cache gdk-pixbuf-query-loaders --update-cache",
		Note: "gdk-pixbuf's cache of its image loaders"},
	{Name: "gtk3-immodules", Dir: "/usr/lib*/gtk-3.0/3.0.0", Inputs: []string{"immodules/*.so"},
		Outputs: []string{"immodules.cache"}, Tool: "gtk-query-immodules-3.0", Cmd: "gtk-query-immodules-3.0 {dir}/immodules/*.so > {dir}/immodules.cache",
		Note: "GTK 3's cache of its input methods"},
	{Name: "gtk2-immodules", Dir: "/usr/lib*/gtk-2.0/2.10.0", Inputs: []string{"immodules/*.so"},
		Outputs: []string{"immodules.cache"}, Tool: "gtk-query-immodules-2.0", Cmd: "gtk-query-immodules-2.0 {dir}/immodules/*.so > {dir}/immodules.cache",
		Note: "GTK 2's cache of its input methods"},
	{Name: "icon-cache", Dir: "/usr/share/icons/*", Inputs: []string{"**"},
		Outputs: []string{"icon-theme.cache"}, Tool: "gtk-update-icon-cache", Cmd: "gtk-update-icon-cache -qtf {dir}", Optional: true,
		Note: "the icon theme's cache (themes work without, slower)"},
	{Name: "icon-cache-local", Dir: "/usr/local/share/icons/*", Inputs: []string{"**"},
		Outputs: []string{"icon-theme.cache"}, Tool: "gtk-update-icon-cache", Cmd: "gtk-update-icon-cache -qtf {dir}", Optional: true,
		Note: "the icon caches of /opt builds"},
	{Name: "mime", Dir: "/usr/share/mime", Inputs: []string{"packages/*"},
		Outputs: []string{"mime.cache", "globs", "globs2", "magic", "aliases", "subclasses", "types", "icons", "generic-icons",
			"XMLnamespaces", "treemagic", "version", "*/*.xml"},
		Tool: "update-mime-database", Cmd: "update-mime-database {dir}",
		Note: "the MIME database, from each package's MIME types"},
	{Name: "desktop-mime", Dir: "/usr/share/applications", Inputs: []string{"*.desktop"},
		Outputs: []string{"mimeinfo.cache"}, Tool: "update-desktop-database", Cmd: "update-desktop-database -q {dir}", Optional: true,
		Note: "which applications open which MIME types"},
	{Name: "fontconfig", Dir: "/", Inputs: []string{"usr/share/fonts/**", "etc/fonts/**"},
		Outputs: []string{"var/cache/fontconfig/*"}, Tool: "fc-cache", Cmd: "fc-cache -s", Optional: true,
		Note: "fontconfig's font caches"},
	{Name: "x-fonts", Dir: "/usr/share/fonts/X11/*", Inputs: []string{"*.pcf.gz", "*.pcf", "*.bdf", "*.bdf.gz", "*.pfa", "*.pfb", "*.ttf", "*.otf"},
		Outputs: []string{"fonts.dir", "fonts.scale"}, Tool: "mkfontdir", Cmd: "mkfontscale {dir} && mkfontdir {dir}",
		Note: "the X server's lists of its core fonts"},
	{Name: "hwdb", Dir: "/", Inputs: []string{"etc/udev/hwdb.d/*.hwdb", "usr/lib/udev/hwdb.d/*.hwdb"},
		Outputs: []string{"etc/udev/hwdb.bin"}, Tool: "udevadm", Cmd: "udevadm hwdb --update",
		Note: "udev's hardware database (device names, keyboard maps, sensor quirks)"},
	{Name: "info-dir", Dir: "/usr/share/info", Inputs: []string{"*.info", "*.info.gz"},
		Outputs: []string{"dir", "dir.old"}, Tool: "install-info",
		Cmd:  `cd {dir} && rm -f dir && for f in *.info *.info.gz; do [ -e "$f" ] && install-info "$f" dir 2>/dev/null; done; true`,
		Note: "the top menu of info"},
	{Name: "man-db", Dir: "/", Inputs: []string{"usr/share/man/**"},
		Outputs: []string{"var/cache/man/**"}, Tool: "mandb", Cmd: ManDBCmd,
		Note: "man's index (apropos, whatis, man -k)"},
	{Name: "dconf", Dir: "/etc/dconf/db", Inputs: []string{"*.d/*", "*.d/locks/*"},
		Outputs: []string{"*"}, Tool: "dconf", Cmd: "dconf update", Optional: true,
		Note: "the compiled dconf databases"},
}

// match reports whether rel (slash separated, relative to the directory)
// matches pattern ("**" matches anything, also below directories).
func match(pattern, rel string) bool {
	if pattern == "**" {
		return true
	}
	if pre, ok := strings.CutSuffix(pattern, "/**"); ok {
		for d := path.Dir(rel); d != "." && d != "/"; d = path.Dir(d) {
			if m, _ := path.Match(pre, d); m {
				return true
			}
		}
		return false
	}
	m, _ := path.Match(pattern, rel)
	return m
}

// split finds the directory of t that p is in (a match of t.Dir) and p
// relative to it.
func (t *Trigger) split(p string) (dir, rel string, ok bool) {
	if t.Dir == "/" {
		return "/", strings.TrimPrefix(p, "/"), true
	}
	n := strings.Count(t.Dir, "/")
	parts := strings.SplitN(p, "/", n+2)
	if len(parts) < n+2 {
		return "", "", false
	}
	dir = strings.Join(parts[:n+1], "/")
	if m, _ := path.Match(t.Dir, dir); !m {
		return "", "", false
	}
	return dir, parts[n+1], true
}

func (t *Trigger) input(rel string) bool {
	for _, i := range t.Inputs {
		if match(i, rel) {
			return true
		}
	}
	return false
}

func (t *Trigger) output(rel string) bool {
	if t.input(rel) && !(len(t.Inputs) == 1 && t.Inputs[0] == "**") {
		return false
	}
	for _, o := range t.Outputs {
		if match(o, rel) {
			return true
		}
	}
	return false
}

// Generated returns the trigger that makes p (a path on the system), nil
// for none.
func Generated(p string) *Trigger {
	for k := range Triggers {
		t := &Triggers[k]
		if _, rel, ok := t.split(p); ok && t.output(rel) {
			return t
		}
	}
	return nil
}

// TriggerRun is a trigger in one of its directories.
type TriggerRun struct {
	*Trigger
	Dir string
}

// Command is the shell command of the run ("" for none).
func (r TriggerRun) Command() string {
	return strings.ReplaceAll(r.Trigger.Cmd, "{dir}", "'"+strings.ReplaceAll(r.Dir, "'", `'\''`)+"'")
}

// Due returns the triggers a change to the paths makes due, each directory
// once, in the order of Triggers.
func Due(changed []string) []TriggerRun {
	var out []TriggerRun
	seen := map[string]bool{}
	for k := range Triggers {
		t := &Triggers[k]
		if t.Cmd == "" {
			continue
		}
		for _, p := range changed {
			dir, rel, ok := t.split(p)
			if !ok || t.output(rel) || !t.input(rel) || seen[t.Name+"\x00"+dir] {
				continue
			}
			seen[t.Name+"\x00"+dir] = true
			out = append(out, TriggerRun{t, dir})
		}
	}
	return out
}

// Trigger states.
const (
	TriggerOK      = "ok"      // its outputs are newer than its inputs
	TriggerStale   = "stale"   // an input is newer than its outputs
	TriggerMissing = "missing" // it has inputs but no output
	TriggerIdle    = "idle"    // nothing to read here (or run by hand, with no output)
)

// TriggerState is a trigger in one directory of the system.
type TriggerState struct {
	TriggerRun
	State   string
	Inputs  int
	Outputs int
	Newest  string    // the newest input
	Made    time.Time // the newest output
	NoTool  bool      // its program is not installed
}

// TriggerStates looks at every trigger in each directory of the system it
// has: how many inputs and outputs, and whether the outputs are older than
// an input.
func (s *Store) TriggerStates(lookPath func(string) (string, error)) []TriggerState {
	var out []TriggerState
	for k := range Triggers {
		t := &Triggers[k]
		dirs, _ := filepath.Glob(filepath.Join(s.Root, t.Dir))
		sort.Strings(dirs)
		for _, d := range dirs {
			if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
				continue
			}
			rel, _ := filepath.Rel(s.Root, d)
			st := TriggerState{TriggerRun: TriggerRun{t, filepath.Join("/", rel)}}
			var newest time.Time
			filepath.WalkDir(d, func(p string, e fs.DirEntry, err error) error {
				if err != nil {
					return nil
				}
				r, _ := filepath.Rel(d, p)
				r = filepath.ToSlash(r)
				if e.IsDir() {
					if t.Dir == "/" && r != "." && !t.below(r) {
						return filepath.SkipDir
					}
					return nil
				}
				fi, err := e.Info()
				if err != nil {
					return nil
				}
				// the modification time: a copy of the system (a restore, a
				// clone to another disk) keeps it, the ctime is the copy's
				at := fi.ModTime()
				switch {
				case t.output(r):
					st.Outputs++
					if at.After(st.Made) {
						st.Made = at
					}
				case t.input(r):
					st.Inputs++
					if at.After(newest) {
						newest, st.Newest = at, filepath.Join(st.Dir, r)
					}
				}
				return nil
			})
			switch {
			case st.Inputs == 0:
				st.State = TriggerIdle
				if st.Outputs > 0 {
					st.State = TriggerOK
				}
			case st.Outputs == 0:
				st.State = TriggerMissing
			case newest.After(st.Made):
				st.State = TriggerStale
			default:
				st.State = TriggerOK
			}
			if t.Tool != "" && lookPath != nil {
				if _, err := lookPath(t.Tool); err != nil {
					st.NoTool = true
				}
			}
			out = append(out, st)
		}
	}
	return out
}

// below reports whether directory rel (of a trigger working in /) can hold
// an input or output: one of their patterns starts with it, or it is below
// a "/**" pattern's directory.
func (t *Trigger) below(rel string) bool {
	for _, p := range append(append([]string{}, t.Inputs...), t.Outputs...) {
		pre := strings.TrimSuffix(p, "/**")
		if strings.HasPrefix(pre+"/", rel+"/") || strings.HasPrefix(rel+"/", pre+"/") {
			return true
		}
		// a pattern with * in a directory: compare as many components
		pp := strings.Split(pre, "/")
		rp := strings.Split(rel, "/")
		if len(rp) <= len(pp) {
			if m, _ := path.Match(strings.Join(pp[:len(rp)], "/"), rel); m {
				return true
			}
		}
	}
	return false
}
