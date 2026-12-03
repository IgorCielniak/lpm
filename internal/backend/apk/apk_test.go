package apk

import (
	"testing"

	"github.com/IgorCielniak/getod/internal/version"
)

const index = `C:Q1hdFnL1rlZ5ijVYyBcP1yMkI0q2Y=
P:jq
V:1.8.2-r0
A:x86_64
S:155000
I:300000
T:JSON processor
U:https://jqlang.org
L:MIT
o:jq
D:so:libc.musl-x86_64.so.1 so:libonig.so.5 !jq-old oniguruma>=6.9
p:cmd:jq=1.8.2-r0

P:musl
V:1.2.6-r3
A:x86_64
p:so:libc.musl-x86_64.so.1=1
`

func TestParseIndexText(t *testing.T) {
	ps := ParseIndexText(index)
	if len(ps) != 2 {
		t.Fatalf("got %d", len(ps))
	}
	jq := ps[0]
	if jq.Name != "jq" || jq.Version != "1.8.2-r0" || jq.Filename != "jq-1.8.2-r0.apk" {
		t.Fatalf("%+v", jq)
	}
	if jq.Checksum != "apkq1:85d1672f5ae56798a3558c8170fd72324234ab66" {
		t.Errorf("checksum %s", jq.Checksum)
	}
	if len(jq.Depends) != 3 || jq.Depends[2][0].Op != version.GE {
		t.Errorf("depends %v", jq.Depends)
	}
	if len(jq.Conflicts) != 1 || jq.Conflicts[0].Name != "jq-old" {
		t.Errorf("conflicts %v", jq.Conflicts)
	}
	if jq.Provides[0].Name != "cmd:jq" || jq.Provides[0].Version != "1.8.2-r0" {
		t.Errorf("provides %v", jq.Provides)
	}
	if ps[1].Provides[0].Name != "so:libc.musl-x86_64.so.1" {
		t.Errorf("so provides %v", ps[1].Provides)
	}
}
