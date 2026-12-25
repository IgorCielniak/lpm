package export

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/db"
)

func TestRewriteDesktop(t *testing.T) {
	in := "[Desktop Entry]\nName=Foot\nExec=foot --server\nTryExec=foot\nDBusActivatable=true\n"
	out := rewriteDesktop(in, "/opt/my apps/lpm", "alpine")
	if !strings.Contains(out, `Exec="/opt/my apps/lpm" __exec alpine foot --server`) {
		t.Errorf("exec not rewritten/quoted:\n%s", out)
	}
	if strings.Contains(out, "TryExec") || !strings.Contains(out, "Name=Foot (alpine)") || !strings.Contains(out, "DBusActivatable=false") {
		t.Errorf("bad rewrite:\n%s", out)
	}
}

func TestCommands(t *testing.T) {
	got := Commands([]string{"usr/bin/jq", "usr/bin/sub/x", "usr/sbin/tool", "usr/lib/libjq.so", "bin/jq"})
	if strings.Join(got, ",") != "jq,tool" {
		t.Fatalf("%v", got)
	}
}

func TestShimScript(t *testing.T) {
	s := ShimScript("/a b/lpm", "arch", "jq", "it's")
	if !strings.Contains(s, `exec '/a b/lpm' __exec 'arch' 'it'\''s' "$@"`) {
		t.Fatalf("%s", s)
	}
}

func TestHostCommandNotShadowed(t *testing.T) {
	host := t.TempDir()
	bin := t.TempDir()
	os.WriteFile(filepath.Join(host, "ls"), []byte("#!/bin/sh\n"), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+host)
	g := &db.Global{Shims: map[string]*db.Shim{}}
	p := config.Paths{Bin: bin}
	res := Shims(g, p, "shim", "arch", "coreutils", []string{"ls", "uniquecmd"}, false)
	if len(res.Created) != 1 || res.Created[0] != "uniquecmd" || res.Skipped["ls"] == "" {
		t.Fatalf("created %v skipped %v", res.Created, res.Skipped)
	}
	res = Shims(g, p, "shim", "arch", "coreutils", []string{"ls"}, true)
	if len(res.Created) != 1 {
		t.Fatalf("force should shadow: %v", res.Skipped)
	}
	if hostCommand("ls", bin) != filepath.Join(host, "ls") {
		t.Fatal("hostCommand")
	}
}

func TestExportModes(t *testing.T) {
	bin := t.TempDir()
	cfgDir := t.TempDir()
	t.Setenv("PATH", bin)
	g := &db.Global{Shims: map[string]*db.Shim{}}
	p := config.Paths{Bin: bin, Config: cfgDir}

	res := Shims(g, p, "symlink", "arch", "jq", []string{"jq"}, false)
	if len(res.Created) != 1 {
		t.Fatalf("symlink: %v", res.Skipped)
	}
	if tgt, err := os.Readlink(filepath.Join(bin, "jq")); err != nil || tgt != Exe() {
		t.Fatalf("symlink target %q %v", tgt, err)
	}

	// program export points straight at the binary
	prog := filepath.Join(t.TempDir(), "fzf")
	os.WriteFile(prog, []byte("#!/bin/sh\n"), 0o755)
	ProgramShims(g, p, "symlink", "github:junegunn/fzf", map[string]string{"fzf": prog}, false)
	if tgt, _ := os.Readlink(filepath.Join(bin, "fzf")); tgt != prog {
		t.Fatalf("program symlink -> %q", tgt)
	}

	// switch everything to aliases: links disappear, aliases file lists both
	if n := SetMode(g, p, "alias"); n != 2 {
		t.Fatalf("SetMode changed %d", n)
	}
	if _, err := os.Lstat(filepath.Join(bin, "jq")); err == nil {
		t.Fatal("symlink left behind after switching to alias mode")
	}
	sh, fish := AliasFiles(p)
	b, _ := os.ReadFile(sh)
	if !strings.Contains(string(b), "alias jq=") || !strings.Contains(string(b), "alias fzf=") || !strings.Contains(string(b), prog) {
		t.Fatalf("aliases.sh:\n%s", b)
	}
	if fb, _ := os.ReadFile(fish); !strings.Contains(string(fb), "alias jq ") {
		t.Fatalf("aliases.fish:\n%s", fb)
	}
	// back to shims
	SetMode(g, p, "shim")
	if !IsShim(filepath.Join(bin, "jq")) {
		t.Fatal("shim not recreated")
	}
	RemoveShims(g, p, "program", "")
	if _, err := os.Lstat(filepath.Join(bin, "fzf")); err == nil {
		t.Fatal("program export not removed")
	}
}

