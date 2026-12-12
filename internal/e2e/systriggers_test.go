package e2e

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestSysTriggers: lpm sys triggers shows, for each trigger in each
// directory of the system it has, whether what it makes is current; exits
// 1 when one is stale or not made (an optional one only shown); -n --run
// shows the commands of those without running them; a named one runs
// whatever its state. What a trigger makes is no package's: lpm sys owner
// names the trigger, lpm sys unowned leaves it out.
func TestSysTriggers(t *testing.T) {
	s := newSysEnv(t)
	old := time.Now().Add(-time.Hour)
	put := func(p string, at time.Time) {
		full := filepath.Join(s.root, p)
		os.MkdirAll(filepath.Dir(full), 0o755)
		os.WriteFile(full, []byte(p), 0o644)
		os.Chtimes(full, at, at)
	}
	put("usr/lib/libz.so.1", old)
	put("etc/ld.so.cache", time.Now())
	put("usr/share/glib-2.0/schemas/a.gschema.xml", time.Now())
	put("usr/share/glib-2.0/schemas/gschemas.compiled", old)
	put("usr/share/icons/hicolor/index.theme", old)

	out, err := s.try("sys", "triggers")
	if err == nil {
		t.Errorf("a stale trigger: exit 0\n%s", out)
	}
	mustContain(t, out, "ldconfig")
	mustContain(t, out, "glib-schemas       /usr/share/glib-2.0/schemas          stale    older than /usr/share/glib-2.0/schemas/a.gschema.xml")
	mustContain(t, out, "icon-cache         /usr/share/icons/hicolor             missing  not made, 1 input to make it from (optional)")
	mustContain(t, out, "1 trigger stale or not made")
	mustLack(t, out, "man-db") // nothing to read: -v only
	mustContain(t, s.run("sys", "triggers", "-v", "ldconfig"), "the dynamic linker's cache of the libraries: ldconfig")

	roots := []string{s.Root, s.root}
	dry := s.dryCheck("sys triggers", roots, "sys", "triggers", "--run")
	mustContain(t, dry, "would run glib-schemas: glib-compile-schemas '/usr/share/glib-2.0/schemas'")
	mustLack(t, dry, "would run ldconfig")
	dry = s.dryCheck("sys triggers", roots, "sys", "triggers", "--run", "ldconfig")
	mustContain(t, dry, "would run ldconfig: ldconfig")
	mustLack(t, dry, "glib-schemas")
	if out, err := s.try("sys", "triggers", "--run", "glib-schemas"); err == nil {
		t.Errorf("triggers ran on a root that is not /:\n%s", out)
	} else {
		mustContain(t, out, "triggers run on the host's root only")
	}
	if out, err := s.try("sys", "triggers", "nosuch"); err == nil {
		t.Errorf("an unknown trigger:\n%s", out)
	}

	mustContain(t, s.run("sys", "owner", "/etc/ld.so.cache"), "made by the trigger ldconfig (lpm sys triggers)")
	u, _ := s.try("sys", "unowned", "/usr", "/etc")
	mustLack(t, u, "gschemas.compiled")
	mustLack(t, u, "ld.so.cache")
	mustContain(t, u, "/usr/share/glib-2.0/schemas/a.gschema.xml")
}
