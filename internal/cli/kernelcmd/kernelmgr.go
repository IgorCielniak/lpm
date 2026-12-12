package kernelcmd

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"fmt"
	"github.com/IgorCielniak/lpm/internal/config"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/IgorCielniak/lpm/internal/cli"
	"github.com/IgorCielniak/lpm/internal/db"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/fsx"
	"github.com/IgorCielniak/lpm/internal/kconfig"
	"github.com/IgorCielniak/lpm/internal/kernel"
	"github.com/IgorCielniak/lpm/internal/sysnap"
	"github.com/IgorCielniak/lpm/internal/ui"
	"github.com/ProtonMail/go-crypto/openpgp"
)

// Kernel management on Linux From Scratch (package kernel): kernel.org
// releases built from source, configured from a base .config and fragments,
// built as the invoking user, installed by root with snapshots around it,
// booted from lpm's own GRUB file. Test hooks: LPM_KERNEL_ROOT (a fake system
// root for /boot, the modules directory and GRUB), LPM_KERNEL_RUNNING (the
// running release), LPM_KERNEL_RELEASES_URL (releases.json), LPM_KERNEL_CDN
// (where versions not in releases.json are downloaded from).

func init() {
	cli.RegisterValueFlags("fragment", "localversion", "jobs", "build-dir")
}

type kernelCtx struct {
	a       app
	s       kernel.Settings
	p       kernel.Paths
	root    string       // LPM_KERNEL_ROOT
	sys     config.Paths // the system's locations (config.SystemPaths)
	state   string       // the state file
	keys    string       // lpm's keyring directory
	running string
	dry     bool
}

func (a app) kernelCtx() (*kernelCtx, error) {
	// the machine's kernels: their settings, records and keys are the
	// system's whoever runs lpm (lpm inventory as a user sees them too)
	sys := config.SystemPaths()
	s := kernel.DefaultSettings(sys.Cache, sys.Data)
	if err := kernel.LoadSettings(filepath.Join(sys.Config, "kernel.toml"), &s); err != nil {
		return nil, err
	}
	root := strings.TrimRight(os.Getenv("LPM_KERNEL_ROOT"), "/")
	mods := root + "/usr/lib/modules"
	if !fsx.IsDir(mods) && fsx.IsDir(root+"/lib/modules") {
		mods = root + "/lib/modules"
	}
	k := &kernelCtx{a: a, s: s, root: root,
		p:       kernel.Paths{Boot: root + "/boot", Modules: mods, GrubCfg: root + s.GrubCfg, GrubFile: root + s.GrubFile},
		sys:     sys,
		state:   filepath.Join(sys.Data, "kernel", "kernels.json"),
		keys:    filepath.Join(sys.Data, "kernel", "keys"),
		running: cmp.Or(os.Getenv("LPM_KERNEL_RUNNING"), kconfig.Release()),
		dry:     a.Dry()}
	return k, nil
}

func (k *kernelCtx) loadState() (*kernel.State, error) { return kernel.LoadState(k.state) }

// menu parses grub.cfg with lpm's file spliced in (nil when there is no grub.cfg).
func (k *kernelCtx) menu() *kernel.Menu {
	cfg, err := os.ReadFile(k.p.GrubCfg)
	if err != nil {
		return nil
	}
	lpm, _ := os.ReadFile(k.p.GrubFile)
	return kernel.ParseMenu(string(cfg), filepath.Base(k.p.GrubFile), string(lpm))
}

// defaultEntry is GRUB's default entry (nil when unknown).
func (k *kernelCtx) defaultEntry(m *kernel.Menu) *kernel.MenuEntry {
	if m == nil {
		return nil
	}
	env, _ := os.ReadFile(filepath.Join(filepath.Dir(k.p.GrubCfg), "grubenv"))
	e, err := m.DefaultEntry(string(env))
	if err != nil {
		k.a.Env.Logf("GRUB default: %v", err)
		return nil
	}
	return e
}

func (k *kernelCtx) defaultRel(m *kernel.Menu) string {
	if e := k.defaultEntry(m); e != nil {
		return e.Release()
	}
	return ""
}

func (k *kernelCtx) inventory() ([]*kernel.Installed, *kernel.State, *kernel.Menu, error) {
	st, err := k.loadState()
	if err != nil {
		return nil, nil, nil, err
	}
	m := k.menu()
	inv, err := kernel.Inventory(k.p, st, m, k.running, k.defaultRel(m))
	return inv, st, m, err
}

