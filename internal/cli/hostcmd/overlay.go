package hostcmd

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/IgorCielniak/lpm/internal/build"
	"github.com/IgorCielniak/lpm/internal/ui"
)

// overlayStep is one block of shell commands run in the overlay namespace.
type overlayStep struct {
	Label string // for the progress line ("step 3")
	Root  bool   // as root; otherwise as the build user
	Cmd   string
}

// reinstallPrelude makes the books' install commands work over a system
// that has the package already (a rebuild, an upgrade, lpm sys adopt by
// building): ln replaces a link or file that is there (ln -sv flex
// /usr/bin/lex), mkdir accepts a directory that is there. Only the steps'
// own commands: make install and other programs are not affected.
const reinstallPrelude = `ln() { command ln -f "$@"; }
mkdir() { command mkdir -p "$@"; }
`

// runInOverlay runs steps one after another in a private mount namespace
// over an overlay of / whose writes land on a tmpfs: what the steps install
// is captured, not written to the system. /dev, /proc, /sys, /tmp and /home
// are the real ones, /run is empty, and work (the build tree) is bound in,
// so writes there are real. The working directory carries from one step to
// the next (the first starts in startDir). Root's steps run as root, the
// others as bu. It returns work/upper: a copy of what the steps wrote
// (overlay whiteouts mark deletions). The files in hide (system paths) are
// not there for the steps: a layer of whiteouts below the upper one, so
// what the steps make of them is captured even where a program leaves an
// existing file alone (ln -s, Perl's symlink); paths below a symlinked
// directory are left visible.
func runInOverlay(work, startDir string, steps []overlayStep, bu build.User, userEnv, rootEnv []string, hide []string) (string, error) {
	stepsDir := filepath.Join(work, "steps")
	if err := os.MkdirAll(stepsDir, 0o755); err != nil {
		return "", err
	}
	cwdFile := filepath.Join(work, "cwd")
	if err := os.WriteFile(cwdFile, []byte(startDir+"\n"), 0o644); err != nil {
		return "", err
	}
	if bu.Drop {
		if out, err := exec.Command("chown", "-R", fmt.Sprintf("%d:%d", bu.UID, bu.GID), "--", work).CombinedOutput(); err != nil {
			return "", fmt.Errorf("chown %s: %v: %s", work, err, out)
		}
	}
	// the layer is made in work and copied to the overlay's tmpfs: a layer
	// below / (the build tree in /var/tmp) overlaps it, and overlayfs refuses
	hideDir, lower := "", `/`
	if len(hide) > 0 {
		dir := filepath.Join(work, "hide")
		defer os.RemoveAll(dir)
		n, err := hideLayer(dir, hide)
		if err != nil {
			return "", err
		}
		if n > 0 {
			hideDir, lower = dir, `"$T/hide":/`
			ui.Info("the install steps run without %d file(s) of the documentation directories no other package owns", n)
		}
	}
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	envArgs := func(env []string) string {
		var out []string
		for _, e := range env {
			out = append(out, q(e))
		}
		return strings.Join(out, " ")
	}
	tmp, err := os.MkdirTemp("/run", "lpm-overlay-")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp)
	upperCopy := filepath.Join(work, "upper")
	os.RemoveAll(upperCopy)
	var sh strings.Builder
	fmt.Fprintf(&sh, `set -e
T=%s W=%s
mount -t tmpfs -o mode=0755 lpm-overlay "$T"
mkdir "$T/upper" "$T/work" "$T/m"
H=%s
if [ -n "$H" ]; then cp -a "$H" "$T/hide"; fi
mount -t overlay lpm-overlay -o lowerdir=%s,upperdir="$T/upper",workdir="$T/work" "$T/m"
for d in dev proc sys tmp home; do
	if mountpoint -q "/$d"; then mount --rbind "/$d" "$T/m/$d"; fi
done
mount -t tmpfs -o mode=0755 lpm-run "$T/m/run"
mount --bind "$W" "$T/m$W"
`, q(tmp), q(work), q(hideDir), lower)
	for i, s := range steps {
		file := filepath.Join(stepsDir, strconv.Itoa(i+1)+".sh")
		prelude := ""
		if s.Root {
			prelude = reinstallPrelude
		}
		body := fmt.Sprintf("cd \"$(cat %s)\"\ntrap 'pwd > %s' EXIT\nset -e\n%s%s\n", q(cwdFile), q(cwdFile), prelude, s.Cmd)
		if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
			return "", err
		}
		who, chroot, env := "you", `chroot "$T/m"`, rootEnv
		if s.Root {
			who = "root"
		} else if bu.Drop {
			chroot = fmt.Sprintf(`chroot --userspec=%d:%d "$T/m"`, bu.UID, bu.GID)
			env = userEnv
		}
		fmt.Fprintf(&sh, "echo %s\n%s /usr/bin/env -i %s /bin/bash %s\n",
			q(ui.Bold(fmt.Sprintf(":: %s (as %s)", s.Label, who))), chroot, envArgs(env), q(file))
	}
	fmt.Fprintf(&sh, "mkdir %s\ncp -a \"$T/upper/.\" %s/\n", q(upperCopy), q(upperCopy))
	cmd := exec.Command("/bin/bash", "-c", sh.String())
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, os.Stdout, os.Stderr
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Unshareflags: syscall.CLONE_NEWNS}
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return upperCopy, nil
}

