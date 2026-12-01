package export

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/db"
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

func TestHostCommandNotShadowed(t *testing.T) {
	host := t.TempDir()
	bin := t.TempDir()
	os.WriteFile(filepath.Join(host, "ls"), []byte("#!/bin/sh\n"), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+host)
	g := &db.Global{Shims: map[string]*db.Shim{}}
	p := config.Paths{Bin: bin}
	res := Shims(g, p, "arch", "coreutils", []string{"ls", "uniquecmd"}, false)
	if len(res.Created) != 1 || res.Created[0] != "uniquecmd" || res.Skipped["ls"] == "" {
		t.Fatalf("created %v skipped %v", res.Created, res.Skipped)
	}
	res = Shims(g, p, "arch", "coreutils", []string{"ls"}, true)
	if len(res.Created) != 1 {
		t.Fatalf("force should shadow: %v", res.Skipped)
	}
	if hostCommand("ls", bin) != filepath.Join(host, "ls") {
		t.Fatal("hostCommand")
	}
}