func TestEnsureShellRC(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	os.WriteFile(filepath.Join(home, ".bashrc"), []byte("export X=1"), 0o644)
	p := config.Paths{Config: t.TempDir()}
	ch, err := EnsureShellRC(p)
	if err != nil || len(ch) != 1 {
		t.Fatalf("%v %v", ch, err)
	}
	ch, _ = EnsureShellRC(p) // idempotent
	if len(ch) != 0 {
		t.Fatalf("second run changed %v", ch)
	}
	b, _ := os.ReadFile(filepath.Join(home, ".bashrc"))
	if !strings.HasPrefix(string(b), "export X=1\n[ -f ") {
		t.Fatalf("bashrc:\n%s", b)
	}
	if _, err := os.Stat(filepath.Join(home, ".zshrc")); err == nil {
		t.Fatal("must not create rc files that did not exist")
	}
}

// TestRewriteDesktopTerminal: where the launcher ignores Terminal=true
// (Sailfish's home screen), such an entry runs in the terminal launcher
// (fingerterm -e "command", no file arguments); elsewhere it stays as it is.
func TestRewriteDesktopTerminal(t *testing.T) {
	entry := "[Desktop Entry]\nName=btop++\nExec=btop %U\nTerminal=true\nIcon=btop\n"
	old := TerminalLauncher
	defer func() { TerminalLauncher = old }()

	TerminalLauncher = func() string { return "/usr/bin/fingerterm" }
	got := rewriteDesktop(entry, "/home/u/.local/bin/lpm", "alpine")
	if !strings.Contains(got, `Exec=/usr/bin/fingerterm -e "/home/u/.local/bin/lpm __exec alpine btop"`+"\n") ||
		!strings.Contains(got, "Terminal=false") || strings.Contains(got, "Terminal=true") {
		t.Errorf("with a terminal launcher:\n%s", got)
	}
	if got := rewriteDesktop(strings.Replace(entry, "Terminal=true", "Terminal=false", 1), "/home/u/.local/bin/lpm", "alpine"); !strings.Contains(got, "Exec=/home/u/.local/bin/lpm __exec alpine btop %U") {
		t.Errorf("a graphical entry must stay as it is:\n%s", got)
	}

	TerminalLauncher = func() string { return "" }
	if got := rewriteDesktop(entry, "/home/u/.local/bin/lpm", "alpine"); !strings.Contains(got, "Exec=/home/u/.local/bin/lpm __exec alpine btop %U") || !strings.Contains(got, "Terminal=true") {
		t.Errorf("without a terminal launcher (desktops honour Terminal=):\n%s", got)
	}
}

// TestAbsoluteIcon: on Sailfish an exported entry names its icon by path
// (the home screen does not look in the user's icon directory): the
// scalable SVG first, else the biggest PNG; an icon lpm lacks stays a name.
func TestAbsoluteIcon(t *testing.T) {
	icons := t.TempDir()
	for _, f := range []string{"hicolor/48x48/apps/a.png", "hicolor/256x256/apps/a.png", "hicolor/48x48/apps/b.png",
		"hicolor/128x128/apps/b.png", "hicolor/scalable/apps/b.svg"} {
		os.MkdirAll(filepath.Join(icons, filepath.Dir(f)), 0o755)
		os.WriteFile(filepath.Join(icons, f), []byte("x"), 0o644)
	}
	dir := t.TempDir()
	for name, want := range map[string]string{
		"a":             filepath.Join(icons, "hicolor/256x256/apps/a.png"),
		"b":             filepath.Join(icons, "hicolor/scalable/apps/b.svg"),
		"c":             "c",
		"/abs/icon.png": "/abs/icon.png",
	} {
		e := filepath.Join(dir, "e.desktop")
		os.WriteFile(e, []byte("[Desktop Entry]\nName=x\nIcon="+name+"\nExec=x\n"), 0o644)
		absoluteIcon(e, icons)
		got, _ := os.ReadFile(e)
		if !strings.Contains(string(got), "\nIcon="+want+"\n") {
			t.Errorf("Icon=%s: got\n%s", name, got)
		}
	}
}

