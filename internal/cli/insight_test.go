package cli

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/IgorCielniak/getod/internal/config"
	"github.com/IgorCielniak/getod/internal/pkg"
	"github.com/IgorCielniak/getod/internal/store"
	"github.com/IgorCielniak/getod/internal/ui"
	"github.com/IgorCielniak/getod/internal/version"
)

// mkPkg builds a package from "name version; deps; provides".
func mkPkg(spec string) *pkg.Package {
	parts := strings.Split(spec, ";")
	nv := strings.Fields(parts[0])
	p := &pkg.Package{Name: nv[0], Version: nv[1]}
	if len(parts) > 1 {
		p.Depends = pkg.ParseDepList(parts[1])
	}
	if len(parts) > 2 {
		p.Provides = pkg.ParseAtomList(parts[2])
	}
	return p
}

func mkIndex(specs ...string) *pkg.Index {
	ix := &pkg.Index{Backend: "deb"}
	for _, s := range specs {
		ix.Packages = append(ix.Packages, mkPkg(s))
	}
	ix.Build()
	return ix
}

func noColor(t *testing.T) {
	old := ui.Color
	ui.Color = false
	t.Cleanup(func() { ui.Color = old })
}

func TestDepListAndTree(t *testing.T) {
	noColor(t)
	ix := mkIndex(
		"app 1;libc (>= 2), mta | sendmail, ghost, libz",
		"libc 1",
		"libc 2",
		"exim 4;libc;mta",
		"libz 1;libc",
	)
	app := ix.Newest("app")
	var b bytes.Buffer
	printDepList(&b, ix, version.Dpkg{}, app, 1)
	want := "  libc 2  libc>=2\n  exim 4  mta | sendmail\n  ghost (not found)\n  libz 1\n"
	if b.String() != want {
		t.Errorf("flat list:\n%s\nwant:\n%s", b.String(), want)
	}
	b.Reset()
	printDepTree(&b, ix, version.Dpkg{}, app, 0)
	want = `├── libc 2  libc>=2
├── exim 4  mta | sendmail
│   └── libc 2
├── ghost (not found)
└── libz 1
    └── libc 2
`
	if b.String() != want {
		t.Errorf("tree:\n%s\nwant:\n%s", b.String(), want)
	}
	// already expanded nodes with dependencies are marked, depth is honoured
	ix = mkIndex("top 1;a, b", "a 1;c", "b 1;a", "c 1")
	b.Reset()
	printDepTree(&b, ix, version.Dpkg{}, ix.Newest("top"), 0)
	if !strings.Contains(b.String(), "└── a 1 (*)") {
		t.Errorf("seen marker missing:\n%s", b.String())
	}
	b.Reset()
	printDepTree(&b, ix, version.Dpkg{}, ix.Newest("top"), 1)
	if b.String() != "├── a 1 …\n└── b 1 …\n" {
		t.Errorf("depth 1 tree:\n%s", b.String())
	}
	b.Reset()
	printDepList(&b, ix, version.Dpkg{}, ix.Newest("top"), 0)
	if b.String() != "  a 1\n  b 1\n  c 1\n" {
		t.Errorf("closure list:\n%s", b.String())
	}
}

func TestRdepsInIndex(t *testing.T) {
	ix := mkIndex(
		"lib 2;;so:libx.so.1",
		"old 1;lib (<< 2)",
		"new 1;lib (>= 2)",
		"new 2;lib (>= 2)",
		"viaso 1;so:libx.so.1",
		"alt 1;other | lib",
		"none 1;zzz",
	)
	var got []string
	for _, p := range RdepsInIndex(ix, version.Dpkg{}, ix.Newest("lib")) {
		got = append(got, p.Name+"="+p.Version)
	}
	if s := strings.Join(got, " "); s != "alt=1 new=2 viaso=1" {
		t.Errorf("rdeps = %s", s)
	}
	// an unknown (virtual) name matches by name only
	if l := RdepsInIndex(ix, version.Dpkg{}, &pkg.Package{Name: "zzz"}); len(l) != 1 || l[0].Name != "none" {
		t.Errorf("virtual rdeps = %v", l)
	}
}

func TestDiffStates(t *testing.T) {
	inst := func(specs ...string) map[string]*store.Installed {
		m := map[string]*store.Installed{}
		for _, s := range specs {
			p := mkPkg(s)
			m[p.Name] = &store.Installed{Pkg: p}
		}
		return m
	}
	a := inst("keep 1", "gone 1", "up 1")
	b := inst("keep 1", "up 2", "new 1")
	added, removed, changed := diffStates(a, b)
	if fmt.Sprint(added) != "[{new  1}]" || fmt.Sprint(removed) != "[{gone 1 }]" || fmt.Sprint(changed) != "[{up 1 2}]" {
		t.Errorf("diff: %v %v %v", added, removed, changed)
	}
}

