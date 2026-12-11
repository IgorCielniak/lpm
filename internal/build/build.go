// Package build detects how to build a source tree (language, build system,
// toolchain, library dependencies) and produces the shell steps that build
// and install it into a staging directory.
package build

import (
	"bufio"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/IgorCielniak/lpm/internal/lazyre"
)

// Plan describes how to build a project.
type Plan struct {
	System    string   // cargo, go, meson, cmake, autotools, make, python, node, zig
	Language  string   // main language
	Tools     []string // abstract tools: cc, cmake, ninja, meson, autotools, pkgconf, git, cargo, go, python, node, zig, perl
	PkgConfig []string // pkg-config module names the build asks for
	Steps     string   // shell script run in the source directory; installs into $DESTDIR$PREFIX
	Notes     []string
}

func exists(dir, name string) bool {
	_, err := os.Stat(filepath.Join(dir, name))
	return err == nil
}

func read(dir, name string) string {
	b, _ := os.ReadFile(filepath.Join(dir, name))
	return string(b)
}

// Detect inspects a source tree.
func Detect(dir string) (*Plan, error) { return DetectAs(dir, "") }

// Systems are the build systems Detect knows, in the order it tries them.
var Systems = []string{"cargo", "go", "meson", "cmake", "autotools", "make", "python", "node", "zig"}

// DetectAs is Detect with the build system forced to system ("" detects).
func DetectAs(dir, system string) (*Plan, error) {
	if system != "" && !slices.Contains(Systems, system) {
		return nil, fmt.Errorf("unknown build system %q (one of %s)", system, strings.Join(Systems, ", "))
	}
	has := func(sys string, files ...string) bool {
		if system != "" {
			return sys == system
		}
		for _, f := range files {
			if exists(dir, f) {
				return true
			}
		}
		return false
	}
	p := &Plan{}
	switch {
	case has("cargo", "Cargo.toml"):
		p.System, p.Language = "cargo", "Rust"
		p.Tools = []string{"cc", "cargo", "pkgconf"}
		p.Steps = cargoSteps(dir)
		p.PkgConfig = cargoSysDeps(dir)
	case has("go", "go.mod"):
		p.System, p.Language = "go", "Go"
		p.Tools = []string{"cc", "go", "git"}
		p.Steps = goSteps(dir)
	case has("meson", "meson.build"):
		p.System = "meson"
		p.Tools = []string{"cc", "meson", "ninja", "pkgconf"}
		p.Steps = `meson setup _lpmbuild --prefix="$PREFIX" ${LPM_LIBDIR:+--libdir="$LPM_LIBDIR"} --buildtype=release --wrap-mode=default
meson compile -C _lpmbuild
meson install -C _lpmbuild --destdir "$DESTDIR"`
	case has("cmake", "CMakeLists.txt"):
		p.System = "cmake"
		p.Tools = []string{"cc", "cmake", "ninja", "pkgconf"}
		p.Steps = `cmake -S . -B _lpmbuild -G Ninja -DCMAKE_BUILD_TYPE=Release -DCMAKE_INSTALL_PREFIX="$PREFIX" ${LPM_LIBDIR:+-DCMAKE_INSTALL_LIBDIR="$LPM_LIBDIR"} -DBUILD_TESTING=OFF
cmake --build _lpmbuild
DESTDIR="$DESTDIR" cmake --install _lpmbuild`
	case has("autotools", "configure", "configure.ac", "configure.in", "autogen.sh"):
		p.System = "autotools"
		p.Tools = []string{"cc", "autotools", "pkgconf", "make"}
		p.Steps = `if [ ! -x ./configure ]; then
  if [ -x ./autogen.sh ]; then NOCONFIGURE=1 ./autogen.sh; else autoreconf -fi; fi
fi
./configure --prefix="$PREFIX" ${LPM_LIBDIR:+--libdir="$PREFIX/$LPM_LIBDIR"}
make -j"$JOBS"
make DESTDIR="$DESTDIR" install`
	case has("make", "Makefile", "makefile", "GNUmakefile"):
		p.System = "make"
		p.Tools = []string{"cc", "make", "pkgconf"}
		p.Steps = `make -j"$JOBS" PREFIX="$PREFIX"
if make -n install PREFIX="$PREFIX" DESTDIR="$DESTDIR" >/dev/null 2>&1; then
  make install PREFIX="$PREFIX" DESTDIR="$DESTDIR"
else
  echo "lpm: no install target; copying executables built in the tree" >&2
  mkdir -p "$DESTDIR$PREFIX/bin"
  find . -maxdepth 2 -type f -perm -u+x ! -name '*.sh' ! -name configure -exec sh -c 'head -c4 "$1" | grep -q ELF' _ {} \; -exec cp {} "$DESTDIR$PREFIX/bin/" \;
fi`
	case has("python", "pyproject.toml", "setup.py", "setup.cfg"):
		p.System, p.Language = "python", "Python"
		p.Tools = []string{"cc", "python"}
		p.Steps = `python3 -m pip install --no-cache-dir --root "$DESTDIR" --prefix "$PREFIX" --break-system-packages . 2>/dev/null ||
python3 -m pip install --no-cache-dir --root "$DESTDIR" --prefix "$PREFIX" .`
	case has("node", "package.json"):
		p.System, p.Language = "node", "JavaScript"
		p.Tools = []string{"node"}
		p.Steps = `npm install --no-audit --no-fund
npm run build --if-present
tgz=$(npm pack --silent | tail -n1)
npm install -g --no-audit --no-fund --prefix "$DESTDIR$PREFIX" "./$tgz"`
	case has("zig", "build.zig"):
		p.System, p.Language = "zig", "Zig"
		p.Tools = []string{"zig"}
		p.Steps = `zig build -Doptimize=ReleaseSafe --prefix "$DESTDIR$PREFIX"`
	default:
		return nil, fmt.Errorf("no supported build system found (looked for Cargo.toml, go.mod, meson.build, CMakeLists.txt, configure, Makefile, pyproject.toml/setup.py, package.json, build.zig)")
	}
	if p.Language == "" {
		p.Language = guessLanguage(dir)
	}
	if exists(dir, ".gitmodules") {
		p.Tools = append(p.Tools, "git")
	}
	p.PkgConfig = uniq(append(p.PkgConfig, scanPkgConfig(dir)...))
	return p, nil
}

