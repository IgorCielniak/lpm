package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/IgorCielniak/getod/internal/config"
)

func TestApplyPrefer(t *testing.T) {
	cfg := &config.Config{Sources: []*config.Source{{Name: "alpine"}, {Name: "debian"}},
		Prefer: map[string]string{"python3": "debian", "htop": "native", "gone": "nosuch"}}
	for _, tc := range []struct {
		args        []string
		forceNative bool
		want        string
	}{
		{[]string{"python3"}, false, "debian"},
		{[]string{"alpine:python3"}, false, "alpine"}, // explicit source wins
		{[]string{"python3", "-s", "alpine"}, false, ""},
		{[]string{"python3"}, true, ""},
		{[]string{"htop"}, false, "native"},
		{[]string{"htop", "--foreign"}, false, ""},
		{[]string{"gone"}, false, ""},
		{[]string{"jq"}, false, ""},
	} {
		fl, err := parseFlags(tc.args, false)
		if err != nil {
			t.Fatal(err)
		}
		a := &App{Cfg: cfg, Opts: fl}
		sp, err := a.spec(fl.Pos[0])
		if err != nil {
			t.Fatal(err)
		}
		a.applyPrefer(&sp, tc.forceNative)
		if sp.Source != tc.want {
			t.Errorf("%v: source %q, want %q", tc.args, sp.Source, tc.want)
		}
	}
}

func TestNewFetchSettings(t *testing.T) {
	t.Setenv("GETOD_OFFLINE", "")
	cfg := &config.Config{Settings: config.DefaultSettings()}
	cfg.Settings.Retries = 1
	cfg.Settings.Timeout = "7s"
	fl, _ := parseFlags([]string{"--offline"}, false)
	f := newFetch(cfg, fl)
	if !f.Offline || f.Retries != 1 || f.StallTimeout != 7*time.Second {
		t.Fatalf("client: offline=%v retries=%d stall=%v", f.Offline, f.Retries, f.StallTimeout)
	}
	fl, _ = parseFlags(nil, false)
	if newFetch(cfg, fl).Offline {
		t.Fatal("offline without flag/setting")
	}
	t.Setenv("GETOD_OFFLINE", "1")
	if !newFetch(cfg, fl).Offline {
		t.Fatal("GETOD_OFFLINE ignored")
	}
}

func TestPluginsListed(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "getod-hello"), []byte("#!/bin/sh\n"), 0o755)
	os.WriteFile(filepath.Join(dir, "getod-noexec"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(dir, "getod-install"), []byte("#!/bin/sh\n"), 0o755) // builtins win
	t.Setenv("PATH", dir)
	ps := plugins()
	if len(ps) != 1 || ps["hello"] == "" {
		t.Fatalf("plugins = %v", ps)
	}
}

func TestProbeURLAndRank(t *testing.T) {
	apk := &config.Source{Name: "alpine", Backend: "apk", Suite: "v3.20", Components: []string{"main"}, Arch: "x86_64"}
	if u := probeURL(apk, "https://m/alpine"); u != "https://m/alpine/v3.20/main/x86_64/APKINDEX.tar.gz" {
		t.Errorf("apk: %s", u)
	}
	deb := &config.Source{Name: "debian", Backend: "deb", Suite: "trixie"}
	if u := probeURL(deb, "https://m/debian/"); u != "https://m/debian/dists/trixie/InRelease" {
		t.Errorf("deb: %s", u)
	}
	pac := &config.Source{Name: "arch", Backend: "pacman", Components: []string{"core"}, Arch: "x86_64"}
	if u := probeURL(pac, "https://m/{repo}/os/{arch}"); u != "https://m/core/os/x86_64/core.db" {
		t.Errorf("pacman: %s", u)
	}
	ps := []probe{{base: "a", dur: 300}, {base: "b", err: errors.New("x")}, {base: "c", dur: 100}, {base: "d", dur: 200}}
	got := ""
	for _, p := range rankProbes(ps) {
		got += p.base
	}
	if got != "cdab" {
		t.Errorf("rank = %s", got)
	}
}

func TestSourceLiteral(t *testing.T) {
	for _, tc := range [][3]string{
		{"priority", "70", "70"},
		{"components", "main, contrib", `["main", "contrib"]`},
		{"suite", "", ""},
		{"verify", "hash", `"hash"`},
		{"enabled", "no", "false"},
	} {
		got, err := sourceLiteral(tc[0], tc[1])
		if err != nil || got != tc[2] {
			t.Errorf("%s=%s: %q %v", tc[0], tc[1], got, err)
		}
	}
	for _, kv := range [][2]string{{"priority", "high"}, {"verify", "maybe"}, {"color", "x"}, {"url", ""}} {
		if _, err := sourceLiteral(kv[0], kv[1]); err == nil {
			t.Errorf("%s=%s accepted", kv[0], kv[1])
		}
	}
}

func TestHoistGlobalFlags(t *testing.T) {
	cases := map[string]string{
		"--color=never -y install jq": "install --color=never -y jq",
		"--color never doctor":        "doctor --color never",
		"-s alpine search jq":         "search -s alpine jq",
		"-v":                          "-v",
		"install -y jq":               "install -y jq",
		"-q run alpine:jq -c .":       "run -q alpine:jq -c .",
		"--offline install jq":        "install jq",
	}
	for in, want := range cases {
		if got := strings.Join(hoistGlobalFlags(strings.Fields(in)), " "); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}
