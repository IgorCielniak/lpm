package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/IgorCielniak/getod/internal/config"
	"github.com/IgorCielniak/getod/internal/db"
	"github.com/IgorCielniak/getod/internal/store"
	"github.com/IgorCielniak/getod/internal/ui"
)

func writeHook(t *testing.T, dir, name, body string) {
	t.Helper()
	os.MkdirAll(dir, 0o755)
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestHooks(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "log")
	writeHook(t, dir, "20-second", `echo "2 $GETOD_HOOK $GETOD_STORE $GETOD_OP" >> `+out+"\n")
	writeHook(t, dir, "10-first", `cat >> `+out+`; echo >> `+out+`; echo "1 $GETOD_HOOK" >> `+out+"\n")
	os.WriteFile(filepath.Join(dir, "30-not-executable"), []byte("#!/bin/sh\nexit 1\n"), 0o644)
	writeHook(t, dir, ".hidden", "exit 1\n")
	tx := &store.Tx{Store: "alpine", Op: "install", Changes: []store.Change{{Name: "jq", To: "1.8"}}}
	if err := runHooks(dir, "pre", nil, tx); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(out)
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 3 || !strings.Contains(lines[0], `"changes":[{"name":"jq","to":"1.8"}]`) ||
		lines[1] != "1 pre" || lines[2] != "2 pre alpine install" {
		t.Errorf("hook output:\n%s", b)
	}
	writeHook(t, dir, "15-fail", "echo nope >&2; exit 3\n")
	err := runHooks(dir, "pre", nil, tx)
	if err == nil || !strings.Contains(err.Error(), "15-fail") || !strings.Contains(err.Error(), "aborted") {
		t.Errorf("failing pre hook: %v", err)
	}
	t.Setenv("GETOD_HOOK_TIMEOUT", "1")
	os.Remove(filepath.Join(dir, "15-fail"))
	writeHook(t, dir, "16-slow", "sleep 5\n")
	if err := runHooks(dir, "post", nil, tx); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Errorf("slow hook: %v", err)
	}
	if err := runHooks(filepath.Join(dir, "missing"), "pre", nil, tx); err != nil {
		t.Errorf("missing dir: %v", err)
	}
}

func TestApplyGlobalFlags(t *testing.T) {
	defer func(c, y, q bool) { ui.Color, ui.Yes, ui.Quiet = c, y, q }(ui.Color, ui.Yes, ui.Quiet)
	t.Setenv("NO_COLOR", "1")
	t.Setenv("GETOD_YES", "")
	for _, c := range []struct {
		args      []string
		color, ok bool
	}{
		{[]string{"--color=always"}, true, true},
		{[]string{"--color", "always", "x"}, true, true},
		{[]string{"--color=never"}, false, true},
		{[]string{"--color=auto"}, false, true}, // NO_COLOR, and not a terminal
		{[]string{"--color=sometimes"}, false, false},
	} {
		ui.Color = !c.color
		fl, err := parseFlags(c.args, false)
		if err != nil {
			t.Fatal(err)
		}
		err = applyGlobalFlags(fl)
		if (err == nil) != c.ok || (c.ok && ui.Color != c.color) {
			t.Errorf("%v: color=%v err=%v", c.args, ui.Color, err)
		}
	}
	ui.Yes = false
	t.Setenv("GETOD_YES", "1")
	fl, _ := parseFlags([]string{"--json"}, false)
	applyGlobalFlags(fl)
	if !ui.Yes || !ui.Quiet {
		t.Errorf("GETOD_YES / --json: yes=%v quiet=%v", ui.Yes, ui.Quiet)
	}
}

