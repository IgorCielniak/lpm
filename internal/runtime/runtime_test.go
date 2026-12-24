package runtime

import (
	"os"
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
// emulator: itself when the kernel has a binfmt_misc handler for it (with the
// store's libraries for box64 and qemu-user in the environment), else box64
// for x86-64, else qemu-user; this machine's programs and non-ELF files never.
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

	if _, _, ok := emulatorFor(native, root); ok {
		t.Error("this machine's program was emulated")
	}
	if _, _, ok := emulatorFor(script, root); ok {
		t.Error("a script was emulated")
	}
	if _, _, ok := emulatorFor(x86, root); ok {
		t.Error("emulated with no emulator installed")
	}
	installed["qemu-x86_64-static"] = true
	if argv, _, ok := emulatorFor(x86, root); !ok || argv[0] != "/usr/bin/qemu-x86_64-static" || argv[1] != "-L" || argv[2] != root || argv[3] != x86 {
		t.Errorf("qemu: %v %v", argv, ok)
	}
	installed["box64"] = true
	argv, env, ok := emulatorFor(x86, root)
	if !ok || len(argv) != 2 || argv[0] != "/usr/bin/box64" || argv[1] != x86 || !strings.HasPrefix(env[0], "BOX64_LD_LIBRARY_PATH=") {
		t.Errorf("box64: %v %v %v", argv, env, ok)
	}
	// the kernel's handler (box64's own binfmt line)
	os.WriteFile(filepath.Join(BinfmtDir, "box64"), []byte("enabled\ninterpreter /x/box64\nflags: F\noffset 0\n"+
		"magic 7f454c4602010100000000000000000002003e00\nmask ffffffffffffff00000000fffffffffffeffffff\n"), 0o644)
	argv, env, ok = emulatorFor(x86, root)
	if !ok || len(argv) != 1 || argv[0] != x86 || !slicesHas(env, "QEMU_LD_PREFIX="+root) {
		t.Errorf("binfmt: %v %v %v", argv, env, ok)
	}
	// a disabled handler does not count
	os.WriteFile(filepath.Join(BinfmtDir, "box64"), []byte("disabled\noffset 0\nmagic 7f454c4602010100000000000000000002003e00\n"), 0o644)
	if argv, _, _ := emulatorFor(x86, root); argv[0] != "/usr/bin/box64" {
		t.Errorf("disabled binfmt handler used: %v", argv)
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