// hideLayer makes dir an overlay layer of whiteouts for paths (system
// paths of files and symlinks): each parent a directory with the real one's
// owner and mode (a layer's directory gives the merged one its attributes).
// A path whose parent on the system is not a real directory (below a
// symlink: /usr/lib64/…) or that is not there is skipped. It returns how
// many it hides.
func hideLayer(dir string, paths []string) (int, error) {
	os.RemoveAll(dir)
	if err := os.Mkdir(dir, 0o755); err != nil {
		return 0, err
	}
	made := map[string]bool{"/": true}
	var mkdirs func(d string) bool
	mkdirs = func(d string) bool {
		if made[d] {
			return true
		}
		fi, err := os.Lstat(d)
		if err != nil || !fi.IsDir() || !mkdirs(filepath.Dir(d)) {
			return false
		}
		p := filepath.Join(dir, d)
		if err := os.Mkdir(p, fi.Mode().Perm()); err != nil {
			return false
		}
		os.Chmod(p, fi.Mode()&(fs.ModePerm|fs.ModeSticky|fs.ModeSetgid|fs.ModeSetuid))
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			os.Lchown(p, int(st.Uid), int(st.Gid))
		}
		made[d] = true
		return true
	}
	n := 0
	for _, p := range paths {
		p = filepath.Clean(p)
		if !filepath.IsAbs(p) || p == "/" {
			continue
		}
		if _, err := os.Lstat(p); err != nil || !mkdirs(filepath.Dir(p)) {
			continue
		}
		if err := syscall.Mknod(filepath.Join(dir, p), syscall.S_IFCHR, 0); err != nil {
			return n, fmt.Errorf("whiteout for %s: %w", p, err)
		}
		n++
	}
	return n, nil
}

// systemUpper turns what install steps wrote over / (the overlay's upper
// layer) into a staging tree for a system package: caches and indexes the
// steps refreshed as a side effect are dropped (lpm refreshes them after an
// install), the build tree is left out, deletions are reported and not
// carried out. Writes outside /usr, /etc and /var are an error.
func systemUpper(upper, work string) (deleted []string, err error) {
	workRel := strings.TrimPrefix(work, "/")
	var stray []string
	err = filepath.WalkDir(upper, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(upper, path)
		if rel == "." {
			return nil
		}
		if rel == workRel { // bound in from the real system: not the steps' install
			os.RemoveAll(path)
			return filepath.SkipDir
		}
		if ignoredUpper(rel) {
			os.RemoveAll(path)
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		if fi.Mode()&fs.ModeCharDevice != 0 { // an overlay whiteout: the steps deleted /rel
			os.Remove(path)
			deleted = append(deleted, "/"+rel)
			return nil
		}
		top, _, _ := strings.Cut(rel, "/")
		switch top {
		case "usr", "etc", "var", "lib64", "lib", "bin", "sbin":
		default:
			stray = append(stray, "/"+rel)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(stray) > 0 {
		if len(stray) > 10 {
			stray = append(stray[:10], fmt.Sprintf("… and %d more", len(stray)-10))
		}
		return deleted, fmt.Errorf("the install steps wrote outside /usr, /etc and /var:\n  %s", strings.Join(stray, "\n  "))
	}
	// directories the overlay copied up on the way to an ignored file: empty
	// now, and the system has them; a new empty directory is the package's
	var dirs []string
	filepath.WalkDir(upper, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() && path != upper {
			dirs = append(dirs, path)
		}
		return nil
	})
	for i := len(dirs) - 1; i >= 0; i-- {
		rel, _ := filepath.Rel(upper, dirs[i])
		if fi, err := os.Stat("/" + rel); err == nil && fi.IsDir() {
			os.Remove(dirs[i]) // only when empty
		}
	}
	return deleted, nil
}