// TestSystemShim: a command root's lpm exports runs for every user, so its
// shim names the system's stores (LPM_SYSTEM=1); a user's shims do not.
func TestSystemShim(t *testing.T) {
	for _, root := range []bool{true, false} {
		bin := t.TempDir()
		s := &db.Shim{Name: "box64", Source: "debian", Package: "box64", Target: "box64"}
		if err := writeArtifact(config.Paths{Bin: bin, Root: root}, s); err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(filepath.Join(bin, "box64"))
		if has := strings.Contains(string(b), "LPM_SYSTEM=1 exec "); has != root {
			t.Errorf("root=%v: shim\n%s", root, b)
		}
	}
}

// TestIconPNGForComplexSVG: an SVG using what Sailfish's SVG Tiny renderer
// cannot draw (btop's <pattern> stripes) gives way to the PNG; without a PNG
// it is still used.
func TestIconPNGForComplexSVG(t *testing.T) {
	icons := t.TempDir()
	put := func(f, body string) {
		os.MkdirAll(filepath.Join(icons, filepath.Dir(f)), 0o755)
		os.WriteFile(filepath.Join(icons, f), []byte(body), 0o644)
	}
	put("hicolor/scalable/apps/btop.svg", `<svg><defs><pattern id="s"/></defs></svg>`)
	put("hicolor/48x48/apps/btop.png", "png")
	put("hicolor/scalable/apps/solo.svg", `<svg><pattern id="s"/></svg>`)
	e := filepath.Join(t.TempDir(), "e.desktop")
	for name, want := range map[string]string{
		"btop": filepath.Join(icons, "hicolor/48x48/apps/btop.png"),
		"solo": filepath.Join(icons, "hicolor/scalable/apps/solo.svg"),
	} {
		os.WriteFile(e, []byte("[Desktop Entry]\nIcon="+name+"\n"), 0o644)
		absoluteIcon(e, icons)
		if got, _ := os.ReadFile(e); !strings.Contains(string(got), "Icon="+want+"\n") {
			t.Errorf("%s: %s", name, got)
		}
	}
}

// TestTerminalLink: a terminal program's entry runs a link to the terminal
// named after the program (Sailfish matches windows to entries by that
// name: a plain fingerterm entry brought the open Terminal forward), owned by
// the package so it goes with its entries.
func TestTerminalLink(t *testing.T) {
	old := TerminalLauncher
	defer func() { TerminalLauncher = old }()
	TerminalLauncher = func() string { return "/usr/bin/fingerterm" }
	g := &db.Global{Desktop: map[string]string{}, Icons: map[string]string{}}
	p := config.Paths{Data: t.TempDir()}
	link := terminalLink(g, p, "alpine:btop", "btop")
	if filepath.Base(link) != "btop-terminal" || g.Desktop[link] != "alpine:btop" {
		t.Fatalf("link %s, owner %q", link, g.Desktop[link])
	}
	if target, err := os.Readlink(link); err != nil || target != "/usr/bin/fingerterm" {
		t.Errorf("link target %q %v", target, err)
	}
	got := rewriteDesktopWith("[Desktop Entry]\nExec=btop\nTerminal=true\n", "/u/lpm", "alpine", link)
	if !strings.Contains(got, "Exec="+link+` -e "/u/lpm __exec alpine btop"`) {
		t.Errorf("entry:\n%s", got)
	}
	RemoveDesktop(g, "alpine", "btop")
	if _, err := os.Lstat(link); err == nil {
		t.Error("the link stayed after the package's entries were removed")
	}
	TerminalLauncher = func() string { return "" }
	if l := terminalLink(g, p, "alpine:btop", "btop"); l != "" {
		t.Errorf("no terminal launcher: %q", l)
	}
}