func (k *kernelCtx) needRoot(what string) error {
	if k.dry || os.Geteuid() == 0 || k.root != "" {
		return nil
	}
	return fmt.Errorf("lpm kernel %s changes /boot and the modules directory: run it as root (sudo lpm kernel %s …); builds run as you", what, what)
}

// lock serialises lpm kernel runs that change something.
func (k *kernelCtx) lock() (func(), error) {
	if k.dry {
		return func() {}, nil
	}
	l, err := db.Acquire(filepath.Join(filepath.Dir(k.state), "lock"), 5*time.Second)
	if err != nil {
		return nil, fmt.Errorf("another lpm kernel is running: %w", err)
	}
	return l.Release, nil
}

// releases reads kernel.org's releases.json (cached; the cache is used when
// kernel.org cannot be reached).
func (k *kernelCtx) releases() ([]kernel.Release, error) {
	u := cmp.Or(os.Getenv("LPM_KERNEL_RELEASES_URL"), kernel.ReleasesURL)
	dest := filepath.Join(k.a.Cfg.Paths.Cache, "kernel", "releases.json")
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return nil, err
	}
	if _, err := k.a.Env.Fetch.Fetch(k.a.Ctx, []string{u}, dest, fetch.Opts{Conditional: true, Label: "kernel.org releases"}); err != nil {
		if _, serr := os.Stat(dest); serr != nil {
			return nil, err
		}
		ui.Warn("kernel.org releases: %v (using the copy from before)", err)
	}
	b, err := os.ReadFile(dest)
	if err != nil {
		return nil, err
	}
	return kernel.ParseReleases(b)
}

// keyring returns the keys of signers from lpm's keyring directory, fetching
// missing ones (or all, with refresh) from kernel.org's Web Key Directory.
// Only keys with the pinned fingerprints are accepted.
func (k *kernelCtx) keyring(signers []kernel.Signer, refresh bool) (openpgp.EntityList, error) {
	var ring openpgp.EntityList
	for _, s := range signers {
		file := filepath.Join(k.keys, s.Local()+".pgp")
		if !refresh {
			if b, err := os.ReadFile(file); err == nil {
				if ents, err := kernel.PinnedKey(b, s.Fingerprint); err == nil {
					ring = append(ring, ents...)
					continue
				}
			}
		}
		ui.Info("fetching the key of %s <%s> (Web Key Directory)", s.Name, s.Email)
		b, err := k.a.Env.Fetch.GetBytes(k.a.Ctx, kernel.WKDURLs(s.Email))
		if err != nil {
			return nil, fmt.Errorf("key of %s: %w", s.Email, err)
		}
		ents, err := kernel.PinnedKey(b, s.Fingerprint)
		if err != nil {
			return nil, fmt.Errorf("key of %s from the Web Key Directory: %w", s.Email, err)
		}
		if err := os.MkdirAll(k.keys, 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(file+".tmp", b, 0o644); err == nil {
			os.Rename(file+".tmp", file)
		}
		ring = append(ring, ents...)
	}
	return ring, nil
}

// withKeys runs check with the keys, once more with fresh keys when it fails
// (a key may have been renewed).
func (k *kernelCtx) withKeys(signers []kernel.Signer, check func(openpgp.EntityList) error) error {
	ring, err := k.keyring(signers, false)
	if err != nil {
		return err
	}
	if err = check(ring); err == nil {
		return nil
	}
	ring2, rerr := k.keyring(signers, true)
	if rerr != nil {
		return err
	}
	return check(ring2)
}

// readKernelConfig reads a .config, gzip-compressed or not.
func readKernelConfig(p string) ([]byte, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	if len(b) > 2 && b[0] == 0x1f && b[1] == 0x8b {
		zr, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		if b, err = io.ReadAll(zr); err != nil {
			return nil, err
		}
	}
	if len(kernel.Values(b)) == 0 {
		return nil, fmt.Errorf("%s: not a kernel configuration", p)
	}
	return b, nil
}

// baseConfig resolves --config: "running" (or nothing), an installed
// release, or a file.
func (k *kernelCtx) baseConfig(spec string) (string, []byte, error) {
	switch {
	case spec == "" || spec == "running":
		var tried []string
		for _, p := range []string{k.root + "/proc/config.gz", filepath.Join(k.p.Boot, "config-"+k.running),
			filepath.Join(k.p.Modules, k.running, "build", ".config")} {
			tried = append(tried, p)
			if b, err := readKernelConfig(p); err == nil {
				return p, b, nil
			}
		}
		return "", nil, fmt.Errorf("no configuration of the running kernel %s (looked at %s); give --config FILE or --config RELEASE", k.running, strings.Join(tried, ", "))
	case !strings.Contains(spec, "/") && fileExists(filepath.Join(k.p.Boot, "config-"+spec)):
		p := filepath.Join(k.p.Boot, "config-"+spec)
		b, err := readKernelConfig(p)
		return p, b, err
	}
	p, err := filepath.Abs(spec)
	if err != nil {
		return "", nil, err
	}
	b, err := readKernelConfig(p)
	return p, b, err
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func readFragments(paths []string) ([]*kernel.Fragment, error) {
	var out []*kernel.Fragment
	seen := map[string]bool{}
	for _, p := range paths {
		ap, err := filepath.Abs(p)
		if err != nil {
			return nil, err
		}
		if seen[ap] { // named in kernel.toml and again with --fragment
			continue
		}
		seen[ap] = true
		b, err := os.ReadFile(ap)
		if err != nil {
			return nil, fmt.Errorf("fragment: %w", err)
		}
		f, err := kernel.ParseFragment(ap, b)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}

func osPrettyName(root string) string {
	f, err := os.Open(root + "/etc/os-release")
	if err != nil {
		return ""
	}
	defer f.Close()
	vals := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), "="); ok {
			vals[k] = strings.Trim(v, `"'`)
		}
	}
	if vals["NAME"] != "" && vals["VERSION_ID"] != "" {
		return vals["NAME"] + " " + vals["VERSION_ID"]
	}
	return cmp.Or(vals["PRETTY_NAME"], vals["NAME"])
}

