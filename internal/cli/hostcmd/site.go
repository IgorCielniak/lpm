package hostcmd

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/IgorCielniak/lpm/internal/cli"
	"github.com/IgorCielniak/lpm/internal/sysstore"
	"github.com/IgorCielniak/lpm/internal/ui"
)

// siteName is the system package of the machine's own files.
const siteName = "site"

// secretNames are files that hold a secret whatever their mode: password
// hashes, private keys, Wi-Fi passphrases, disk keys.
var secretNames = []string{"/etc/shadow", "/etc/shadow-", "/etc/gshadow", "/etc/gshadow-", "/etc/ssh/ssh_host_*_key",
	"/etc/ssh/*_key", "/etc/wpa_supplicant*", "/etc/wpa_supplicant/*", "/etc/NetworkManager/system-connections/*",
	"/etc/iwd/*", "/var/lib/iwd/*", "/etc/cryptsetup-keys.d/*", "/etc/luks*/*", "*.key", "/etc/ppp/*-secrets"}

// secretContentRE: content that is a secret (a private key, a passphrase).
var secretContentRE = regexp.MustCompile(`(?im)(-----BEGIN [A-Z ]*PRIVATE KEY-----|^\s*(psk|passphrase|password|passwd|secret|wep_key\d)\s*=)`)

// secretWhy says why the file p of root holds a secret ("" when it does
// not seem to): its name, that not everyone may read it, its content.
func secretWhy(root, p string) string {
	for _, pat := range secretNames {
		target := p
		if !strings.HasPrefix(pat, "/") {
			target = path.Base(p)
		}
		if m, _ := path.Match(pat, target); m {
			return "its name"
		}
	}
	full := filepath.Join(root, p)
	fi, err := os.Lstat(full)
	if err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	if fi.Mode().Perm()&0o004 == 0 {
		return "not everyone may read it"
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return "it could not be read"
	}
	if secretContentRE.Match(data) {
		return "its content"
	}
	return ""
}

