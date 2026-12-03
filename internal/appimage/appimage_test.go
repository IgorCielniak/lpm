package appimage

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCommandName(t *testing.T) {
	for in, want := range map[string]string{
		"Obsidian-1.5.3.AppImage":           "obsidian",
		"nvim-linux-x86_64.appimage":        "nvim",
		"Kdenlive":                          "kdenlive",
		"Foo Bar_v2.AppImage":               "foo-bar",
		"balenaEtcher-1.18.11-x64.AppImage": "balenaetcher",
	} {
		if got := CommandName(in); got != want {
			t.Errorf("CommandName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPickAsset(t *testing.T) {
	names := []string{"app-1.0-aarch64.AppImage", "app-1.0-x86_64.AppImage", "app-1.0.tar.gz", "app.AppImage.zsync"}
	if i := PickAsset(names, "x86_64"); i != 1 {
		t.Fatalf("x86_64: %d", i)
	}
	if i := PickAsset(names, "aarch64"); i != 0 {
		t.Fatalf("aarch64: %d", i)
	}
	if i := PickAsset([]string{"App.AppImage"}, "x86_64"); i != 0 {
		t.Fatalf("no arch named: %d", i)
	}
	if i := PickAsset([]string{"App.AppImage"}, "aarch64"); i != -1 {
		t.Fatalf("unnamed must not be assumed arm: %d", i)
	}
}

func TestReadMeta(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "nvim.desktop"), []byte("[Desktop Entry]\nName=Neovim\nExec=nvim %F\nIcon=nvim\n[Desktop Action x]\nName=Other\n"), 0o644)
	os.MkdirAll(filepath.Join(root, "usr/share/icons/hicolor/32x32/apps"), 0o755)
	os.MkdirAll(filepath.Join(root, "usr/share/icons/hicolor/128x128/apps"), 0o755)
	os.WriteFile(filepath.Join(root, "usr/share/icons/hicolor/32x32/apps/nvim.png"), []byte("small"), 0o644)
	os.WriteFile(filepath.Join(root, "usr/share/icons/hicolor/128x128/apps/nvim.png"), []byte("big"), 0o644)
	m := ReadMeta(root, "neovim")
	if m.Name != "Neovim" || m.Command != "nvim" {
		t.Fatalf("meta %+v", m)
	}
	if filepath.Base(filepath.Dir(filepath.Dir(m.Icon))) != "128x128" {
		t.Fatalf("icon %s", m.Icon)
	}
}

func TestSummary(t *testing.T) {
	a := App{Description: "<p>Fast &amp; small</p>\n<ul><li>x</li></ul>"}
	if got := a.Summary(); got != "Fast & small x" {
		t.Fatalf("%q", got)
	}
}

func TestIs(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a")
	os.WriteFile(p, []byte("\x7fELF\x02\x01\x01\x00AI\x02rest"), 0o755)
	if !Is(p) || Type(p) != 2 {
		t.Fatal("type 2 AppImage not detected")
	}
	os.WriteFile(p, []byte("\x7fELF\x02\x01\x01\x00\x00\x00\x00rest"), 0o755)
	if Is(p) {
		t.Fatal("plain ELF taken for an AppImage")
	}
}
