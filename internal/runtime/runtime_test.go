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

// TestEmulatorFor: a program of another architecture runs through an
// emulator. auto: qemu-user (the store's whole userland) when installed, else
// the kernel's binfmt_misc handler (the program itself, the store's libraries
// in the environment), else box64. box64: never qemu. qemu: only qemu. This
// machine's programs and non-ELF files never.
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
	x86 := fakeELF(t, dir, "x86", 62)
	native := fakeELF(t, dir, "native", 183)
	script := filepath.Join(dir, "script")
	os.WriteFile(script, []byte("#!/bin/sh\n"), 0o755)

	for _, p := range []string{native, script} {
		if _, _, ok := emulatorFor(p, root, ""); ok {
			t.Errorf("%s was emulated", p)
		}
	}
	if _, _, ok := emulatorFor(x86, root, ""); ok {
		t.Error("emulated with no emulator installed")
	}
	installed["box64"] = true
	if argv, env, ok := emulatorFor(x86, root, ""); !ok || len(argv) != 2 || argv[0] != "/usr/bin/box64" || !strings.HasPrefix(env[0], "BOX64_LD_LIBRARY_PATH=") {
		t.Errorf("box64: %v %v %v", argv, env, ok)
	}
	os.WriteFile(filepath.Join(BinfmtDir, "box64"), []byte("enabled\ninterpreter /x/box64\nflags: F\noffset 0\n"+
		"magic 7f454c4602010100000000000000000002003e00\nmask ffffffffffffff00000000fffffffffffeffffff\n"), 0o644)
	if argv, env, ok := emulatorFor(x86, root, ""); !ok || len(argv) != 1 || argv[0] != x86 || !slicesHas(env, "QEMU_LD_PREFIX="+root) {
		t.Errorf("binfmt: %v %v %v", argv, env, ok)
	}
	installed["qemu-x86_64"] = true
	argv, _, ok := emulatorFor(x86, root, "")
	if !ok || argv[0] != "/usr/bin/qemu-x86_64" || argv[1] != "-L" || argv[2] != root || argv[3] != x86 {
		t.Errorf("auto with qemu: %v %v", argv, ok)
	}
	if b, err := os.ReadFile(filepath.Join(root, "etc", "ld.so.preload")); err != nil || len(b) != 0 {
		t.Errorf("the store's empty ld.so.preload: %q %v", b, err)
	}
	if argv, _, _ := emulatorFor(x86, root, "box64"); len(argv) != 1 || argv[0] != x86 {
		t.Errorf("emulator = box64 (binfmt handler): %v", argv)
	}
	os.Remove(filepath.Join(BinfmtDir, "box64"))
	if argv, _, _ := emulatorFor(x86, root, "box64"); argv[0] != "/usr/bin/box64" {
		t.Errorf("emulator = box64: %v", argv)
	}
	delete(installed, "qemu-x86_64")
	if _, _, ok := emulatorFor(x86, root, "qemu"); ok {
		t.Error("emulator = qemu without qemu fell back to box64")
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
