package sysstore

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func runs(rs []TriggerRun) string {
	var out []string
	for _, r := range rs {
		out = append(out, r.Name+"@"+r.Dir)
	}
	return strings.Join(out, " ")
}

// TestGeneratedAndDue: which files triggers make (no package's), and which
// triggers a change makes due, each directory once; what a trigger makes
// does not make it due, what it reads in the same directory does (MIME's
// packages/*.xml against its */*.xml).
func TestGeneratedAndDue(t *testing.T) {
	gen := map[string]string{
		"/etc/ld.so.cache":                                   "ldconfig",
		"/usr/share/mime/mime.cache":                         "mime",
		"/usr/share/mime/application/pdf.xml":                "mime",
		"/usr/share/mime/packages/freedesktop.org.xml":       "",
		"/usr/share/icons/hicolor/icon-theme.cache":          "icon-cache",
		"/usr/share/icons/hicolor/index.theme":               "",
		"/usr/share/icons/hicolor/48x48/apps/x.png":          "",
		"/usr/lib64/gio/modules/giomodule.cache":             "gio-modules",
		"/usr/lib/gio/modules/giomodule.cache":               "gio-modules",
		"/usr/lib/gio/modules/libgiognutls.so":               "",
		"/var/cache/fontconfig/abc-le64.cache-10":            "fontconfig",
		"/var/cache/man/index.db":                            "man-db",
		"/var/cache/man/cat1/ls.1.gz":                        "man-db",
		"/usr/share/info/dir":                                "info-dir",
		"/usr/share/info/as.info":                            "",
		"/usr/lib/libc.so.6":                                 "",
		"/usr/share/glib-2.0/schemas/gschemas.compiled":      "glib-schemas",
		"/usr/share/glib-2.0/schemas/org.gtk.x.gschema.xml":  "",
		"/usr/local/share/icons/Adwaita/icon-theme.cache":    "icon-cache-local",
		"/usr/lib64/gtk-3.0/3.0.0/immodules.cache":           "gtk3-immodules",
		"/etc/udev/hwdb.bin":                                 "hwdb",
		"/usr/share/fonts/X11/misc/fonts.dir":                "x-fonts",
		"/usr/lib64/gdk-pixbuf-2.0/2.10.0/loaders.cache":     "pixbuf-loaders",
		"/usr/lib64/gdk-pixbuf-2.0/2.10.0/loaders/libpng.so": "",
	}
	for p, want := range gen {
		got := ""
		if tr := Generated(p); tr != nil {
			got = tr.Name
		}
		if got != want {
			t.Errorf("Generated(%s) = %q, want %q", p, got, want)
		}
	}
	due := runs(Due([]string{"/usr/lib/libz.so.1.3", "/usr/lib/libz.so.1", "/usr/lib/python3.14/x.so",
		"/usr/share/mime/packages/x.xml", "/usr/share/mime/mime.cache", "/usr/share/icons/hicolor/48x48/apps/x.png",
		"/usr/share/icons/Adwaita/icon-theme.cache", "/usr/lib64/gio/modules/libx.so", "/usr/share/man/man1/x.1",
		"/usr/share/fonts/dejavu/DejaVuSans.ttf", "/usr/bin/x", "/usr/lib/udev/hwdb.d/60-x.hwdb"}))
	want := "ldconfig@/ gio-modules@/usr/lib64/gio/modules icon-cache@/usr/share/icons/hicolor mime@/usr/share/mime fontconfig@/ hwdb@/ man-db@/"
	if due != want {
		t.Errorf("due:\n %s\nwant\n %s", due, want)
	}
	if d := runs(Due([]string{"/usr/lib/python3.14/x.so", "/usr/share/mime/text/plain.xml", "/usr/bin/x"})); d != "" {
		t.Errorf("due for no input: %s", d)
	}
	r := Due([]string{"/usr/share/icons/it's/x.png"})
	if len(r) != 1 || r[0].Command() != `gtk-update-icon-cache -qtf '/usr/share/icons/it'\''s'` {
		t.Errorf("command: %+v", r)
	}
}