func cargoSteps(dir string) string {
	locked := ""
	if exists(dir, "Cargo.lock") {
		locked = "--locked"
	}
	// a workspace root without a [package] cannot be `cargo install`ed: build
	// it and copy the executables instead
	if !strings.Contains(read(dir, "Cargo.toml"), "[package]") {
		return fmt.Sprintf(`cargo build --release %s
mkdir -p "$DESTDIR$PREFIX/bin"
find target/release -maxdepth 1 -type f -perm -u+x -exec cp {} "$DESTDIR$PREFIX/bin/" \;`, locked)
	}
	return fmt.Sprintf(`cargo install --path . %s --root "$DESTDIR$PREFIX" --no-track`, locked)
}

func goSteps(dir string) string {
	target := "./..."
	if isGoMain(dir) {
		target = "."
	} else if fi, err := os.Stat(filepath.Join(dir, "cmd")); err == nil && fi.IsDir() {
		target = "./cmd/..."
	}
	return fmt.Sprintf(`mkdir -p "$DESTDIR$PREFIX/bin"
GOBIN="$DESTDIR$PREFIX/bin" go install -trimpath -ldflags "-s -w" %s`, target)
}

var pkgMainRe = lazyre.New(`(?m)^package main\b`)

func isGoMain(dir string) bool {
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".go") && !strings.HasSuffix(e.Name(), "_test.go") {
			if pkgMainRe().MatchString(read(dir, e.Name())) {
				return true
			}
		}
	}
	return false
}

