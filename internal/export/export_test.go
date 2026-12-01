package export

import (
	"strings"
	"testing"
)

func TestRewriteDesktop(t *testing.T) {
	in := "[Desktop Entry]\nName=Foot\nExec=foot --server\nTryExec=foot\nDBusActivatable=true\n"
	out := rewriteDesktop(in, "/opt/my apps/lpm", "alpine")
	if !strings.Contains(out, `Exec="/opt/my apps/lpm" __exec alpine foot --server`) {
		t.Errorf("exec not rewritten/quoted:\n%s", out)
	}
	if strings.Contains(out, "TryExec") || !strings.Contains(out, "Name=Foot (alpine)") || !strings.Contains(out, "DBusActivatable=false") {
		t.Errorf("bad rewrite:\n%s", out)
	}
}

func TestCommands(t *testing.T) {
	got := Commands([]string{"usr/bin/jq", "usr/bin/sub/x", "usr/sbin/tool", "usr/lib/libjq.so", "bin/jq"})
	if strings.Join(got, ",") != "jq,tool" {
		t.Fatalf("%v", got)
	}
}

func TestShimScript(t *testing.T) {
	s := ShimScript("/a b/lpm", "arch", "jq", "it's")
	if !strings.Contains(s, `exec '/a b/lpm' __exec 'arch' 'it'\''s' "$@"`) {
		t.Fatalf("%s", s)
	}
}