func TestWriteDot(t *testing.T) {
	st := &store.Store{Src: &config.Source{Name: "t"}, Scheme: version.Dpkg{}, State: &store.State{Packages: map[string]*store.Installed{}}}
	for _, s := range []string{`app 1;lib`, `lib 1`, `x"y 1`} {
		p := mkPkg(s)
		st.State.Packages[p.Name] = &store.Installed{Pkg: p, Explicit: p.Name == "app"}
	}
	var b bytes.Buffer
	n, e := writeDot(&b, st, "app")
	out := b.String()
	if n != 2 || e != 1 || !strings.HasPrefix(out, `digraph "t:app" {`) || !strings.Contains(out, `"app" -> "lib";`) ||
		!strings.Contains(out, `"app" [label="app\n1", style=`) || strings.Contains(out, `x\"y`) {
		t.Errorf("dot for app:\n%s", out)
	}
	b.Reset()
	if n, _ := writeDot(&b, st, ""); n != 3 || !strings.Contains(b.String(), `"x\"y" [label="x\"y\n1"];`) {
		t.Errorf("dot for store:\n%s", b.String())
	}
}

func TestSplitManFile(t *testing.T) {
	cases := map[string]string{
		"jq.1.gz": "jq 1", "tree.1": "tree 1", "python3.12.1.xz": "python3.12 1", "git-log.1.bz2": "git-log 1",
		"open.3p.gz": "open 3p", "tclsh.n": "tclsh n", "README": "", "foo.gz": "", "foo.txt": "",
	}
	for in, want := range cases {
		n, s, ok := splitManFile(in)
		got := ""
		if ok {
			got = n + " " + s
		}
		if got != want {
			t.Errorf("splitManFile(%q) = %q want %q", in, got, want)
		}
	}
	if manSection("jq.1.gz", "jq") != "1" || manSection("jq-doc.1.gz", "jq") != "" || manTitle("a.b.8") != "a.b(8)" {
		t.Error("manSection/manTitle")
	}
}

func writeGz(t *testing.T, path, text string) {
	t.Helper()
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	z.Write([]byte(text))
	z.Close()
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestManPages(t *testing.T) {
	root := t.TempDir()
	man := filepath.Join(root, "usr/share/man")
	writeGz(t, filepath.Join(man, "man1/tool.1.gz"), ".TH TOOL 1\nreal page\n")
	writeGz(t, filepath.Join(man, "man8/tool.8.gz"), ".TH TOOL 8\nadmin page\n")
	writeGz(t, filepath.Join(man, "man3/tool.3.gz"), ".TH TOOL 3\n")
	writeGz(t, filepath.Join(man, "man1/alias.1.gz"), ".so man1/tool.1\n")
	os.WriteFile(filepath.Join(man, "man1/plain.1"), []byte(".TH PLAIN 1\n"), 0o644)
	os.Symlink("/usr/share/man/man1/tool.1.gz", filepath.Join(man, "man1/abslink.1.gz"))
	os.Symlink("../../../../../etc/passwd", filepath.Join(man, "man1/escape.1"))
	os.WriteFile(filepath.Join(man, "man1/tool-extra.1"), nil, 0o644)

	if got := fmt.Sprint(findManPages(root, "tool", "")); got != "[usr/share/man/man1/tool.1.gz usr/share/man/man8/tool.8.gz usr/share/man/man3/tool.3.gz]" {
		t.Errorf("findManPages = %s", got)
	}
	if got := fmt.Sprint(findManPages(root, "tool", "8")); got != "[usr/share/man/man8/tool.8.gz]" {
		t.Errorf("findManPages section 8 = %s", got)
	}
	if got := findManPages(root, "too*", ""); len(got) != 0 {
		t.Errorf("glob characters must be literal: %v", got)
	}
	for _, c := range []struct{ rel, want string }{
		{"usr/share/man/man1/tool.1.gz", "real page"},
		{"usr/share/man/man1/alias.1.gz", "real page"},   // .so include of a compressed page
		{"usr/share/man/man1/abslink.1.gz", "real page"}, // absolute link inside the store
		{"usr/share/man/man1/plain.1", ".TH PLAIN"},
	} {
		b, err := readManPage(root, c.rel)
		if err != nil || !strings.Contains(string(b), c.want) {
			t.Errorf("readManPage(%s) = %q, %v", c.rel, b, err)
		}
	}
	if _, err := readManPage(root, "usr/share/man/man1/escape.1"); err == nil {
		t.Error("a link out of the store must not be followed")
	}

	inst := &store.Installed{Files: []string{"usr/bin/tool", "usr/share/man/man8/tool.8.gz", "usr/share/man/man1/tool.1.gz",
		"usr/share/man/de/man1/tool.1.gz", "usr/share/doc/tool/README"}}
	if got := fmt.Sprint(packageManPages(inst, "")); got != "[usr/share/man/man1/tool.1.gz usr/share/man/man8/tool.8.gz]" {
		t.Errorf("packageManPages = %s", got)
	}
}

func TestDiskUsage(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a"), bytes.Repeat([]byte("x"), 10000), 0o644)
	os.Link(filepath.Join(dir, "a"), filepath.Join(dir, "hard"))
	os.Symlink("/", filepath.Join(dir, "root-link")) // must not be followed
	sizes := map[string]int64{}
	total := diskUsage(dir, func(rel string, n int64) { sizes[rel] = n })
	if sizes["a"] < 10000 || sizes["hard"] != 0 || total > 1<<20 {
		t.Errorf("usage %d: %v", total, sizes)
	}
}

func TestHumanAge(t *testing.T) {
	for d, want := range map[time.Duration]string{
		time.Second: "just now", 5 * time.Minute: "5m ago", 3 * time.Hour: "3h ago", 72 * time.Hour: "3d ago",
	} {
		if got := humanAge(d); got != want {
			t.Errorf("humanAge(%v) = %q want %q", d, got, want)
		}
	}
}
