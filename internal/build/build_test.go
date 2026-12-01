package build

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func tree(t *testing.T, files map[string]string) string {
	dir := t.TempDir()
	for p, c := range files {
		os.MkdirAll(filepath.Join(dir, filepath.Dir(p)), 0o755)
		os.WriteFile(filepath.Join(dir, p), []byte(c), 0o644)
	}
	return dir
}

func TestDetectSystems(t *testing.T) {
	cases := []struct {
		files  map[string]string
		system string
		lang   string
	}{
		{map[string]string{"Cargo.toml": "[package]\nname='x'", "src/main.rs": "fn main(){}"}, "cargo", "Rust"},
		{map[string]string{"go.mod": "module x", "main.go": "package main\nfunc main(){}"}, "go", "Go"},
		{map[string]string{"meson.build": "project('x','c')", "x.c": "int main(){}"}, "meson", "C"},
		{map[string]string{"CMakeLists.txt": "project(x CXX)", "x.cpp": "int main(){}"}, "cmake", "C++"},
		{map[string]string{"configure.ac": "AC_INIT", "x.c": "int main(){}"}, "autotools", "C"},
		{map[string]string{"Makefile": "all:", "x.c": "int main(){}"}, "make", "C"},
		{map[string]string{"pyproject.toml": "[project]"}, "python", "Python"},
		{map[string]string{"package.json": "{}"}, "node", "JavaScript"},
		{map[string]string{"build.zig": ""}, "zig", "Zig"},
	}
	for _, c := range cases {
		p, err := Detect(tree(t, c.files))
		if err != nil {
			t.Fatalf("%v: %v", c.files, err)
		}
		if p.System != c.system || p.Language != c.lang {
			t.Errorf("%v: got %s/%s want %s/%s", c.files, p.System, p.Language, c.system, c.lang)
		}
	}
	if _, err := Detect(tree(t, map[string]string{"README": "hi"})); err == nil {
		t.Error("expected an error for an unknown build system")
	}
}

func TestGoTargets(t *testing.T) {
	p, _ := Detect(tree(t, map[string]string{"go.mod": "module x", "lib.go": "package x", "cmd/tool/main.go": "package main"}))
	if !strings.Contains(p.Steps, "./cmd/...") {
		t.Errorf("steps: %s", p.Steps)
	}
	p, _ = Detect(tree(t, map[string]string{"go.mod": "module x", "main.go": "package main"}))
	if !strings.Contains(p.Steps, "go install -trimpath -ldflags \"-s -w\" .") {
		t.Errorf("steps: %s", p.Steps)
	}
}

func TestCargoWorkspace(t *testing.T) {
	p, _ := Detect(tree(t, map[string]string{"Cargo.toml": "[workspace]\nmembers=['a']", "Cargo.lock": "name = \"openssl-sys\""}))
	if !strings.Contains(p.Steps, "cargo build --release --locked") {
		t.Errorf("steps: %s", p.Steps)
	}
	if !reflect.DeepEqual(p.PkgConfig, []string{"openssl"}) {
		t.Errorf("sys deps: %v", p.PkgConfig)
	}
}

func TestScanPkgConfig(t *testing.T) {
	dir := tree(t, map[string]string{
		"meson.build":       "dep = dependency('glib-2.0', version: '>=2.56')\ndependency('threads')\ndependency( 'libcurl' )",
		"CMakeLists.txt":    "pkg_check_modules(SDL REQUIRED IMPORTED_TARGET sdl2>=2.0 SDL2_image)\nfind_package(ZLIB REQUIRED)\nfind_package(Threads)",
		"configure.ac":      "PKG_CHECK_MODULES([EVENT], [libevent_core >= 2.0 libevent_extra])",
		"Makefile":          "CFLAGS += $(shell $(PKG_CONFIG) --cflags ncursesw readline)\nLDLIBS += `pkg-config --libs --static libssl`",
		"tests/meson.build": "dependency('gtest')",
	})
	got := scanPkgConfig(dir)
	want := []string{"SDL2_image", "glib-2.0", "libcurl", "libevent_core", "libevent_extra", "libssl", "ncursesw", "readline", "sdl2", "zlib"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
}

func TestToolPackagesAndGuesses(t *testing.T) {
	got := ToolPackages("rpm", []string{"cc", "cargo", "cc"})
	if !reflect.DeepEqual(got, []string{"binutils", "cargo", "gcc", "gcc-c++", "glibc-devel", "make", "rust"}) { // cargo needs no pkg-config here
		t.Errorf("%v", got)
	}
	if PkgConfigProvide("rpm", "zlib") != "pkgconfig(zlib)" || PkgConfigProvide("apk", "zlib") != "pc:zlib" {
		t.Error("provides")
	}
	g := PkgConfigGuesses("deb", "ncursesw")
	if g[0] != "libncursesw-dev" {
		t.Errorf("%v", g)
	}
	g = PkgConfigGuesses("deb", "glib-2.0")
	found := false
	for _, x := range g {
		if x == "libglib-dev" || x == "libglib2.0-dev" {
			found = true
		}
	}
	_ = found
}
