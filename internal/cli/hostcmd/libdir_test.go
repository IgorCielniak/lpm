package hostcmd

import (
	"strings"
	"testing"
)

func TestLibdir(t *testing.T) {
	book := `mkdir build &&
cd    build &&

meson setup ..            \
      --prefix=/usr       \
      --buildtype=release &&
ninja

cmake -D CMAKE_INSTALL_PREFIX=/usr \
      -D CMAKE_BUILD_TYPE=Release  \
      -G Ninja .. &&
cmake --build .

meson --prefix=/usr build-old
meson setup b --prefix=/usr --libdir=lib
cmake -DCMAKE_INSTALL_PREFIX=/usr -DCMAKE_INSTALL_LIBDIR=lib ..
cmake --install . --prefix=/usr`
	if got := libdirMissing(book); len(got) != 3 {
		t.Fatalf("missing: %d %q, want 3 (meson setup, cmake, old meson)", len(got), got)
	}
	fixed := withLibdir(book)
	if got := libdirMissing(fixed); len(got) != 0 {
		t.Fatalf("still missing after withLibdir: %q\n%s", got, fixed)
	}
	for _, want := range []string{"meson setup --libdir=lib ..            \\", "cmake -D CMAKE_INSTALL_LIBDIR=lib -D CMAKE_INSTALL_PREFIX=/usr \\", "meson --libdir=lib --prefix=/usr build-old", "cmake --build ."} {
		if !strings.Contains(fixed, want) {
			t.Errorf("lacks %q:\n%s", want, fixed)
		}
	}
	if strings.Count(fixed, "--libdir=lib") != 3 || strings.Count(fixed, "CMAKE_INSTALL_LIBDIR=lib") != 2 {
		t.Errorf("an option added twice, or to a command that had it:\n%s", fixed)
	}
	if withLibdir(fixed) != fixed {
		t.Error("withLibdir is not idempotent")
	}
	if len(libdirMissing(`meson setup _b --prefix="$PREFIX" ${LPM_LIBDIR:+--libdir="$LPM_LIBDIR"}`)) != 0 {
		t.Error("lpm's own meson steps are reported")
	}
}