// TestTriggerStates: in each directory a trigger has, whether what it made
// is older than what it reads (stale), not there (missing), current, or
// it has nothing to read.
func TestTriggerStates(t *testing.T) {
	s := newRoot(t)
	old := time.Now().Add(-time.Hour)
	put := func(p string, at time.Time) {
		full := s.real(p)
		os.MkdirAll(filepath.Dir(full), 0o755)
		os.WriteFile(full, []byte(p), 0o644)
		os.Chtimes(full, at, at)
	}
	put("/usr/lib/libz.so.1", old)
	put("/etc/ld.so.cache", time.Now()) // current
	put("/usr/share/glib-2.0/schemas/a.gschema.xml", time.Now())
	put("/usr/share/glib-2.0/schemas/gschemas.compiled", old) // stale
	put("/usr/share/mime/packages/freedesktop.org.xml", old)  // missing
	put("/usr/share/icons/hicolor/index.theme", old)          // missing, optional
	os.MkdirAll(s.real("/usr/share/icons/empty"), 0o755)      // nothing to read
	put("/usr/lib/locale/locale-archive", old)                // made by hand

	got := map[string]string{}
	for _, st := range s.TriggerStates(func(string) (string, error) { return "", nil }) {
		got[st.Name+"@"+st.Dir] = st.State
	}
	want := map[string]string{
		"ldconfig@/": TriggerOK,
		"glib-schemas@/usr/share/glib-2.0/schemas": TriggerStale,
		"mime@/usr/share/mime":                     TriggerMissing,
		"icon-cache@/usr/share/icons/hicolor":      TriggerMissing,
		"icon-cache@/usr/share/icons/empty":        TriggerIdle,
		"locales@/usr/lib/locale":                  TriggerOK,
		"fontconfig@/":                             TriggerIdle,
		"man-db@/":                                 TriggerIdle,
		"hwdb@/":                                   TriggerIdle,
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s: %q, want %q", k, got[k], w)
		}
	}
	if _, ok := got["gio-modules@/usr/lib/gio/modules"]; ok {
		t.Error("a directory the system does not have was looked at")
	}
	put("/usr/lib/libnew.so.1", time.Now().Add(time.Minute))
	for _, st := range s.TriggerStates(nil) {
		if st.Name == "ldconfig" && (st.State != TriggerStale || st.Newest != "/usr/lib/libnew.so.1") {
			t.Errorf("a newer library: %+v", st)
		}
	}
}

// TestGeneratedLeftOut: what a build makes that a trigger makes from every
// package (the MIME database, an icon cache) is no package's: left out of
// the install and of adoption, and not unowned.
func TestGeneratedLeftOut(t *testing.T) {
	s := newRoot(t)
	os.MkdirAll(s.real("/usr/share/mime"), 0o755) // a system directory
	p, _ := install(t, s, "shared-mime-info", "2.4", map[string]string{"usr/share/mime/packages/freedesktop.org.xml": "x",
		"usr/share/mime/mime.cache": "made", "usr/share/mime/text/plain.xml": "made", "usr/bin/update-mime-database": "b"}, PlanOptions{})
	if strings.Join(p.Generated, " ") != "/usr/share/mime/mime.cache /usr/share/mime/text/plain.xml" {
		t.Errorf("generated: %v", p.Generated)
	}
	m, _ := s.Load("shared-mime-info")
	for _, e := range m.Entries {
		if strings.Contains(e.Path, "mime.cache") || strings.Contains(e.Path, "plain.xml") {
			t.Errorf("the manifest has %s", e.Path)
		}
	}
	if _, err := os.Lstat(s.real("/usr/share/mime/mime.cache")); err == nil {
		t.Error("the build's copy of a generated file was installed")
	}
	os.MkdirAll(s.real("/usr/share/icons/hicolor"), 0o755)
	os.WriteFile(s.real("/usr/share/icons/hicolor/icon-theme.cache"), []byte("c"), 0o644)
	os.WriteFile(s.real("/usr/share/icons/hicolor/index.theme"), []byte("i"), 0o644)
	rep, _, err := s.AdoptList(&Package{Name: "hicolor-icon-theme", Version: "0.18", Source: SourceArchive},
		[]string{"/usr/share/icons/hicolor/index.theme", "/usr/share/icons/hicolor/icon-theme.cache"})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Recorded != 1 || strings.Join(rep.Generated, " ") != "/usr/share/icons/hicolor/icon-theme.cache" {
		t.Errorf("adopt: %+v", rep)
	}
	u, err := s.Unowned([]string{"/usr", "/etc"})
	if err != nil {
		t.Fatal(err)
	}
	if len(u) != 0 {
		t.Errorf("unowned: %v", u)
	}
	if o, err := s.Owner("/usr/share/icons/hicolor/icon-theme.cache"); err != nil || !strings.Contains(o, "trigger icon-cache") {
		t.Errorf("owner: %q %v", o, err)
	}
}

// TestManDBCmd: man's index is made into the cache directories man_db.conf
// maps the system's man directories to, made first (only those).
func TestManDBCmd(t *testing.T) {
	d := t.TempDir()
	conf := filepath.Join(d, "man_db.conf")
	os.MkdirAll(filepath.Join(d, "share/man"), 0o755)
	os.WriteFile(conf, []byte("# x\nMANDB_MAP\t"+d+"/share/man\t\t"+d+"/cache/man\nMANDB_MAP\t"+d+"/nosuch/man\t"+d+"/cache/man/nosuch\nMANPATH_MAP /bin /usr/share/man\n"), 0o644)
	cmd := strings.ReplaceAll(ManDBCmd, "/etc/man_db.conf", conf)
	cmd = strings.ReplaceAll(cmd, "mandb -q", "echo ran > "+d+"/ran")
	if out, err := exec.Command("sh", "-c", cmd).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if fi, err := os.Stat(filepath.Join(d, "cache/man")); err != nil || !fi.IsDir() {
		t.Error("the cache directory of an existing man directory was not made")
	}
	if _, err := os.Stat(filepath.Join(d, "cache/man/nosuch")); err == nil {
		t.Error("a cache directory for a man directory the system does not have")
	}
	if _, err := os.Stat(filepath.Join(d, "ran")); err != nil {
		t.Error("mandb did not run")
	}
}
