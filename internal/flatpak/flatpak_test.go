package flatpak

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPick(t *testing.T) {
	apps := []App{
		{ID: "io.neovim.nvim", Name: "Neovim"},
		{ID: "org.vim.Vim", Name: "Vim"},
		{ID: "dev.foo.Neovim", Name: "Neovim Qt"},
	}
	if a, _ := Pick(apps, "neovim"); a == nil || a.ID != "io.neovim.nvim" {
		t.Fatalf("by name: %+v", a)
	}
	if a, _ := Pick(apps, "nvim"); a == nil || a.ID != "io.neovim.nvim" {
		t.Fatalf("by id part: %+v", a)
	}
	if a, _ := Pick(apps, "org.vim.Vim"); a == nil || a.ID != "org.vim.Vim" {
		t.Fatalf("by id: %+v", a)
	}
	two := append(apps, App{ID: "com.other.Vim", Name: "Vim"})
	if a, c := Pick(two, "vim"); a != nil || len(c) != 2 {
		t.Fatalf("ambiguous: %+v %v", a, c)
	}
}

func TestNames(t *testing.T) {
	if CommandName("org.gimp.GIMP") != "gimp" || CommandName("io.neovim.nvim") != "nvim" {
		t.Fatal("CommandName")
	}
	if !IsID("org.gimp.GIMP") || IsID("gimp") || IsID("a.b") {
		t.Fatal("IsID")
	}
}

func TestWrapper(t *testing.T) {
	dir := t.TempDir()
	r, err := New(Setup{Dir: dir, Exec: []string{"/usr/bin/flatpak"}, Env: []string{"FLATPAK_USER_DIR=/x y"}, Host: true})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(r.Wrapper)
	if !strings.Contains(string(b), "export FLATPAK_USER_DIR='/x y'") || !strings.Contains(string(b), `exec '/usr/bin/flatpak' "$@"`) {
		t.Fatalf("host wrapper:\n%s", b)
	}
	r, err = New(Setup{Dir: dir, Exec: []string{"/ld.so", "--argv0", "flatpak", "/root/usr/bin/flatpak"}, Root: "/root",
		Loader: []string{"/ld.so", "--library-path", "/root/usr/lib"}, Bwrap: "/usr/bin/bwrap"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(r.Wrapper)
	for _, want := range []string{"FLATPAK_BWRAP='/usr/bin/bwrap'", "FLATPAK_BINARY='" + r.Wrapper + "'", "FLATPAK_DBUSPROXY='" + filepath.Join(dir, "xdg-dbus-proxy") + "'"} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("store wrapper lacks %s:\n%s", want, b)
		}
	}
	proxy, _ := os.ReadFile(filepath.Join(dir, "xdg-dbus-proxy"))
	if !strings.Contains(string(proxy), "'/root/usr/bin/xdg-dbus-proxy'") {
		t.Fatalf("proxy helper:\n%s", proxy)
	}
}
