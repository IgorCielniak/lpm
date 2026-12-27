package runtime

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestMergeEnv(t *testing.T) {
	got := mergeEnv([]string{"HOME=/h", "TERM=x", "PATH=/bin"}, []string{"HOME=/other", "FOO=1"})
	want := []string{"TERM=x", "PATH=/bin", "HOME=/other", "FOO=1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
	if got := mergeEnv([]string{"A=1"}, nil); !reflect.DeepEqual(got, []string{"A=1"}) {
		t.Fatalf("no extra: %v", got)
	}
}

// TestBaseEnvDirect: the direct runtime runs on the host, so a program gets the
// caller's environment (a shell needs HISTFILE, SHELL, its user's own
// variables) but not the loader's, and PATH once; a sandbox still gets only the
// allowlist, an isolated run the minimal environment.
func TestBaseEnvDirect(t *testing.T) {
	t.Setenv("LPM_TEST_VAR", "kept")
	t.Setenv("HISTFILE", "/home/u/.bash_history")
	t.Setenv("LD_PRELOAD", "/host/lib.so")
	t.Setenv("LD_LIBRARY_PATH", "/host/lib")
	t.Setenv("HOME", "/home/u")
	root := t.TempDir()
	has := func(env []string, kv string) bool {
		for _, e := range env {
			if e == kv {
				return true
			}
		}
		return false
	}
	count := func(env []string, k string) (n int) {
		for _, e := range env {
			if strings.HasPrefix(e, k+"=") {
				n++
			}
		}
		return n
	}
	for _, kind := range []Kind{Direct, Host} {
		env := baseEnv(Spec{Root: root}, kind)
		if !has(env, "LPM_TEST_VAR=kept") || !has(env, "HISTFILE=/home/u/.bash_history") {
			t.Errorf("%s: the caller's variables are missing: %v", kind, env)
		}
		if count(env, "LD_PRELOAD")+count(env, "LD_LIBRARY_PATH") != 0 {
			t.Errorf("%s: loader variables passed in: %v", kind, env)
		}
		if count(env, "PATH") != 1 {
			t.Errorf("%s: PATH %d times", kind, count(env, "PATH"))
		}
	}
	if env := baseEnv(Spec{Root: root}, Bwrap); has(env, "LPM_TEST_VAR=kept") || !has(env, "HOME=/home/u") {
		t.Errorf("bwrap: want only the allowlist: %v", env)
	}
	if env := baseEnv(Spec{Root: root, Isolate: true}, Direct); has(env, "LPM_TEST_VAR=kept") || !has(env, "HOME=/root") {
		t.Errorf("isolated: want the minimal environment: %v", env)
	}
}

// TestDirectPath: a program run directly gets the caller's PATH, not the
// store's bin directories: store binaries cannot run by themselves outside the
// launcher, so a store shell would otherwise find them before the host's
// commands and lpm's shims (fastfetch from the store shadowed its shim).
func TestDirectPath(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "usr/bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "usr/bin/prog"), []byte("#!/bin/sh\necho hi\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "/home/u/.local/bin:/usr/bin:/bin")
	cmd, err := Command(Direct, Spec{Root: root, Argv: []string{"prog"}})
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, e := range cmd.Env {
		if strings.HasPrefix(e, "PATH=") {
			paths = append(paths, e)
		}
	}
	if len(paths) != 1 || paths[0] != "PATH=/home/u/.local/bin:/usr/bin:/bin" {
		t.Errorf("PATH: %v", paths)
	}
}

// TestDirectScript: a store script runs with the store's interpreter (started
// under its real path), not the host's that its #! line names; a script whose
// interpreter the store lacks is left to the kernel.
func TestDirectScript(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "usr/bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("python3", "")
	write("py", "#!/usr/bin/python3\nprint(1)\n")
	write("envpy", "#!/usr/bin/env python3 -u\nprint(1)\n")
	write("opt", "#!/usr/bin/python3 -E -s\n")
	write("hostsh", "#!/bin/hostonly-shell\necho hi\n")
	py, _ := Which(root, "python3")
	for _, c := range []struct {
		prog string
		want []string
	}{
		{"py", []string{py, filepath.Join(bin, "py"), "a"}},
		{"envpy", []string{py, "-u", filepath.Join(bin, "envpy"), "a"}},
		{"opt", []string{py, "-E -s", filepath.Join(bin, "opt"), "a"}},
		{"hostsh", []string{filepath.Join(bin, "hostsh"), "a"}},
	} {
		cmd, err := Command(Direct, Spec{Root: root, Argv: []string{c.prog, "a"}})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(cmd.Args, "|") != strings.Join(c.want, "|") {
			t.Errorf("%s: args %q, want %q", c.prog, cmd.Args, c.want)
		}
	}
}

// TestDirectOpenSSL: a store with OpenSSL modules gets OPENSSL_MODULES pointing
// at them (OpenSSL's built-in path is the host's), unless the caller set one.
func TestDirectOpenSSL(t *testing.T) {
	t.Setenv("OPENSSL_MODULES", "") // restored afterwards; the test starts without one
	os.Unsetenv("OPENSSL_MODULES")
	root := t.TempDir()
	for _, d := range []string{"usr/bin", "usr/lib/ossl-modules"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "usr/bin/prog"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	get := func() string {
		cmd, err := Command(Direct, Spec{Root: root, Argv: []string{"prog"}})
		if err != nil {
			t.Fatal(err)
		}
		v := ""
		for _, e := range cmd.Env {
			if strings.HasPrefix(e, "OPENSSL_MODULES=") {
				v = e
			}
		}
		return v
	}
	mods, _ := filepath.EvalSymlinks(filepath.Join(root, "usr/lib/ossl-modules"))
	if v := get(); v != "OPENSSL_MODULES="+mods && v != "OPENSSL_MODULES="+filepath.Join(root, "usr/lib/ossl-modules") {
		t.Errorf("got %q", v)
	}
	t.Setenv("OPENSSL_MODULES", "/mine")
	if v := get(); v != "OPENSSL_MODULES=/mine" {
		t.Errorf("caller's setting: got %q", v)
	}
}

// TestStoreArgv0: a program starts under its path in the store, with its own
// last part (python3, not python3.14 that it links to; busybox applets keep
// their names); names the store lacks stay as they are.
func TestStoreArgv0(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "usr/bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "python3.14"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("python3.14", filepath.Join(bin, "python3")); err != nil {
		t.Fatal(err)
	}
	dir, _ := Which(root, "/usr/bin")
	for in, want := range map[string]string{
		"python3":          filepath.Join(dir, "python3"),
		"/usr/bin/python3": filepath.Join(dir, "python3"),
		"missing":          "missing",
	} {
		if got := storeArgv0(root, in); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}

// TestDirectICU: ICU_DATA lists the store's ICU data directories, then the
// host's (host programs started from the store still find theirs).
func TestDirectICU(t *testing.T) {
	t.Setenv("ICU_DATA", "")
	os.Unsetenv("ICU_DATA")
	root, host := t.TempDir(), t.TempDir()
	old := ICUHostDir
	ICUHostDir = host
	defer func() { ICUHostDir = old }()
	mk := func(dir, file string) {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if file != "" {
			if err := os.WriteFile(filepath.Join(dir, file), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	mk(filepath.Join(root, "usr/bin"), "")
	if err := os.WriteFile(filepath.Join(root, "usr/bin/prog"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	get := func() string {
		cmd, err := Command(Direct, Spec{Root: root, Argv: []string{"prog"}})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range cmd.Env {
			if strings.HasPrefix(e, "ICU_DATA=") {
				return e
			}
		}
		return ""
	}
	if v := get(); v != "" {
		t.Errorf("no ICU in the store: got %q", v)
	}
	mk(filepath.Join(root, "usr/share/icu/78.3"), "icudt78l.dat")
	mk(filepath.Join(host, "73.2"), "icudt73l.dat")
	mk(filepath.Join(host, "empty"), "")
	sd, _ := Which(root, "/usr/share/icu")
	if v, want := get(), "ICU_DATA="+filepath.Join(sd, "78.3")+":"+filepath.Join(host, "73.2"); v != want {
		t.Errorf("got %q, want %q", v, want)
	}
}

// fakeELF writes the start of a 64-bit little-endian ELF executable for machine m.
func fakeELF(t *testing.T, dir, name string, m uint16) string {
	h := make([]byte, 64)
	copy(h, "\x7fELF\x02\x01\x01")
	h[16], h[18], h[19] = 2, byte(m), byte(m>>8)
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, h, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// noteELF writes a 64-bit little-endian x86-64 ELF executable whose only
// segment is a PT_NOTE with one note (owner, type).
func noteELF(t *testing.T, dir, name, owner string, typ uint32) string {
	le := func(b []byte, v uint64, n int) {
		for i := 0; i < n; i++ {
			b[i] = byte(v >> (8 * i))
		}
	}
	nameb := append([]byte(owner), 0)
	for len(nameb)%4 != 0 {
		nameb = append(nameb, 0)
	}
	note := make([]byte, 12)
	le(note[0:], uint64(len(owner)+1), 4)
	le(note[4:], 8, 4)
	le(note[8:], uint64(typ), 4)
	note = append(append(note, nameb...), []byte("buildid!")...)
	h := make([]byte, 64+56)
	copy(h, "\x7fELF\x02\x01\x01")
	le(h[16:], 2, 2)  // ET_EXEC
	le(h[18:], 62, 2) // x86-64
	le(h[20:], 1, 4)
	le(h[32:], 64, 8) // e_phoff
	le(h[52:], 64, 2) // e_ehsize
	le(h[54:], 56, 2) // e_phentsize
	le(h[56:], 1, 2)  // e_phnum
	ph := h[64:]
	le(ph[0:], 4, 4) // PT_NOTE
	le(ph[8:], uint64(len(h)), 8)
	le(ph[32:], uint64(len(note)), 8)
	le(ph[40:], uint64(len(note)), 8)
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, append(h, note...), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestIsGo: Go's build ID note (owner "Go", type 4) marks a Go program; other
// notes and files without notes do not.
func TestIsGo(t *testing.T) {
	dir := t.TempDir()
	// the note as Go writes it: owner "Go\0\0"
	if !IsGo(noteELF(t, dir, "go", "Go\x00", 4)) {
		t.Error("a Go build ID note was not recognised")
	}
	if IsGo(noteELF(t, dir, "gnu", "GNU", 3)) || IsGo(noteELF(t, dir, "go1", "Go\x00", 1)) {
		t.Error("a GNU note, or another Go note type, counted as Go")
	}
	if IsGo(fakeELF(t, dir, "plain", 62)) {
		t.Error("an ELF without notes counted as Go")
	}
}

// TestEmulatorFor: auto runs a program of another architecture through the
// kernel's binfmt_misc handler when there is one, else box64 (with the store's
// libraries preferred) except Go programs, which go to qemu-user; each the
// other's fallback. emulator = qemu or box64 picks one. This machine's own
// programs and non-ELF files are never emulated.
func TestEmulatorFor(t *testing.T) {
	dir, root := t.TempDir(), t.TempDir()
	oldHost, oldLook, oldBinfmt := hostMachine, LookPath, BinfmtDir
	defer func() { hostMachine, LookPath, BinfmtDir = oldHost, oldLook, oldBinfmt }()
	hostMachine = 183 // an arm64 phone
	BinfmtDir = t.TempDir()
	installed := map[string]bool{}
	LookPath = func(n string) (string, error) {
		if installed[n] {
			return "/usr/bin/" + n, nil
		}
		return "", os.ErrNotExist
	}
	t.Setenv("BOX64_PREFER_EMULATED", "")
	os.Unsetenv("BOX64_PREFER_EMULATED")
	x86 := fakeELF(t, dir, "x86", 62)
	goProg := noteELF(t, dir, "goprog", "Go\x00", 4)
	native := fakeELF(t, dir, "native", 183)
	script := filepath.Join(dir, "script")
	os.WriteFile(script, []byte("#!/bin/sh\n"), 0o755)
	first := func(p, choice string) string {
		argv, _, ok := emulatorFor(p, root, choice)
		if !ok {
			return "none"
		}
		return filepath.Base(argv[0])
	}

	for _, p := range []string{native, script} {
		if _, _, ok := emulatorFor(p, root, ""); ok {
			t.Errorf("%s was emulated", p)
		}
	}
	if got := first(x86, ""); got != "none" {
		t.Errorf("with no emulator: %s", got)
	}
	installed["qemu-x86_64"] = true
	if got := first(x86, ""); got != "qemu-x86_64" {
		t.Errorf("auto, only qemu: %s", got)
	}
	installed["box64"] = true
	if got := first(x86, ""); got != "box64" {
		t.Errorf("auto, a C program: %s", got)
	}
	if got := first(goProg, ""); got != "qemu-x86_64" {
		t.Errorf("auto, a Go program: %s", got)
	}
	if _, env, _ := emulatorFor(x86, root, ""); !slicesHas(env, "BOX64_PREFER_EMULATED=1") {
		t.Errorf("box64 without the store's libraries preferred: %v", env)
	}
	if got := first(goProg, "box64"); got != "box64" {
		t.Errorf("emulator = box64: %s", got)
	}
	if got := first(x86, "qemu"); got != "qemu-x86_64" {
		t.Errorf("emulator = qemu: %s", got)
	}
	if argv, _, _ := emulatorFor(x86, root, "qemu"); len(argv) != 4 || argv[1] != "-L" || argv[2] != root {
		t.Errorf("qemu arguments: %v", argv)
	}
	if b, err := os.ReadFile(filepath.Join(root, "etc", "ld.so.preload")); err != nil || len(b) != 0 {
		t.Errorf("the store's empty ld.so.preload: %q %v", b, err)
	}
	delete(installed, "qemu-x86_64")
	if got := first(goProg, ""); got != "box64" {
		t.Errorf("auto, a Go program without qemu: %s", got)
	}
	if got := first(x86, "qemu"); got != "none" {
		t.Errorf("emulator = qemu without qemu: %s", got)
	}
	// the kernel's handler (box64's binfmt line) comes first in auto
	os.WriteFile(filepath.Join(BinfmtDir, "x86"), []byte("enabled\ninterpreter /usr/local/sbin/lpm-binfmt\nflags: F\noffset 0\n"+
		"magic 7f454c4602010100000000000000000002003e00\nmask ffffffffffffff00000000fffffffffffeffffff\n"), 0o644)
	if argv, env, _ := emulatorFor(goProg, root, ""); len(argv) != 1 || argv[0] != goProg || !slicesHas(env, "QEMU_LD_PREFIX="+root) {
		t.Errorf("binfmt handler: %v %v", argv, env)
	}
	// a disabled handler does not count
	os.WriteFile(filepath.Join(BinfmtDir, "x86"), []byte("disabled\noffset 0\nmagic 7f454c4602010100000000000000000002003e00\n"), 0o644)
	if got := first(x86, ""); got != "box64" {
		t.Errorf("disabled binfmt handler used: %s", got)
	}
}

func slicesHas(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// TestRunpathDirs: a store library's own search path (RUNPATH /usr/lib/sub,
// as Alpine's libpulse has /usr/lib/pulseaudio) is a directory inside the
// store in the direct runtime's library path; the scan is cached and redone
// when the library directories change.
func TestRunpathDirs(t *testing.T) {
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Skip("needs cc")
	}
	root := t.TempDir()
	lib := filepath.Join(root, "usr", "lib")
	os.MkdirAll(filepath.Join(lib, "sub"), 0o755)
	src := filepath.Join(t.TempDir(), "a.c")
	os.WriteFile(src, []byte("int a(void){return 1;}\n"), 0o644)
	if out, err := exec.Command(cc, "-shared", "-fPIC", "-o", filepath.Join(lib, "liba.so.1"), src, "-Wl,--enable-new-dtags,-rpath,/usr/lib/sub").CombinedOutput(); err != nil {
		t.Skipf("cc: %v %s", err, out)
	}
	want := filepath.Join(root, "usr", "lib", "sub")
	has := func(dirs []string) bool {
		for _, d := range dirs {
			if d == want {
				return true
			}
		}
		return false
	}
	if dirs := LibDirs(root); !has(dirs) {
		t.Fatalf("RUNPATH directory missing: %v", dirs)
	}
	if _, err := os.Stat(filepath.Join(root, ".lpm-runpaths")); err != nil {
		t.Errorf("no cache: %v", err)
	}
	if dirs := LibDirs(root); !has(dirs) {
		t.Errorf("from the cache: %v", dirs)
	}
	// the library goes away: the directory times change and the scan is redone
	os.Remove(filepath.Join(lib, "liba.so.1"))
	if dirs := LibDirs(root); has(dirs) {
		t.Errorf("stale cache after the library was removed: %v", dirs)
	}
}

func TestDirectGGML(t *testing.T) {
	t.Setenv("GGML_BACKEND_PATH", "")
	os.Unsetenv("GGML_BACKEND_PATH")
	root := t.TempDir()
	info := filepath.Join(t.TempDir(), "cpuinfo")
	old := CPUInfoPath
	CPUInfoPath = info
	defer func() { CPUInfoPath = old }()
	write := func(p, data string, mode os.FileMode) {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, "usr/bin/prog"), "#!/bin/sh\n", 0o755)
	get := func() string {
		cmd, err := Command(Direct, Spec{Root: root, Argv: []string{"prog"}})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range cmd.Env {
			if strings.HasPrefix(e, "GGML_BACKEND_PATH=") {
				return strings.TrimPrefix(e, "GGML_BACKEND_PATH=")
			}
		}
		return ""
	}
	if v := get(); v != "" {
		t.Errorf("no ggml in the store: got %q", v)
	}
	lib := filepath.Join(root, "usr/lib")
	for _, v := range []string{"armv8.0_1", "armv8.2_1", "armv8.2_2", "armv8.2_3", "armv8.6_1", "armv9.2_2"} {
		write(filepath.Join(lib, "libggml-cpu-"+v+".so"), "", 0o644)
	}
	// a big.LITTLE phone (Cortex-A55 + A78): dot product and fp16 on every core,
	// i8mm only on the big ones, no SVE
	write(info, "processor\t: 0\nFeatures\t: fp asimd aes asimdhp asimddp\n\n"+
		"processor\t: 4\nFeatures\t: fp asimd aes asimdhp asimddp i8mm\n", 0o644)
	if v, want := get(), filepath.Join(lib, "libggml-cpu-armv8.2_2.so"); v != want {
		t.Errorf("got %q, want %q", v, want)
	}
	write(info, "Features\t: fp asimd\n", 0o644)
	if v, want := get(), filepath.Join(lib, "libggml-cpu-armv8.0_1.so"); v != want {
		t.Errorf("plain CPU: got %q, want %q", v, want)
	}
	write(info, "Features\t: fp asimd asimdhp asimddp sve i8mm sve2 sme\n", 0o644)
	if v, want := get(), filepath.Join(lib, "libggml-cpu-armv9.2_2.so"); v != want {
		t.Errorf("all features: got %q, want %q", v, want)
	}
	t.Setenv("GGML_BACKEND_PATH", "/mine.so")
	if v := get(); v != "/mine.so" {
		t.Errorf("the caller's choice: got %q", v)
	}
	os.Unsetenv("GGML_BACKEND_PATH")
	write(filepath.Join(lib, "libggml-cpu.so"), "", 0o644)
	if v, want := get(), filepath.Join(lib, "libggml-cpu.so"); v != want {
		t.Errorf("a build without variants: got %q, want %q", v, want)
	}
}

func TestDirectTessdata(t *testing.T) {
	t.Setenv("TESSDATA_PREFIX", "")
	os.Unsetenv("TESSDATA_PREFIX")
	root := t.TempDir()
	write := func(p string, mode os.FileMode) {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, "usr/bin/prog"), 0o755)
	get := func() string {
		cmd, err := Command(Direct, Spec{Root: root, Argv: []string{"prog"}})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range cmd.Env {
			if strings.HasPrefix(e, "TESSDATA_PREFIX=") {
				return strings.TrimPrefix(e, "TESSDATA_PREFIX=")
			}
		}
		return ""
	}
	if v := get(); v != "" {
		t.Errorf("no tessdata in the store: got %q", v)
	}
	if err := os.MkdirAll(filepath.Join(root, "usr/share/tessdata/configs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if v := get(); v != "" {
		t.Errorf("no language data yet: got %q", v)
	}
	write(filepath.Join(root, "usr/share/tessdata/pol.traineddata"), 0o644)
	td, _ := Which(root, "/usr/share/tessdata")
	if v := get(); v != td {
		t.Errorf("got %q, want %q", v, td)
	}
	t.Setenv("TESSDATA_PREFIX", "/mine")
	if v := get(); v != "/mine" {
		t.Errorf("the caller's choice: got %q", v)
	}
}
