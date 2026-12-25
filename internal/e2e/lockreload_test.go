package e2e

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/IgorCielniak/lpm/internal/arch"
	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/db"
)

// TestLockReloadsState: a command that waits for lpm's lock works from the
// state as it is when it gets the lock: what another lpm saved meanwhile (a
// long build's exported commands) is kept, not overwritten by the copy read
// before waiting (box64's commands lost their records that way).
func TestLockReloadsState(t *testing.T) {
	e := newEnv(t)
	rdir := filepath.Join(e.Root, "etc", "recipes", "hello")
	os.MkdirAll(rdir, 0o755)
	p := filepath.Join(e.Root, "dl", "hello-1.0")
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.WriteFile(p, helloBin["1.0"], 0o755)
	sum := sha256.Sum256(helloBin["1.0"])
	os.WriteFile(filepath.Join(rdir, "recipe.toml"), []byte(`version = "1.0"
source = "https://example.invalid/hello-other"
sha256 = "`+strings.Repeat("a", 64)+`"
program = "hello"

[arch]
`+string(arch.Host())+` = ["https://example.invalid/hello", "`+hex.EncodeToString(sum[:])+`", "`+p+`"]
`), 0o644)
	t.Setenv("LPM_ROOT", e.Root)
	paths := config.DefaultPaths()

	lock, err := db.Acquire(paths.LockFile(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(lpmBin, "install", "recipe:hello", "-y")
	cmd.Env, cmd.Dir = e.vars, e.Home
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1500 * time.Millisecond) // it has read the state and waits for the lock
	g, err := db.LoadGlobal(paths.DBFile())
	if err != nil {
		t.Fatal(err)
	}
	g.Shims["other-cmd"] = &db.Shim{Name: "other-cmd", Source: "other", Package: "other", Target: "other-cmd"}
	if err := db.Save(paths.DBFile(), g); err != nil {
		t.Fatal(err)
	}
	lock.Release()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("lpm install: %v\n%s", err, out.String())
	}
	g, _ = db.LoadGlobal(paths.DBFile())
	if g.Shims["other-cmd"] == nil {
		t.Errorf("the record saved while lpm install waited for the lock is gone\n%s", out.String())
	}
	if g.Programs["recipe:hello"] == nil {
		t.Errorf("lpm install's own record is missing\n%s", out.String())
	}
}
