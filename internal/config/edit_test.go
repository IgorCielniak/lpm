package config

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/IgorCielniak/getod/internal/arch"
)

const userFile = `# my getod config
# (hand edited)

[settings]
runtime = "auto"          # auto | bwrap | proot | direct
parallel = 6
# colours!
color = "auto"

[route]
force_native = [
  "nvidia*",   # drivers
  "linux",
]

# the main one
[[source]]
name = "alpine"
backend = "apk"
url = "https://dl-cdn.alpinelinux.org/alpine"
suite = "latest-stable"
components = ["main", "community"]
priority = 40

# mine
[[source]]
name = "custom"   # a comment
backend = "deb"
url = "https://example.org/debian"
priority = 10
`

func TestEditorSetKeepsComments(t *testing.T) {
	e := NewEditor(userFile)
	e.Set("settings", "runtime", `"bwrap"`)
	e.Set("settings", "offline", "true")
	e.Set("route", "force_native", `["a"]`)
	out := e.String()
	for _, want := range []string{
		"# my getod config\n# (hand edited)\n",
		`runtime = "bwrap"         # auto | bwrap | proot | direct`,
		"# colours!\ncolor = \"auto\"\noffline = true\n\n[route]",
		"force_native = [\"a\"]\n\n# the main one\n[[source]]",
		`name = "custom"   # a comment`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	// a no-op edit round trips byte for byte
	if got := NewEditor(userFile).String(); got != userFile {
		t.Errorf("round trip changed the text:\n%s", got)
	}
}

func TestEditorUnsetAndNewTable(t *testing.T) {
	e := NewEditor(userFile)
	if !e.Unset("settings", "parallel") || e.Unset("settings", "parallel") {
		t.Fatal("unset should report presence")
	}
	if !e.Unset("route", "force_native") {
		t.Fatal("multi-line unset")
	}
	e.Set("prefer", "g++", `"debian"`)
	e.Set("prefer", "htop", `"alpine"`)
	out := e.String()
	if strings.Contains(out, "parallel") || strings.Contains(out, "nvidia") {
		t.Errorf("not removed:\n%s", out)
	}
	if !strings.HasSuffix(out, "priority = 10\n\n[prefer]\n\"g++\" = \"debian\"\nhtop = \"alpine\"\n") {
		t.Errorf("prefer table:\n%s", out)
	}
	c := &Config{}
	if err := c.parse(out); err != nil {
		t.Fatal(err)
	}
	if c.Prefer["g++"] != "debian" || c.Prefer["htop"] != "alpine" {
		t.Errorf("prefer parsed as %v", c.Prefer)
	}
}

func TestEditorSources(t *testing.T) {
	e := NewEditor(userFile)
	if err := e.SetSource("custom", "priority", "99"); err != nil {
		t.Fatal(err)
	}
	if err := e.SetSource("alpine", "enabled", "false"); err != nil {
		t.Fatal(err)
	}
	if err := e.SetSource("nope", "enabled", "false"); err == nil {
		t.Fatal("unknown source accepted")
	}
	e.AddSource(&Source{Name: "bookworm", Backend: "deb", Flavor: "debian", URL: "https://deb.debian.org/debian",
		Suite: "bookworm", Components: []string{"main"}, Priority: 55, Enabled: true, Runtime: "auto", Verify: "strict"})
	c := &Config{}
	if err := c.parse(e.String()); err != nil {
		t.Fatal(err)
	}
	if len(c.Sources) != 3 || c.Source("custom").Priority != 99 || c.Source("alpine").Enabled ||
		c.Source("bookworm").Suite != "bookworm" || c.Source("alpine").Priority != 40 {
		t.Fatalf("sources: %+v %+v", c.Sources[0], c.Sources[1])
	}
	// removing the middle source keeps the neighbours' comments
	e = NewEditor(userFile)
	e.AddSource(&Source{Name: "x", Backend: "apk", URL: "u", Priority: 1, Enabled: true})
	if err := e.RemoveSource("alpine"); err != nil {
		t.Fatal(err)
	}
	out := e.String()
	if strings.Contains(out, "alpine") || strings.Contains(out, "# the main one") {
		t.Errorf("alpine not removed:\n%s", out)
	}
	if !strings.Contains(out, "  \"linux\",\n]\n\n# mine\n[[source]]\nname = \"custom\"") {
		t.Errorf("layout after removal:\n%s", out)
	}
	if err := e.RemoveSource("x"); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(e.String(), "priority = 10\n") {
		t.Errorf("trailing removal:\n%s", e.String())
	}
}

func TestConfigEdit(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GETOD_ROOT", dir)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	// the generated file mentions every setting
	data, _ := os.ReadFile(c.Paths.ConfigFile())
	for _, d := range SettingDefs {
		if !strings.Contains(string(data), "\n"+d.Key+" = ") {
			t.Errorf("default file lacks %s", d.Key)
		}
	}
	if err := c.Edit(func(e *Editor) error {
		e.Set("settings", "auto_update_age", `"7d"`)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if c.Settings.AutoUpdateAge != "7d" {
		t.Fatalf("not reloaded: %+v", c.Settings)
	}
	// invalid results are refused and the file is untouched
	before, _ := os.ReadFile(c.Paths.ConfigFile())
	if err := c.Edit(func(e *Editor) error {
		e.Set("settings", "timeout", `"soon"`)
		return nil
	}); err == nil {
		t.Fatal("bad duration accepted")
	}
	after, _ := os.ReadFile(c.Paths.ConfigFile())
	if string(before) != string(after) {
		t.Fatal("file changed by a refused edit")
	}
	if !c.FileSettings()["auto_update_age"] {
		t.Fatal("FileSettings")
	}
	c2, err := Load()
	if err != nil || c2.Settings.AutoUpdateAge != "7d" || len(c2.Sources) != len(DefaultSources(arch.Host(), false)) {
		t.Fatalf("reload: %v %+v", err, c2)
	}
}

func TestSettingLiterals(t *testing.T) {
	for _, tc := range []struct{ key, in, out string }{
		{"offline", "yes", "true"},
		{"parallel", "4", "4"},
		{"runtime", "proot", `"proot"`},
		{"proxy", "socks5://127.0.0.1:1080", `"socks5://127.0.0.1:1080"`},
		{"auto_update_age", "off", `""`},
		{"timeout", "15s", `"15s"`},
	} {
		got, err := LookupSetting(tc.key).Literal(tc.in)
		if err != nil || got != tc.out {
			t.Errorf("%s=%s: %q %v", tc.key, tc.in, got, err)
		}
	}
	for _, tc := range [][2]string{{"offline", "maybe"}, {"parallel", "0"}, {"runtime", "docker"},
		{"proxy", "ftp://x"}, {"timeout", "soon"}, {"retries", "-1"}} {
		if _, err := LookupSetting(tc[0]).Literal(tc[1]); err == nil {
			t.Errorf("%s=%s accepted", tc[0], tc[1])
		}
	}
	if d, _ := ParseDuration("1.5d"); d != 36*time.Hour {
		t.Errorf("1.5d = %v", d)
	}
	if d, _ := ParseDuration("2w"); d != 14*24*time.Hour {
		t.Errorf("2w = %v", d)
	}
}