// cargoSysDeps maps well-known -sys crates in Cargo.lock to pkg-config names.
func cargoSysDeps(dir string) []string {
	lock := read(dir, "Cargo.lock")
	known := map[string]string{
		"openssl-sys": "openssl", "libz-sys": "zlib", "libsqlite3-sys": "sqlite3", "onig_sys": "oniguruma",
		"alsa-sys": "alsa", "libudev-sys": "libudev", "libdbus-sys": "dbus-1", "glib-sys": "glib-2.0",
		"gtk-sys": "gtk+-3.0", "gtk4-sys": "gtk4", "fontconfig-sys": "fontconfig", "freetype-sys": "freetype2",
		"x11-dl": "x11", "xcb": "xcb", "wayland-sys": "wayland-client", "libgit2-sys": "", "libssh2-sys": "",
		"curl-sys": "libcurl", "zstd-sys": "", "lzma-sys": "", "bzip2-sys": "",
	}
	var out []string
	for crate, pc := range known {
		if pc != "" && strings.Contains(lock, `name = "`+crate+`"`) {
			out = append(out, pc)
		}
	}
	sort.Strings(out)
	return out
}

var langByExt = map[string]string{
	".c": "C", ".h": "C", ".cc": "C++", ".cpp": "C++", ".cxx": "C++", ".hpp": "C++", ".rs": "Rust", ".go": "Go",
	".py": "Python", ".js": "JavaScript", ".ts": "TypeScript", ".zig": "Zig", ".nim": "Nim", ".hs": "Haskell",
	".ml": "OCaml", ".java": "Java", ".kt": "Kotlin", ".rb": "Ruby", ".pl": "Perl", ".lua": "Lua", ".vala": "Vala",
	".d": "D", ".cs": "C#", ".swift": "Swift", ".sh": "Shell",
}

// guessLanguage counts source bytes per language (depth-limited).
func guessLanguage(dir string) string {
	count := map[string]int64{}
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			n := d.Name()
			if p != dir && (strings.HasPrefix(n, ".") || n == "node_modules" || n == "vendor" || n == "third_party" || n == "_lpmbuild" || n == "target") {
				return filepath.SkipDir
			}
			if strings.Count(strings.TrimPrefix(p, dir), "/") > 4 {
				return filepath.SkipDir
			}
			return nil
		}
		if l := langByExt[strings.ToLower(filepath.Ext(p))]; l != "" {
			if fi, err := d.Info(); err == nil {
				count[l] += fi.Size()
			}
		}
		return nil
	})
	best, n := "unknown", int64(0)
	for l, b := range count {
		if b > n {
			best, n = l, b
		}
	}
	return best
}

// ---------------------------------------------------------------- pkg-config scanning

var (
	mesonDepRe  = lazyre.New(`dependency\(\s*'([^']+)'`)
	cmakePkgRe  = lazyre.New(`(?is)pkg_(?:check|search)_modules?\s*\(\s*\w+((?:\s+[^)\s]+)+)\s*\)`)
	cmakeFindRe = lazyre.New(`(?i)find_package\s*\(\s*(\w+)`)
	acPkgRe     = lazyre.New(`PKG_CHECK_MODULES\(\s*\[?\w+\]?\s*,\s*\[?([^\],)]+)`)
	mkPkgRe     = lazyre.New(`(?:pkg-config|\$\(PKG_CONFIG\)|\$\{PKG_CONFIG\}|\$\(PKGCONFIG\))((?:\s+--[\w-]+(?:=\S+)?)*)((?:\s+[A-Za-z][\w.+-]*)+)`)
)

