package store

import (
	"reflect"
	"testing"
)

func TestALPMHookMatching(t *testing.T) {
	h := parseALPMHook("ca", []byte(`[Trigger]
Operation = Install
Operation = Upgrade
Type = Path
Target = usr/share/ca-certificates/trust-source/*
Target = !usr/share/ca-certificates/trust-source/skip.crt

[Trigger]
Operation = Remove
Type = Package
Target = ca-*

[Action]
When = PostTransaction
Exec = /usr/bin/update-ca-trust
NeedsTargets
`))
	if !h.post || h.exec != "/usr/bin/update-ca-trust" || !h.needsTargets || len(h.triggers) != 2 {
		t.Fatalf("parsed %+v", h)
	}
	got := h.matches([]hookChange{
		{"ca-certificates", "Install", []string{"usr/share/ca-certificates/trust-source/a.crt", "usr/share/ca-certificates/trust-source/skip.crt", "usr/bin/x"}},
	})
	if !reflect.DeepEqual(got, []string{"usr/share/ca-certificates/trust-source/a.crt"}) {
		t.Fatalf("install: %v", got)
	}
	if got := h.matches([]hookChange{{"ca-certificates", "Remove", nil}}); !reflect.DeepEqual(got, []string{"ca-certificates"}) {
		t.Fatalf("remove: %v", got)
	}
	if got := h.matches([]hookChange{{"zlib", "Upgrade", []string{"usr/lib/libz.so"}}}); len(got) != 0 {
		t.Fatalf("unrelated: %v", got)
	}
	for exec, skip := range map[string]bool{"/usr/share/libalpm/scripts/systemd-hook sysusers": true, "/usr/bin/update-ca-trust": false, "/usr/bin/ldconfig -r .": true} {
		if skipHook(exec) != skip {
			t.Errorf("skipHook(%q) = %v", exec, !skip)
		}
	}
}
