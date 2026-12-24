package runtime

import (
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