// sysSite is lpm sys site …: the machine's own files (configuration written
// for it) as the system package site, and as a git repository to keep a
// copy elsewhere; files with secrets are tracked by checksum only.
func (a app) sysSite(s *sysstore.Store, args []string, needRoot func() error) error {
	sub := "status"
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	repo := filepath.Join(s.Root, "var/lib/lpm/site")
	switch sub {
	case "status":
		return a.siteStatus(s, repo)
	case "add", "update":
		if sub == "add" && len(args) == 0 {
			return errors.New("usage: lpm sys site add PATH... [--secret]")
		}
		if sub == "update" {
			if len(args) > 0 {
				return errors.New("usage: lpm sys site update (records every tracked file as it is now)")
			}
			p, err := s.Load(siteName)
			if err != nil {
				return errors.New("nothing is tracked yet (lpm sys site add PATH...)")
			}
			for _, e := range p.Entries {
				args = append(args, e.Path)
			}
		}
		if err := needRoot(); err != nil {
			return err
		}
		release, err := a.LockState()
		if err != nil {
			return err
		}
		defer release()
		forced := a.Opts.Bool("secret")
		why := map[string]string{}
		secret := func(p string) bool {
			if forced {
				why[p] = "--secret"
			} else {
				why[p] = secretWhy(s.Root, p)
			}
			if old, err := s.Load(siteName); err == nil && why[p] == "" {
				for _, e := range old.Entries {
					if e.Path == p && e.Secret {
						why[p] = "tracked as a secret"
					}
				}
			}
			return why[p] != ""
		}
		rep, tx, err := s.Track(siteName, args, secret, a.Dry())
		if err != nil {
			return err
		}
		verb := map[bool]string{true: "would track", false: "tracked"}[a.Dry()]
		secrets := map[string]bool{}
		for _, p := range rep.Secret {
			secrets[p] = true
		}
		show := func(what string, ps []string) {
			for _, p := range ps {
				note := ""
				if secrets[p] {
					note = ui.Dim(" (a secret: " + why[p] + "; its checksum only, never copied)")
				}
				fmt.Printf("  %-8s %s%s\n", what, p, note)
			}
		}
		show("add", rep.Added)
		show("update", rep.Updated)
		for _, o := range rep.Owned {
			fmt.Printf("  %-8s %s %s\n", "skip", o, ui.Dim("(a package's)"))
		}
		for _, g := range rep.Generated {
			fmt.Printf("  %-8s %s %s\n", "skip", g, ui.Dim("(a trigger makes it: lpm sys triggers)"))
		}
		for _, m := range rep.Missing {
			fmt.Printf("  %-8s %s %s\n", "skip", m, ui.Dim("(not on this system)"))
		}
		if len(rep.Added)+len(rep.Updated) == 0 {
			ui.Info("nothing new to track (%s tracked already, unchanged)", ui.NOf(len(rep.Same), "file"))
			if len(rep.Owned)+len(rep.Missing) > 0 && sub == "add" {
				return &cli.ExitError{Code: 1}
			}
			return nil
		}
		ui.Info("%s %s (%d secret)", verb, ui.NOf(len(rep.Added)+len(rep.Updated), "file"), len(rep.Secret))
		if a.Dry() {
			return nil
		}
		ui.Info("transaction %s (lpm sys undo goes back)", tx.ID)
		return a.siteSync(s, repo, fmt.Sprintf("%s: %s", sub, siteSummary(rep.Added, rep.Updated)))
	case "forget":
		if len(args) == 0 {
			return errors.New("usage: lpm sys site forget PATH...")
		}
		if err := needRoot(); err != nil {
			return err
		}
		if a.Dry() {
			fmt.Printf("would stop tracking %s (the files stay)\n", strings.Join(args, " "))
			return nil
		}
		release, err := a.LockState()
		if err != nil {
			return err
		}
		defer release()
		gone, tx, err := s.Untrack(siteName, args)
		if err != nil {
			return err
		}
		for _, g := range gone {
			fmt.Printf("  forget   %s\n", g)
		}
		ui.Info("no longer tracked: %s (the files stay; transaction %s)", ui.NOf(len(gone), "file"), tx.ID)
		return a.siteSync(s, repo, "forget: "+siteSummary(gone, nil))
	case "sync":
		if err := needRoot(); err != nil {
			return err
		}
		if a.Dry() {
			fmt.Printf("would copy the tracked files (not the secrets) to %s, commit and push\n", repo)
			return nil
		}
		return a.siteSync(s, repo, "sync")
	case "remote":
		if len(args) != 1 {
			return errors.New("usage: lpm sys site remote URL [--key SSH-KEY]")
		}
		if err := needRoot(); err != nil {
			return err
		}
		if err := siteRepoInit(repo); err != nil {
			return err
		}
		if err := setGitRemote(repo, args[0], a.Opts.Value("key")); err != nil {
			return err
		}
		ui.Info("remote origin: %s (each change is pushed there; lpm sys site sync pushes now)", args[0])
		return nil
	}
	return fmt.Errorf("unknown subcommand %q (lpm sys site [status] | add PATH... [--secret] | update | forget PATH... | remote URL [--key KEY] | sync)", sub)
}

func siteSummary(a, b []string) string {
	all := append(append([]string{}, a...), b...)
	if len(all) <= 3 {
		return strings.Join(all, " ")
	}
	return strings.Join(all[:3], " ") + fmt.Sprintf(" and %d more", len(all)-3)
}

// siteStatus shows the tracked files that changed since they were recorded.
func (a app) siteStatus(s *sysstore.Store, repo string) error {
	p, err := s.Load(siteName)
	if err != nil {
		ui.Info("nothing is tracked yet: lpm sys site add PATH... (lpm sys unowned /etc lists candidates)")
		return nil
	}
	secret := 0
	for _, e := range p.Entries {
		if e.Secret {
			secret++
		}
	}
	fmt.Printf("%s tracked (%d secret, by checksum only), recorded %s\n", ui.NOf(len(p.Entries), "file"), secret, p.Version)
	probs, err := s.Verify(siteName)
	if err != nil {
		return err
	}
	for _, pr := range probs {
		what := pr.What
		if what == "config" {
			what = "changed" // a configuration file: fine for a package's, the point of the site's
		}
		fmt.Printf("  %-8s %s\n", what, pr.Path)
	}
	if top := recipeRepo(repo); top != "" {
		if r, _ := gitIn(top, "remote", "get-url", "origin"); r != "" {
			fmt.Printf("copy: %s → %s\n", repo, r)
		} else {
			fmt.Printf("copy: %s (no remote: lpm sys site remote URL)\n", repo)
		}
	}
	if len(probs) > 0 {
		ui.Info("%s changed since tracked: lpm sys site update records them as they are", ui.NOf(len(probs), "file"))
		return &cli.ExitError{Code: 1}
	}
	return nil
}