var cmakePackages = map[string]string{
	"openssl": "openssl", "zlib": "zlib", "curl": "libcurl", "png": "libpng", "jpeg": "libjpeg",
	"sqlite3": "sqlite3", "libxml2": "libxml-2.0", "freetype": "freetype2", "fontconfig": "fontconfig",
	"x11": "x11", "curses": "ncurses", "bzip2": "bzip2", "liblzma": "liblzma", "expat": "expat",
	"glew": "glew", "opengl": "gl", "sdl2": "sdl2", "sdl3": "sdl3", "harfbuzz": "harfbuzz", "zstd": "libzstd",
	"libuv": "libuv", "libssh2": "libssh2", "readline": "readline", "gtest": "gtest", "glfw3": "glfw3",
	"wayland": "wayland-client", "pcre2": "libpcre2-8", "libgit2": "libgit2", "tiff": "libtiff-4",
}

var notModules = map[string]bool{
	"threads": true, "dl": true, "m": true, "libm": true, "rt": true, "openmp": true, "pkgconfig": true,
	"required": true, "quiet": true, "imported_target": true, "global": true, "no_cmake_path": true,
	"no_cmake_environment_path": true, "cflags": true, "libs": true, "modversion": true, "exists": true,
	"static": true, "atleast-version": true, "variable": true,
}

func moduleNames(list string) []string {
	var out []string
	toks := strings.Fields(list)
	for i := 0; i < len(toks); i++ {
		t := strings.Trim(toks[i], `"'[]`)
		if t == "" {
			continue
		}
		if strings.Trim(t, "<>=!") == "" { // a bare operator: the next token is a version
			i++
			continue
		}
		if j := strings.IndexAny(t, "<>=!"); j > 0 { // name>=1.2
			t = t[:j]
		}
		if strings.ContainsAny(t, "$(){}<>=!") || strings.HasPrefix(t, "-") || (t[0] >= '0' && t[0] <= '9') {
			continue
		}
		if notModules[strings.ToLower(t)] {
			continue
		}
		out = append(out, t)
	}
	return out
}

// scanPkgConfig collects pkg-config module names requested by build files.
func scanPkgConfig(dir string) []string {
	var out []string
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		if d.IsDir() {
			n := d.Name()
			if p != dir && (strings.HasPrefix(n, ".") || n == "subprojects" || n == "third_party" || n == "vendor" ||
				n == "test" || n == "tests" || n == "examples" || n == "_lpmbuild" || strings.Count(rel, "/") > 2) {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		switch {
		case name == "meson.build" || name == "meson_options.txt":
			for _, m := range mesonDepRe().FindAllStringSubmatch(read(filepath.Dir(p), name), -1) {
				out = append(out, moduleNames(m[1])...)
			}
		case name == "CMakeLists.txt" || strings.HasSuffix(name, ".cmake"):
			src := read(filepath.Dir(p), name)
			for _, m := range cmakePkgRe().FindAllStringSubmatch(src, -1) {
				out = append(out, moduleNames(m[1])...)
			}
			for _, m := range cmakeFindRe().FindAllStringSubmatch(src, -1) {
				if pc := cmakePackages[strings.ToLower(m[1])]; pc != "" {
					out = append(out, pc)
				}
			}
		case name == "configure.ac" || name == "configure.in":
			for _, m := range acPkgRe().FindAllStringSubmatch(read(filepath.Dir(p), name), -1) {
				out = append(out, moduleNames(m[1])...)
			}
		case name == "Makefile" || name == "makefile" || name == "GNUmakefile" || strings.HasSuffix(name, ".mk") || name == "config.mk":
			f, err := os.Open(p)
			if err != nil {
				return nil
			}
			sc := bufio.NewScanner(f)
			for sc.Scan() {
				for _, m := range mkPkgRe().FindAllStringSubmatch(sc.Text(), -1) {
					out = append(out, moduleNames(m[2])...)
				}
			}
			f.Close()
		}
		return nil
	})
	return uniq(out)
}

