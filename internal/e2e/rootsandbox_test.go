package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestRootSandbox runs the helper lpm uses for maintainer scripts under
// proot when it is real root, as fake root in a user namespace (with the
// namespaces lpm requests), and checks what a script can reach.
func TestRootSandbox(t *testing.T) {
	if err := exec.Command("unshare", "-r", "-m", "-p", "-f", "true").Run(); err != nil {
		t.Skip("user namespaces unavailable:", err)
	}
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "tmp"), 0o755)
	check := `
echo "root-mount: $(awk -v r="$ROOT" '$5 == r {print $6}' /proc/self/mountinfo)"
echo "slash-mount: $(awk '$5 == "/" {print $6}' /proc/self/mountinfo | tail -1)"
touch "$ROOT/written" && echo store-writable
echo "procs: $(ls /proc | grep -c '^[0-9]')"
echo "dev: $(ls /dev | tr '\n' ' ')"
(echo h > /proc/sysrq-trigger) 2>/dev/null && echo sysrq-WRITABLE
(echo 1 > /proc/sys/kernel/sysrq) 2>/dev/null && echo sysctl-WRITABLE
touch /dev/evil 2>/dev/null && echo dev-WRITABLE
grep -E '^(CapEff|CapBnd|NoNewPrivs)' /proc/self/status
echo "host: $(cat /proc/sys/kernel/hostname)"
`
	cmd := exec.Command("unshare", "-r", "-m", "-p", "-f", "--ipc", "--uts",
		lpmBin, "__root-sandbox", root, "--", "/bin/sh", "-c", check)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "ROOT=" + root}
	b, err := cmd.CombinedOutput()
	out := string(b)
	if err != nil {
		t.Fatalf("helper: %v\n%s", err, out)
	}
	t.Log(out)
	field := func(k string) string {
		for _, l := range strings.Split(out, "\n") {
			if v, ok := strings.CutPrefix(l, k); ok {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}
	if !strings.HasPrefix(field("root-mount:"), "rw") {
		t.Error("the store root is not writable")
	}
	if !strings.HasPrefix(field("slash-mount:"), "ro") {
		t.Error("/ is not read-only")
	}
	mustContain(t, out, "store-writable")
	for _, bad := range []string{"sysrq-WRITABLE", "sysctl-WRITABLE", "dev-WRITABLE"} {
		mustLack(t, out, bad)
	}
	if n := field("procs:"); n == "" || len(n) > 1 {
		t.Errorf("the script sees %s processes (want only its own)", n)
	}
	if dev := field("dev:"); strings.Contains(dev, "sda") || strings.Contains(dev, "mem") || !strings.Contains(dev, "null") {
		t.Errorf("/dev: %s", dev)
	}
	if field("NoNewPrivs:") != "1" {
		t.Error("no_new_privs is not set")
	}
	// only the kept capabilities: chown … setuid (0-7), net_bind_service
	// (10), sys_chroot (18), audit_write (29), setfcap (31)
	if c := field("CapBnd:"); c != "00000000a00404ff" {
		t.Errorf("bounding set %s", c)
	}
	if field("host:") != "lpm" {
		t.Error("the hostname is not private")
	}
}
