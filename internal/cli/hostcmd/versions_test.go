package hostcmd

import (
	"strings"
	"testing"
)

func TestInstalledVersion(t *testing.T) {
	h := func(ver, kind string) verHint { return verHint{ver, kind + ":" + ver, kind} }
	for _, c := range []struct {
		name, book string
		hints      []verHint
		want       string // "" none, "!" conflict
	}{
		{"pc and source agree", "2.88.3", []verHint{h("2.90.1", "pc"), h("2.90.1", "src")}, "2.90.1"},
		{"a .pc has the beginning", "3.14.7", []verHint{h("3.14", "pc"), h("3.14.7", "src")}, "3.14.7"},
		{"a library's own version (freetype2.pc)", "2.14.3", []verHint{h("26.7.20", "pc"), h("2.15.0", "src")}, "2.15.0"},
		{"libudev.pc of systemd", "261.2", []verHint{h("251", "pc"), h("261.2", "src")}, "261.2"},
		{"a .pc with the book's major", "2.8.7", []verHint{h("2.8.9", "pc")}, "2.8.9"},
		{"a .pc of another major only", "2.03.42", []verHint{h("1.02.218", "pc")}, ""},
		{"an old source file too", "21.1.24", []verHint{h("21.1.21", "src"), h("21.1.26", "src"), h("21.1.26", "pc")}, "21.1.26"},
		{"two source files", "21.1.24", []verHint{h("21.1.21", "src"), h("21.1.26", "src")}, "!"},
		{"doc directories disagree", "10.47", []verHint{h("10.47", "doc"), h("10.49", "doc"), h("10.49", "src")}, "!"},
		{"doc over a source file", "1.0", []verHint{h("1.1", "doc"), h("1.0", "src")}, "1.1"},
		{"nothing", "1.0", nil, ""},
	} {
		ver, _, conflict := installedVersion(c.hints, c.book)
		got := ver
		if len(conflict) > 0 {
			got = "!"
			if ver != "" {
				t.Errorf("%s: a version (%s) and a conflict (%s)", c.name, ver, strings.Join(conflict, "; "))
			}
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q (%v)", c.name, got, c.want, conflict)
		}
	}
}