func uniq(l []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range l {
		if x != "" && !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	sort.Strings(out)
	return out
}

// ---------------------------------------------------------------- toolchains

// toolPackages maps abstract tools to package names per backend family.
var toolPackages = map[string]map[string][]string{
	"rpm": {
		"cc": {"gcc", "gcc-c++", "make", "binutils", "glibc-devel"}, "make": {"make"}, "cmake": {"cmake"},
		"ninja": {"ninja-build"}, "meson": {"meson"}, "autotools": {"autoconf", "automake", "libtool", "gettext-devel"},
		"pkgconf": {"pkgconf-pkg-config", "rpm"}, "git": {"git-core"}, "cargo": {"cargo", "rust"}, "go": {"golang"},
		"python": {"python3", "python3-pip", "python3-devel"}, "node": {"nodejs", "npm"}, "zig": {"zig"}, "perl": {"perl"},
	},
	"apk": {
		"cc": {"build-base", "linux-headers"}, "make": {"make"}, "cmake": {"cmake"}, "ninja": {"samurai"},
		"meson": {"meson"}, "autotools": {"autoconf", "automake", "libtool", "gettext-dev"}, "pkgconf": {"pkgconf"},
		"git": {"git"}, "cargo": {"cargo", "rust"}, "go": {"go"}, "python": {"python3", "py3-pip", "python3-dev"},
		"node": {"nodejs", "npm"}, "zig": {"zig"}, "perl": {"perl"},
	},
	"pacman": {
		"cc": {"base-devel"}, "make": {"make"}, "cmake": {"cmake"}, "ninja": {"ninja"}, "meson": {"meson"},
		"autotools": {"autoconf", "automake", "libtool"}, "pkgconf": {"pkgconf"}, "git": {"git"}, "cargo": {"rust"},
		"go": {"go"}, "python": {"python", "python-pip"}, "node": {"nodejs", "npm"}, "zig": {"zig"}, "perl": {"perl"},
	},
	"deb": {
		"cc": {"build-essential"}, "make": {"make"}, "cmake": {"cmake"}, "ninja": {"ninja-build"}, "meson": {"meson"},
		"autotools": {"autoconf", "automake", "libtool", "autopoint"}, "pkgconf": {"pkg-config"}, "git": {"git"},
		"cargo": {"cargo", "rustc"}, "go": {"golang-go"}, "python": {"python3", "python3-pip", "python3-dev"},
		"node": {"nodejs", "npm"}, "zig": {"zig"}, "perl": {"perl"},
	},
	"xbps": {
		"cc": {"base-devel"}, "make": {"make"}, "cmake": {"cmake"}, "ninja": {"ninja"}, "meson": {"meson"},
		"autotools": {"autoconf", "automake", "libtool"}, "pkgconf": {"pkgconf"}, "git": {"git"}, "cargo": {"cargo", "rust"},
		"go": {"go"}, "python": {"python3", "python3-pip", "python3-devel"}, "node": {"nodejs"}, "zig": {"zig"}, "perl": {"perl"},
	},
}

// ToolPackages returns the packages providing tools on a backend.
func ToolPackages(backend string, tools []string) []string {
	m := toolPackages[backend]
	var out []string
	for _, t := range tools {
		out = append(out, m[t]...)
	}
	return uniq(out)
}

// PkgConfigProvide returns the virtual name a backend uses for a pkg-config
// module ("" when the backend has none).
func PkgConfigProvide(backend, module string) string {
	switch backend {
	case "rpm":
		return "pkgconfig(" + module + ")"
	case "apk":
		return "pc:" + module
	}
	return ""
}

// PkgConfigGuesses returns likely development package names for a module on
// backends without pkg-config provides.
func PkgConfigGuesses(backend, module string) []string {
	base := strings.TrimPrefix(module, "lib")
	base = regexp.MustCompile(`[-.]?\d+(\.\d+)*$`).ReplaceAllString(base, "")
	switch backend {
	case "deb":
		return uniq([]string{"lib" + base + "-dev", base + "-dev", "lib" + module + "-dev", module + "-dev"})
	case "pacman":
		return uniq([]string{module, base, "lib" + base})
	case "xbps":
		return uniq([]string{module + "-devel", base + "-devel", "lib" + base + "-devel"})
	}
	return nil
}
