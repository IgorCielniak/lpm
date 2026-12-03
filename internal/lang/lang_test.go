package lang

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	for spec, want := range map[string]string{
		"pip:httpie":            "pip httpie ",
		"pip:black@24.1.0":      "pip black 24.1.0",
		"pip:zope.interface":    "pip zope.interface ",
		"npm:prettier":          "npm prettier ",
		"npm:@scope/tool":       "npm @scope/tool ",
		"npm:@scope/tool@1.2.3": "npm @scope/tool 1.2.3",
		"cargo:ripgrep@14.1.0":  "cargo ripgrep 14.1.0",
	} {
		k, n, v, ok := Parse(spec)
		if got := k + " " + n + " " + v; !ok || got != want {
			t.Errorf("%s: %q %v, want %q", spec, got, ok, want)
		}
	}
	for _, bad := range []string{"pip:", "pip:a b", "pip:x';rm -rf /", "pip:x$(id)", "npm:../x", "npm:Upper",
		"cargo:1abc", "pip:x@1;id", "pip:x@", "cargo:a/b", "pip:-x", "apk:x", "pip:x[extra]"} {
		if _, _, _, ok := Parse(bad); ok {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestLatest(t *testing.T) {
	replies := map[string]string{
		PyPI + "/httpie/json": `{"info":{"name":"httpie","version":"3.2.4","summary":"HTTP client","license":"BSD",
			"home_page":"","project_urls":{"Homepage":"https://httpie.io"}}}`,
		NPM + "/@scope%2Ftool/latest": `{"version":"1.2.3","description":"a tool","license":"MIT","homepage":"https://x"}`,
		CratesIO + "/ripgrep":         `{"crate":{"max_stable_version":"14.1.1","max_version":"15.0.0-beta","description":" grep \n","repository":"https://github.com/BurntSushi/ripgrep"},"versions":[{"num":"15.0.0-beta","license":"MIT"},{"num":"14.1.1","license":"Unlicense OR MIT"}]}`,
		PyPI + "/evil/json":           `{"info":{"version":"1.0; rm -rf /"}}`,
	}
	get := func(_ context.Context, url string, _ map[string]string) ([]byte, error) {
		if r, ok := replies[url]; ok {
			return []byte(r), nil
		}
		return nil, errors.New("404 " + url)
	}
	for _, c := range []struct{ kind, name, want string }{
		{"pip", "httpie", "3.2.4|HTTP client|BSD|https://httpie.io"},
		{"npm", "@scope/tool", "1.2.3|a tool|MIT|https://x"},
		{"cargo", "ripgrep", "14.1.1|grep|Unlicense OR MIT|https://github.com/BurntSushi/ripgrep"},
	} {
		i, err := Latest(context.Background(), get, c.kind, c.name)
		if err != nil {
			t.Fatalf("%s:%s: %v", c.kind, c.name, err)
		}
		if got := strings.Join([]string{i.Version, i.Description, i.License, i.Homepage}, "|"); got != c.want {
			t.Errorf("%s:%s: %s, want %s", c.kind, c.name, got, c.want)
		}
	}
	if _, err := Latest(context.Background(), get, "pip", "evil"); err == nil {
		t.Error("a version with shell syntax was accepted")
	}
}

func TestSteps(t *testing.T) {
	pip := Steps("pip", "httpie", "3.2.4")
	for _, want := range []string{"V=/opt/lpm-lang/pip/httpie-3.2.4", `python3 -m venv "$V"`, `'httpie==3.2.4'`, `mv "$V" "$DESTDIR/opt/lpm-lang/pip/"`} {
		if !strings.Contains(pip, want) {
			t.Errorf("pip steps lack %q:\n%s", want, pip)
		}
	}
	if s := Steps("npm", "@scope/tool", "1.2.3"); !strings.Contains(s, `--prefix "$DESTDIR$PREFIX"`) || !strings.Contains(s, `'@scope/tool@1.2.3'`) {
		t.Errorf("npm steps:\n%s", s)
	}
	if s := Steps("cargo", "ripgrep", "14.1.1"); !strings.Contains(s, `--root "$DESTDIR$PREFIX" --version '=14.1.1' 'ripgrep'`) {
		t.Errorf("cargo steps:\n%s", s)
	}
}
