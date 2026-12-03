package solver

import (
	"testing"

	"github.com/IgorCielniak/getod/internal/pkg"
	"github.com/IgorCielniak/getod/internal/version"
)

func TestCheck(t *testing.T) {
	inst := map[string]*pkg.Package{}
	for _, s := range []string{
		"app 1; libfoo (>= 2), mail-transport-agent | sendmail, /bin/sh",
		"libfoo 1.5",
		"postfix 3; ; mail-transport-agent",
		"tool 1; ghost; ; app",
		"other 1; libfoo",
	} {
		p := mk(s)
		inst[p.Name] = p
	}
	unmet, conflicts := Check(version.Dpkg{}, inst, func(p string) bool { return p == "/bin/sh" })
	if len(unmet) != 2 {
		t.Fatalf("unmet: %+v", unmet)
	}
	if unmet[0].Package != "app" || unmet[0].Dep.String() != "libfoo>=2" || len(unmet[0].Near) != 1 || unmet[0].Near[0] != "libfoo 1.5" {
		t.Errorf("version mismatch not reported: %+v", unmet[0])
	}
	if unmet[1].Package != "tool" || unmet[1].Dep.String() != "ghost" || len(unmet[1].Near) != 0 {
		t.Errorf("missing dep not reported: %+v", unmet[1])
	}
	if len(conflicts) != 1 || conflicts[0].A != "tool" || conflicts[0].B != "app" {
		t.Errorf("conflicts: %+v", conflicts)
	}
	// without the file callback the /bin/sh dependency is unmet
	if unmet, _ := Check(version.Dpkg{}, inst, nil); len(unmet) != 3 {
		t.Errorf("file dependency: %+v", unmet)
	}
}