// ---------------------------------------------------------------- available, list

// snapshot takes a snapshot of / (not fatal: the old kernels stay as the
// way back).
func (k *kernelCtx) snapshot(reason string) {
	if !k.s.Snapshot || k.a.Opts.Bool("no-snapshot") {
		return
	}
	m := k.a.Snapshots()
	if m.Kind == sysnap.None {
		ui.Info("no snapshot: %s", m.Reason)
		return
	}
	if k.dry {
		fmt.Printf("would take a snapshot (%s): %s\n", m.Kind, reason)
		return
	}
	msg, err := m.Create(reason)
	if err != nil {
		ui.Warn("snapshot failed, continuing: %v", err)
		return
	}
	cli.ShowSnapshot(msg)
}

// snapGrub refreshes snap(1)'s snapshot menu.
func (k *kernelCtx) snapGrub() {
	if k.a.Snapshots().Kind != sysnap.Snap || k.dry {
		return
	}
	if out, err := exec.Command("/usr/local/bin/snap", "grub").CombinedOutput(); err != nil {
		ui.Warn("snap grub: %v: %s", err, strings.TrimSpace(string(out)))
	}
}

// ---------------------------------------------------------------- remove, clean, default

func (k *kernelCtx) cmdSettings() error {
	fmt.Printf("settings file  %s\n", cmp.Or(k.s.File, filepath.Join(k.sys.Config, "kernel.toml")+" (not there: defaults)"))
	s := k.s
	rows := [][2]string{{"source_dir", s.SourceDir}, {"build_root", s.BuildRoot}, {"track", s.Track},
		{"localversion", map[bool]string{true: fmt.Sprintf("%q", s.LocalVersion), false: "(the base configuration's)"}[s.LocalSet]},
		{"fragments", strings.Join(s.Fragments, " ")}, {"llvm", s.LLVM}, {"jobs", fmt.Sprint(s.Jobs)},
		{"make_args", strings.Join(s.MakeArgs, " ")}, {"initramfs", s.Initramfs}, {"grub_cfg", s.GrubCfg},
		{"grub_file", s.GrubFile}, {"cmdline", cmp.Or(s.Cmdline, "(copied from grub.cfg's default entry)")},
		{"keep", fmt.Sprint(s.Keep)}, {"snapshot", fmt.Sprint(s.Snapshot)}, {"verify", s.Verify}}
	w := ui.Table(os.Stdout)
	for _, r := range rows {
		fmt.Fprintf(w, "  %s\t%s\n", r[0], r[1])
	}
	w.Flush()
	fmt.Printf("state          %s\nkeys           %s\n", k.state, k.keys)
	if k.s.File == "" {
		fmt.Printf("\nA template (save it as %s):\n\n%s", filepath.Join(k.sys.Config, "kernel.toml"), k.s.Template())
	}
	return nil
}

// ---------------------------------------------------------------- upgrade
