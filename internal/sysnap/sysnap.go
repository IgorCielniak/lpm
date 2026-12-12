// Package sysnap takes btrfs snapshots of the root filesystem before lpm
// changes the host (packages of the native package manager, the /opt layout),
// so a bad change can be undone by booting or restoring the snapshot.
//
// Backends, in order: the snap(1) tool of an LFS system (/usr/local/bin/snap,
// which also puts snapshots in the GRUB menu), snapper with a "root"
// configuration, and lpm's own read-only snapshots in /.lpm-snapshots (or the
// snapshot_dir setting), named lpm-YYYY-MM-DD_HHMMSS-REASON, of which the newest
// snapshot_keep are kept. lpm lists, prunes and deletes only its own snapshots.
package sysnap

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/IgorCielniak/lpm/internal/btrfs"
)

// Backend kinds.
const (
	None    = ""
	Snap    = "snap"
	Snapper = "snapper"
	Native  = "native"
)

// Options configure Detect.
type Options struct {
	Mode     string   // auto | off
	Dir      string   // native snapshot directory; "" = Root/.lpm-snapshots
	Keep     int      // native snapshots kept
	Root     string   // the filesystem to snapshot; "" = /
	SnapTool string   // "" = /usr/local/bin/snap
	Escalate []string // command prefix for privileged steps when not root (sudo, doas, …)
}

// Manager takes and manages snapshots with one backend.
type Manager struct {
	Kind     string
	Reason   string // why this backend (or why none)
	Root     string
	Dir      string
	Keep     int
	snapTool string
	escalate []string
	now      func() time.Time
}

// Detect picks the backend.
func Detect(o Options) *Manager {
	m := &Manager{Root: o.Root, Dir: o.Dir, Keep: o.Keep, snapTool: o.SnapTool, escalate: o.Escalate, now: time.Now}
	if m.Root == "" {
		m.Root = "/"
	}
	if m.snapTool == "" {
		m.snapTool = "/usr/local/bin/snap"
	}
	if m.Keep < 1 {
		m.Keep = 10
	}
	if m.Dir == "" {
		m.Dir = filepath.Join(m.Root, ".lpm-snapshots")
	}
	switch {
	case o.Mode == "off":
		m.Reason = "turned off (settings: snapshots = off)"
	case os.Getenv("LPM_NOSNAP") == "1":
		m.Reason = "turned off by LPM_NOSNAP=1"
	case !btrfs.IsSubvolume(m.Root):
		m.Reason = m.Root + " is not a btrfs subvolume"
	case BootedCopy("/proc", m.Root):
		m.Reason = "the system runs from a snapshot (" + BootName + "); boot the normal entry to take snapshots"
	case executable(m.snapTool):
		m.Kind, m.Reason = Snap, m.snapTool+": LFS snapshot tool, snapshots in the GRUB menu"
	case lookPath("snapper") && fileExists("/etc/snapper/configs/root"):
		m.Kind, m.Reason = Snapper, "snapper, configuration root"
	default:
		m.Kind, m.Reason = Native, "lpm's own snapshots in "+m.Dir
	}
	return m
}

func executable(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0
}

func lookPath(b string) bool { _, err := exec.LookPath(b); return err == nil }

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

var badReason = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// CleanReason makes a reason safe for a snapshot name.
func CleanReason(r string) string {
	r = strings.Trim(badReason.ReplaceAllString(r, "_"), "_.-")
	if len(r) > 60 {
		r = r[:60]
	}
	return r
}

func (m *Manager) privileged(argv []string) []string {
	if os.Geteuid() == 0 {
		return argv
	}
	return append(append([]string{}, m.escalate...), argv...)
}

func run(argv []string) (string, error) {
	out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
	msg := strings.TrimSpace(string(out))
	if err != nil {
		return msg, fmt.Errorf("%s: %v: %s", strings.Join(argv, " "), err, msg)
	}
	return msg, nil
}

// Create takes a snapshot now and returns a message describing it.
func (m *Manager) Create(reason string) (string, error) {
	reason = strings.TrimPrefix(CleanReason(reason), "lpm-") // every name gets "lpm-" below
	switch m.Kind {
	case Snap:
		return run(m.privileged([]string{m.snapTool, "auto", "lpm-" + reason}))
	case Snapper:
		return run(m.privileged([]string{"snapper", "-c", "root", "create", "--description", "lpm: " + reason,
			"--cleanup-algorithm", "number", "--print-number"}))
	case Native:
		if os.Geteuid() != 0 {
			if len(m.escalate) == 0 {
				return "", errors.New("snapshots of / need root (no sudo/doas found)")
			}
			self, err := os.Executable()
			if err != nil {
				return "", err
			}
			return run(m.privileged([]string{self, "snapshots", "create", reason}))
		}
		name, err := m.createNative(reason)
		if err != nil {
			return "", err
		}
		msg := "snapshot " + filepath.Join(m.Dir, name)
		if pruned, err := m.Prune(m.Keep); err != nil {
			msg += fmt.Sprintf(" (pruning: %v)", err)
		} else if len(pruned) > 0 {
			msg += fmt.Sprintf(" (%d old one(s) deleted)", len(pruned))
		}
		return msg, nil
	}
	return "", errors.New("no snapshots: " + m.Reason)
}