func TestCompletions(t *testing.T) {
	root := t.TempDir()
	paths := config.Paths{Config: filepath.Join(root, "etc"), Data: filepath.Join(root, "data"), Cache: filepath.Join(root, "cache"), Bin: filepath.Join(root, "bin")}
	os.MkdirAll(paths.StoreDir("alpine"), 0o755)
	os.WriteFile(filepath.Join(paths.StoreDir("alpine"), "installed.tsv"), []byte("jq\t1.8\te\noniguruma\t6.9\td\n"), 0o644)
	a := &App{Cfg: &config.Config{Paths: paths, Sources: []*config.Source{
		{Name: "alpine", Backend: "apk", Enabled: true}, {Name: "arch", Backend: "pacman", Enabled: true}}},
		Global: &db.Global{Shims: map[string]*db.Shim{"jq": {Name: "jq", Source: "alpine", Package: "jq"}}, Programs: map[string]*db.Program{}}}
	for _, c := range []struct {
		words []string
		want  []string
	}{
		{[]string{"ins"}, []string{"install"}},
		{[]string{"remove", ""}, []string{"alpine:", "jq", "oniguruma"}},
		{[]string{"remove", "alpine:o"}, []string{"alpine:oniguruma"}},
		{[]string{"update", "a"}, []string{"alpine", "arch"}},
		{[]string{"sources", "en"}, []string{"enable"}},
		{[]string{"completion", "f"}, []string{"fish"}},
		{[]string{"list", "-s", "ar"}, []string{"arch"}},
		{[]string{"sbom", "--format", ""}, []string{"spdx", "cyclonedx"}},
		{[]string{"run", "j"}, []string{"jq"}},
		{[]string{"install", "ar"}, []string{"arch:"}},
	} {
		if got := completions(a, c.words); !reflect.DeepEqual(got, c.want) {
			t.Errorf("completions(%q) = %q, want %q", c.words, got, c.want)
		}
	}
	flags := completions(a, []string{"search", "--ex"})
	if !reflect.DeepEqual(flags, []string{"--exact"}) {
		t.Errorf("flags: %q", flags)
	}
	for _, sh := range []string{"bash", "zsh", "fish"} {
		s, err := completionScript(sh)
		if err != nil || !strings.Contains(s, "__complete") {
			t.Errorf("%s script: %v", sh, err)
		}
	}
}

func TestEnsurePathRC(t *testing.T) {
	home := t.TempDir()
	os.WriteFile(filepath.Join(home, ".bashrc"), []byte("# mine"), 0o644)
	os.MkdirAll(filepath.Join(home, ".config/fish"), 0o755)
	changed, err := ensurePathRC(home, "/opt/getod bin")
	if err != nil || len(changed) != 2 {
		t.Fatalf("changed %v, %v", changed, err)
	}
	b, _ := os.ReadFile(filepath.Join(home, ".bashrc"))
	if !strings.HasPrefix(string(b), "# mine\n") || !strings.Contains(string(b), `export PATH='/opt/getod bin':"$PATH"`) {
		t.Errorf(".bashrc: %s", b)
	}
	if _, err := os.Stat(filepath.Join(home, ".zshrc")); err == nil {
		t.Error("created .zshrc")
	}
	if again, _ := ensurePathRC(home, "/opt/getod bin"); len(again) != 0 {
		t.Errorf("not idempotent: %v", again)
	}
}

func TestAutoupdateUnits(t *testing.T) {
	svc, tmr := autoupdateUnits("/opt/my getod/getod", "/tmp/r", "hourly")
	if !strings.Contains(svc, `ExecStart="/opt/my getod/getod" update -q`) || !strings.Contains(svc, "Environment=GETOD_ROOT=/tmp/r") {
		t.Errorf("service:\n%s", svc)
	}
	if !strings.Contains(tmr, "OnCalendar=hourly") || !strings.Contains(tmr, "WantedBy=timers.target") {
		t.Errorf("timer:\n%s", tmr)
	}
	if l := cronLine("/usr/bin/getod", "", "weekly"); l != "17 4 * * 0 '/usr/bin/getod' update -q" {
		t.Errorf("cron: %s", l)
	}
}

func TestStaleTemp(t *testing.T) {
	if staleTemp("db.json.tmp1") { // pid 1 is alive
		t.Error("pid 1 considered stale")
	}
	if !staleTemp("db.json.tmp999999999") || !staleTemp("details.gob.tmp") || staleTemp("x.tmpl") {
		t.Error("staleTemp")
	}
}
