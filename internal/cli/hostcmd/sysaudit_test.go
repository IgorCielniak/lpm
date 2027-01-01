package hostcmd

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/IgorCielniak/lpm/internal/recipe"
	"github.com/IgorCielniak/lpm/internal/sysstore"
)

func TestConfigureArgs(t *testing.T) {
	steps := "sed -i 's/x/y/' f\nmkdir build && cd build\n../configure --prefix=/usr  \\\n   LD=ld --with-x='a b' \\\n   \"--opt=$PREFIX/q\" # comment\nmake\n"
	cmd, args, ok := configureArgs(steps)
	if !ok || cmd != "../configure" || !slices.Equal(args, []string{"--prefix=/usr", "LD=ld", "--with-x=a b", "--opt=$PREFIX/q"}) {
		t.Errorf("configureArgs = %q %q %v", cmd, args, ok)
	}
	_, args, _ = configureArgs("./configure --prefix=/usr && make")
	if !slices.Equal(args, []string{"--prefix=/usr"}) {
		t.Errorf("stops at &&: %q", args)
	}
	if _, _, ok := configureArgs("meson setup build\nninja\n"); ok {
		t.Error("meson counted as configure")
	}
	if got := perlPairs([]string{"-des", "-D", "prefix=/usr", "-Dman1dir=/x", "-U", "x"}); !slices.Equal(got, []string{"-des", "-Dprefix=/usr", "-Dman1dir=/x", "-Ux"}) {
		t.Errorf("perlPairs = %q", got)
	}
}

func TestAuditConfigure(t *testing.T) {
	pkg := &sysstore.Package{Name: "perl", Version: "5.44.0"}
	steps := "sh Configure -des -D prefix=/usr -D usethreads -D pager=\"/usr/bin/less -isR\"\nmake\n"
	in := auditInput{pkg: pkg, rec: &recipe.Recipe{Version: "5.44.0"}, steps: steps,
		recorded: func(string) []string { return []string{"-des", "-D", "prefix=/usr", "-D", "useshrplib"} }}
	got := auditConfigure(in)
	if len(got) != 2 || !strings.Contains(got[0].Text, "configured with -Duseshrplib, the recipe without") ||
		!strings.Contains(got[1].Text, "the recipe configures with -Dusethreads -Dpager=/usr/bin/less -isR, the installed one was not") {
		t.Errorf("auditConfigure = %+v", got)
	}
	in.recorded = func(string) []string {
		return []string{"-des", "-Dprefix=/usr", "-Dusethreads", "-Dpager=/usr/bin/less -isR"}
	}
	if got := auditConfigure(in); len(got) != 0 {
		t.Errorf("the same configure: %+v", got)
	}
	in.recorded = func(string) []string { return nil } // software that records nothing
	if got := auditConfigure(in); len(got) != 0 {
		t.Errorf("nothing recorded: %+v", got)
	}
}

func TestAuditFiles(t *testing.T) {
	root := t.TempDir()
	w := func(p, s string) {
		os.MkdirAll(filepath.Join(root, filepath.Dir(p)), 0o755)
		os.WriteFile(filepath.Join(root, p), []byte(s), 0o644)
	}
	w("/usr/lib/libudev.so.1.6.4", "")
	w("/usr/lib/libudev.la", "old_library='libudev.a'\nlibdir='/usr/lib'\n")
	w("/usr/lib/libz.so.1.3", "")
	w("/usr/lib/libz.a", "")
	w("/usr/lib/libq.so.2", "")
	w("/usr/lib/libq.la", "old_library=''\n")
	w("/usr/lib64/libh.so.0", "")
	w("/usr/lib64/pkgconfig/h.pc", "prefix=/usr\nlibdir=${prefix}/lib64\n")
	w("/usr/share/doc/pcre2-10.49/README", "")
	w("/usr/bin/vi", "")
	ent := func(ps ...string) []sysstore.Entry {
		var out []sysstore.Entry
		for _, p := range ps {
			out = append(out, sysstore.Entry{Path: p, Type: "f"})
		}
		return out
	}
	// static libraries the system has, the recipe disables (the .la or the .a shows it)
	pkg := &sysstore.Package{Name: "x", Version: "1", Entries: ent("/usr/lib/libudev.so.1.6.4", "/usr/lib/libz.so.1.3", "/usr/lib/libq.so.2")}
	got := auditStatic(root, pkg, "./configure --prefix=/usr --disable-static\n")
	if len(got) != 1 || got[0].Text != "the system has /usr/lib/libudev.a, /usr/lib/libz.a (static); the recipe disables static libraries" {
		t.Errorf("auditStatic = %+v", got)
	}
	if got := auditStatic(root, pkg, "./configure --prefix=/usr\n"); len(got) != 0 {
		t.Errorf("static libraries the recipe does not disable: %+v", got)
	}
	if got := auditStatic(root, pkg, "./configure --disable-static\nrm -f /usr/lib/libudev.a /usr/lib/libz.a\n"); len(got) != 0 {
		t.Errorf("libraries the steps handle by name: %+v", got)
	}
	// /usr/lib64
	pkg = &sysstore.Package{Name: "h", Version: "1", Entries: ent("/usr/lib64/libh.so.0", "/usr/lib64/pkgconfig/h.pc")}
	if got := auditLibDirs(root, pkg, "meson setup build\n"); len(got) != 1 || !got[0].Note || !strings.Contains(got[0].Text, "/usr/lib64") {
		t.Errorf("auditLibDirs = %+v", got)
	}
	if got := auditLibDirs(root, pkg, "meson setup --libdir=lib64 build\n"); len(got) != 0 {
		t.Errorf("a recipe that names lib64: %+v", got)
	}
	// doc directories
	pkg = &sysstore.Package{Name: "pcre2", Version: "10.49"}
	if got := auditDocDirs(root, pkg, "./configure --docdir=/usr/share/doc/pcre2-10.47\n"); len(got) != 1 || !strings.Contains(got[0].Text, "pcre2-10.47; the installed one is pcre2-10.49") {
		t.Errorf("auditDocDirs = %+v", got)
	}
	if got := auditDocDirs(root, pkg, "./configure --docdir=/usr/share/doc/pcre2-10.49\n"); len(got) != 0 {
		t.Errorf("the right doc directory: %+v", got)
	}
	// /etc without --sysconfdir
	pkg = &sysstore.Package{Name: "c", Version: "1", Entries: append(ent("/etc/c.conf", "/usr/bin/c"), sysstore.Entry{Path: "/var/lib/c", Type: "d"})}
	got = auditConfDirs(pkg, "./configure --prefix=/usr\nmake\n")
	if len(got) != 1 || !got[0].Note || !strings.Contains(got[0].Text, "/etc/c.conf; configure without --sysconfdir puts it in /usr/etc") {
		t.Errorf("auditConfDirs = %+v", got)
	}
	if got := auditConfDirs(pkg, "./configure --prefix=/usr --sysconfdir=/etc\n"); len(got) != 0 {
		t.Errorf("with --sysconfdir: %+v", got)
	}
	// paths the install steps make
	install := "make install\nln -sv vim /usr/bin/vi\nln -sfv libx.so /usr/lib/lib${l}.so\nrm -fv /usr/lib/libgone.a\n" +
		"install -v -dm755 \\\n  /usr/share/doc/vim-9.2\ncat > /etc/pip.conf << EOF\n"
	if got := auditInstallPaths(root, install); !slices.Equal(got, []string{"/usr/share/doc/vim-9.2", "/etc/pip.conf"}) {
		t.Errorf("auditInstallPaths = %q", got)
	}
}