func (m *Manager) createNative(reason string) (string, error) {
	if _, err := os.Lstat(m.Dir); os.IsNotExist(err) {
		// a subvolume of its own, so snapshots of / do not contain older snapshots
		if err := btrfs.Create(m.Dir); err != nil {
			return "", err
		}
		os.Chmod(m.Dir, 0o700)
	}
	if !btrfs.IsBtrfs(m.Dir) {
		return "", fmt.Errorf("%s is not on btrfs", m.Dir)
	}
	name := "lpm-" + m.now().Format("2006-01-02_150405")
	if reason != "" {
		name += "-" + reason
	}
	if _, err := os.Lstat(filepath.Join(m.Dir, name)); err == nil {
		return name, nil // one this second already
	}
	return name, btrfs.Snapshot(m.Root, filepath.Join(m.Dir, name), true)
}

// Snapshot is one of lpm's own snapshots.
type Snapshot struct {
	Name   string
	Path   string
	Time   time.Time
	Reason string
}

var nameRE = regexp.MustCompile(`^lpm-(\d{4}-\d{2}-\d{2}_\d{6})(?:-(.*))?$`)

// List returns lpm's own snapshots, oldest first.
func (m *Manager) List() ([]Snapshot, error) {
	ents, err := os.ReadDir(m.Dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Snapshot
	for _, e := range ents {
		sm := nameRE.FindStringSubmatch(e.Name())
		p := filepath.Join(m.Dir, e.Name())
		if sm == nil || !e.IsDir() || !btrfs.IsSubvolume(p) {
			continue
		}
		t, _ := time.ParseInLocation("2006-01-02_150405", sm[1], time.Local)
		out = append(out, Snapshot{Name: e.Name(), Path: p, Time: t, Reason: sm[2]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Delete removes lpm snapshots by name.
func (m *Manager) Delete(names ...string) error {
	if err := m.CheckDelete(names...); err != nil {
		return err
	}
	for _, n := range names {
		if err := btrfs.Delete(filepath.Join(m.Dir, n)); err != nil {
			return err
		}
	}
	return nil
}

// CheckDelete checks that every name is an lpm snapshot that exists, without
// deleting anything (Delete, lpm snapshots delete -n).
func (m *Manager) CheckDelete(names ...string) error {
	for _, n := range names {
		if !nameRE.MatchString(n) || strings.Contains(n, "/") {
			return fmt.Errorf("%s is not an lpm snapshot name (lpm-DATE_TIME-REASON)", n)
		}
		if p := filepath.Join(m.Dir, n); !btrfs.IsSubvolume(p) {
			return fmt.Errorf("no snapshot %s", p)
		}
	}
	return nil
}

// PruneCandidates lists the lpm snapshots beyond the newest keep: the ones
// Prune deletes.
func (m *Manager) PruneCandidates(keep int) ([]Snapshot, error) {
	if keep < 1 {
		return nil, errors.New("keep must be at least 1")
	}
	all, err := m.List()
	if err != nil || len(all) <= keep {
		return nil, err
	}
	return all[:len(all)-keep], nil
}

// Prune deletes lpm snapshots beyond the newest keep, returning their names.
func (m *Manager) Prune(keep int) ([]string, error) {
	old, err := m.PruneCandidates(keep)
	if err != nil {
		return nil, err
	}
	var gone []string
	for _, s := range old {
		if err := btrfs.Delete(s.Path); err != nil {
			return gone, err
		}
		gone = append(gone, s.Name)
	}
	return gone, nil
}

var (
	onceMu   sync.Mutex
	onceDone bool
)

// Before takes one snapshot per lpm run, before its first change to the host;
// later calls return "". Failures are reported in the message, not as errors:
// a missing snapshot must not block the change the user asked for.
func (m *Manager) Before(reason string) string {
	onceMu.Lock()
	defer onceMu.Unlock()
	if onceDone || m.Kind == None {
		return ""
	}
	onceDone = true
	msg, err := m.Create(reason)
	if err != nil {
		return "snapshot failed, continuing: " + err.Error()
	}
	return msg
}

// resetOnce is for tests.
func resetOnce() { onceMu.Lock(); onceDone = false; onceMu.Unlock() }