func siteRepoInit(repo string) error {
	if _, err := exec.LookPath("git"); err != nil {
		return errors.New("the copy of the site files needs git, which is not installed")
	}
	if recipeRepo(repo) == repo {
		return nil
	}
	if err := os.MkdirAll(repo, 0o700); err != nil {
		return err
	}
	_, err := gitIn(repo, "init", "-q", "-b", "main")
	return err
}

// siteSync copies the tracked files that are as recorded (not the secrets)
// to the repository below files/, with MANIFEST listing every tracked file
// (a secret's line names it only); commits, and pushes when it has a
// remote (git config lpm.autopush false turns that off).
func (a app) siteSync(s *sysstore.Store, repo, msg string) error {
	if _, err := exec.LookPath("git"); err != nil {
		ui.Info("git is not installed: no copy of the site files kept")
		return nil
	}
	if err := siteRepoInit(repo); err != nil {
		return err
	}
	p, err := s.Load(siteName)
	if err != nil && s.Installed(siteName) {
		return err
	}
	files := filepath.Join(repo, "files")
	want := map[string]bool{}
	var manifest bytes.Buffer
	manifest.WriteString("# the files of this machine lpm tracks (lpm sys site): path, mode, content\n")
	stale := 0
	if p != nil {
		for _, e := range p.Entries {
			content := e.SHA256
			switch {
			case e.Secret:
				content = "secret (its checksum is kept on the machine only)"
			case e.Type == "l":
				content = "-> " + e.Target
			}
			fmt.Fprintf(&manifest, "%s\t%04o\t%s\n", e.Path, e.Mode, content)
			if e.Secret {
				continue
			}
			want[e.Path] = true
			if err := siteCopy(s, e, filepath.Join(files, e.Path)); err != nil {
				if !errors.Is(err, errChanged) {
					return err
				}
				stale++
			}
		}
	}
	// what is not tracked any more (or became a secret) goes
	filepath.WalkDir(files, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(files, p)
		if !want["/"+filepath.ToSlash(rel)] {
			os.Remove(p)
		}
		return nil
	})
	if err := os.WriteFile(filepath.Join(repo, "MANIFEST"), manifest.Bytes(), 0o600); err != nil {
		return err
	}
	if _, err := gitIn(repo, "add", "-A"); err != nil {
		return err
	}
	if stale > 0 {
		ui.Info("%s changed since tracked: the copy keeps what was tracked (lpm sys site update)", ui.NOf(stale, "file"))
	}
	if _, err := gitIn(repo, "diff", "--cached", "--quiet"); err != nil {
		if _, err := gitIn(repo, append(identity(repo), "commit", "-q", "-m", "site: "+msg)...); err != nil {
			return err
		}
	}
	if _, err := gitIn(repo, "remote", "get-url", "origin"); err != nil {
		return nil
	}
	if v, _ := gitIn(repo, "config", "--bool", "lpm.autopush"); v == "false" {
		return nil
	}
	if _, err := gitIn(repo, "push", "-q", "origin", "HEAD:main"); err != nil {
		ui.Warn("pushing the site files failed: %v (lpm sys site sync)", err)
		return nil
	}
	ui.Info("site files pushed to %s", firstLine(mustGit(repo, "remote", "get-url", "origin")))
	return nil
}

var errChanged = errors.New("changed since tracked")

// siteCopy copies the tracked file e to dst when the disk has it as
// recorded (errChanged otherwise: dst keeps what it had).
func siteCopy(s *sysstore.Store, e sysstore.Entry, dst string) error {
	if ok, err := s.Same(e); err != nil || !ok {
		if err == nil {
			err = errChanged
		}
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	os.Remove(dst)
	if e.Type == "l" {
		return os.Symlink(e.Target, dst)
	}
	data, err := os.ReadFile(filepath.Join(s.Root, e.Path))
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, os.FileMode(e.Mode).Perm()&0o755|0o600)
}
