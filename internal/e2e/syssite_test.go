package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestSysSite: lpm sys site tracks the machine's own files; secrets (by
// name, by mode, by content, by --secret) by checksum only. Each change
// is committed in /var/lib/lpm/site (files/ and MANIFEST) and pushed to
// the remote: never a secret's content nor its checksum. A change on disk
// is shown (exit 1) and accepted with update; forget leaves the file.
func TestSysSite(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	s := newSysEnv(t)
	files := map[string]struct {
		body string
		mode os.FileMode
	}{
		"etc/fstab":                    {"UUID=1 / btrfs defaults 0 0\n", 0o644},
		"etc/shadow":                   {"root:$6$HASHVALUE:1::::::\n", 0o644},  // its name
		"etc/dinit.d/wpa":              {"command = /usr/sbin/wpa\n", 0o600},    // its mode
		"etc/net.conf":                 {"ssid=home\npsk=PASSPHRASE1\n", 0o644}, // its content
		"etc/token":                    {"TOKENVALUE\n", 0o644},                 // --secret
		"etc/dinit.d/boot":             {"type = internal\n", 0o644},
		"etc/ssh/ssh_host_ed25519_key": {"-----BEGIN OPENSSH PRIVATE KEY-----\nKEYVALUE\n", 0o644},
	}
	for p, f := range files {
		full := filepath.Join(s.root, p)
		os.MkdirAll(filepath.Dir(full), 0o755)
		os.WriteFile(full, []byte(f.body), f.mode)
		os.Chmod(full, f.mode)
	}
	bare := filepath.Join(t.TempDir(), "site.git")
	if out, err := exec.Command("git", "init", "-q", "--bare", "-b", "main", bare).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	roots := []string{s.Root, s.root}
	dry := s.dryCheck("sys site", roots, "sys", "site", "add", "/etc/fstab", "/etc/shadow", "/etc/dinit.d", "/etc/net.conf", "/etc/ssh")
	mustContain(t, dry, "would track 6 files (4 secret)")
	mustContain(t, dry, "/etc/shadow (a secret: its name;")
	mustContain(t, dry, "/etc/dinit.d/wpa (a secret: not everyone may read it;")
	mustContain(t, dry, "/etc/net.conf (a secret: its content;")

	s.run("sys", "site", "remote", bare)
	out := s.run("sys", "site", "add", "/etc/fstab", "/etc/shadow", "/etc/dinit.d", "/etc/net.conf", "/etc/ssh")
	mustContain(t, out, "tracked 6 files (4 secret)")
	mustContain(t, out, "site files pushed to "+bare)
	out = s.run("sys", "site", "add", "--secret", "/etc/token")
	mustContain(t, out, "/etc/token (a secret: --secret;")

	// the copy, pushed: the plain files, every path, no secret
	clone := filepath.Join(t.TempDir(), "clone")
	if out, err := exec.Command("git", "clone", "-q", bare, clone).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if b, _ := os.ReadFile(filepath.Join(clone, "files/etc/fstab")); string(b) != files["etc/fstab"].body {
		t.Errorf("fstab in the copy: %q", b)
	}
	if _, err := os.Stat(filepath.Join(clone, "files/etc/dinit.d/boot")); err != nil {
		t.Error("dinit.d/boot not copied")
	}
	m, _ := os.ReadFile(filepath.Join(clone, "MANIFEST"))
	mustContain(t, string(m), "/etc/shadow\t0644\tsecret")
	mustContain(t, string(m), "/etc/token\t0644\tsecret")
	all, _ := exec.Command("git", "-C", clone, "log", "-p", "--all").CombinedOutput()
	leaks := []string{"HASHVALUE", "PASSPHRASE1", "TOKENVALUE", "KEYVALUE", "wpa\n"}
	for _, p := range []string{"etc/shadow", "etc/dinit.d/wpa", "etc/net.conf", "etc/token", "etc/ssh/ssh_host_ed25519_key"} {
		sum := sha256.Sum256([]byte(files[p].body)) // nor their checksums
		leaks = append(leaks, hex.EncodeToString(sum[:]))
	}
	for _, leak := range leaks {
		if strings.Contains(string(all), leak) {
			t.Errorf("the copy has a secret: %q", leak)
		}
	}
	tree, _ := exec.Command("git", "-C", clone, "ls-files").CombinedOutput()
	for _, f := range []string{"files/etc/shadow", "files/etc/net.conf", "files/etc/token", "files/etc/dinit.d/wpa", "files/etc/ssh/ssh_host_ed25519_key"} {
		if strings.Contains(string(tree), f+"\n") {
			t.Errorf("the copy has %s", f)
		}
	}
	// checksums of secrets stay on the machine, readable by root only: in
	// their own record; the manifest (everyone may read it) has none
	sec := filepath.Join(s.root, "var/lib/lpm/sys/secrets/site.json")
	if fi, err := os.Stat(sec); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the secrets' checksums: %v", err)
	}
	man := filepath.Join(s.root, "var/lib/lpm/sys/packages/site.json")
	if b, err := os.ReadFile(man); err != nil || secretSummed(b) {
		t.Errorf("the manifest has a secret's checksum (%v)", err)
	}
	txs, _ := filepath.Glob(filepath.Join(s.root, "var/lib/lpm/sys/tx/*/tx.json"))
	for _, tx := range txs {
		if fi, _ := os.Stat(tx); fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v", tx, fi.Mode())
		}
	}
	if len(txs) == 0 {
		t.Error("no transactions")
	}

	// a change: shown, then accepted (and pushed)
	os.WriteFile(filepath.Join(s.root, "etc/fstab"), []byte("UUID=2 / btrfs defaults 0 0\n"), 0o644)
	st, err := s.try("sys", "site")
	if err == nil {
		t.Errorf("a changed file: exit 0\n%s", st)
	}
	mustContain(t, st, "changed  /etc/fstab")
	mustContain(t, s.run("sys", "site", "update"), "update   /etc/fstab")
	if st, err := s.try("sys", "site"); err != nil {
		t.Errorf("after update: %v\n%s", err, st)
	}
	exec.Command("git", "-C", clone, "pull", "-q").Run()
	if b, _ := os.ReadFile(filepath.Join(clone, "files/etc/fstab")); !strings.Contains(string(b), "UUID=2") {
		t.Errorf("the update was not pushed: %q", b)
	}

	// forget: the file stays, the copy drops it
	mustContain(t, s.run("sys", "site", "forget", "/etc/dinit.d"), "no longer tracked: 2 files")
	if _, err := os.Stat(filepath.Join(s.root, "etc/dinit.d/boot")); err != nil {
		t.Error("forget removed the file")
	}
	exec.Command("git", "-C", clone, "pull", "-q").Run()
	if _, err := os.Stat(filepath.Join(clone, "files/etc/dinit.d/boot")); err == nil {
		t.Error("the copy still has a forgotten file")
	}
	if out, err := s.try("sys", "remove", "site", "-y"); err == nil {
		t.Errorf("the site files were removed:\n%s", out)
	}
	mustContain(t, s.run("sys", "owner", "/etc/fstab"), "/etc/fstab: site")
}

// secretSummed reports whether a manifest has a checksum for a secret entry.
func secretSummed(manifest []byte) bool {
	var p struct {
		Entries []struct {
			SHA256 string `json:"sha256"`
			Secret bool   `json:"secret"`
		} `json:"entries"`
	}
	if json.Unmarshal(manifest, &p) != nil {
		return true
	}
	for _, e := range p.Entries {
		if e.Secret && e.SHA256 != "" {
			return true
		}
	}
	return false
}
