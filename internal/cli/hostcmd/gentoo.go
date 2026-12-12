package hostcmd

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/IgorCielniak/lpm/internal/arch"
	"github.com/IgorCielniak/lpm/internal/cli"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/forge"
	"github.com/IgorCielniak/lpm/internal/fsx"
	"github.com/IgorCielniak/lpm/internal/gentoorepo"
	"github.com/IgorCielniak/lpm/internal/ui"
	"github.com/IgorCielniak/lpm/internal/verify"
)

// Gentoo's ebuild repository as a source of build recipes (package gentoorepo):
// lpm build gentoo:CAT/PN builds the version Gentoo marks stable from the
// distfiles its signed Manifests list, with Gentoo's patches.

func init() {
	cli.Register(&cli.Command{Name: "gentoo", Dry: cli.ReadOnly, DrySub: map[string]cli.DryMode{"sync": cli.DryRefused}, Args: "sync | search TERM... | info [CAT/]PN",
		Help: "Gentoo's ebuild repository as a source of build recipes\n\n" +
			"  sync           fetch Gentoo's daily repository snapshot (about 50 MB), check its\n" +
			"                 signature (Gentoo's ebuild repository signing key) and index it\n" +
			"  search TERM... packages whose name or description has every term\n" +
			"  info PKG       versions (stable/testing for this machine), sources, dependencies, patches\n\n" +
			"Build one with lpm build gentoo:CAT/PN[@VERSION] (or gentoo:PN when the name is unique);\n" +
			"--native on Linux From Scratch installs it into /opt. lpm takes the newest version marked\n" +
			"stable for this architecture (--testing: also ~arch), downloads the distfiles from upstream\n" +
			"or Gentoo's mirror and checks them against the Manifest (size, BLAKE2B, SHA512), unpacks\n" +
			"the first archive and applies the patches the ebuild lists in files/ (--no-patches skips\n" +
			"them). USE flags, configure options and other ebuild logic are not evaluated: the build\n" +
			"uses lpm's detection (an override file sets options). The first use syncs.",
		Run: func(c *cli.App) error { return cmdGentoo(app{c}) }})
}

func (a app) gentooDir() string { return filepath.Join(a.Cfg.Paths.Cache, "gentoo") }

func (a app) gentooArch() (string, error) {
	k := arch.For(arch.Gentoo, arch.Host())
	if k == "" {
		return "", fmt.Errorf("no Gentoo keyword for %s", arch.Host())
	}
	return k, nil
}

func (a app) gentooTarball() string { return filepath.Join(a.gentooDir(), "gentoo-latest.tar.xz") }

// gentooVerify checks the snapshot's signature.
func (a app) gentooVerify() error {
	sig, err := os.ReadFile(a.gentooTarball() + ".gpgsig")
	if err != nil {
		return err
	}
	ring, err := verify.Keyring("gentoo")
	if err != nil {
		return err
	}
	f, err := os.Open(a.gentooTarball())
	if err != nil {
		return err
	}
	defer f.Close()
	if err := verify.DetachedReader(ring, f, sig); err != nil {
		return fmt.Errorf("Gentoo snapshot signature: %w", err)
	}
	return nil
}

// gentooSync fetches, verifies and indexes the snapshot.
func (a app) gentooSync() (*gentoorepo.Index, error) {
	dir := a.gentooDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	tb, idx := a.gentooTarball(), filepath.Join(dir, "index.gob.gz")
	changed, err := a.Env.Fetch.Fetch(a.Ctx, []string{gentoorepo.SnapshotURL}, tb, fetch.Opts{Conditional: true, Label: "Gentoo repository snapshot"})
	if err != nil {
		return nil, err
	}
	if _, err := a.Env.Fetch.Fetch(a.Ctx, []string{gentoorepo.SnapshotURL + ".gpgsig"}, tb+".gpgsig", fetch.Opts{Label: "signature"}); err != nil {
		return nil, err
	}
	if err := a.gentooVerify(); err != nil {
		os.Remove(tb)
		os.Remove(idx)
		return nil, err
	}
	if _, err := os.Stat(idx); err == nil && !changed {
		os.Chtimes(idx, time.Now(), time.Now())
		ix, err := gentoorepo.Load(idx)
		if err == nil {
			ui.Info("Gentoo repository unchanged (%s)", ix.Timestamp)
			return ix, nil
		}
	}
	ix, err := gentoorepo.Build(tb)
	if err != nil {
		return nil, err
	}
	if err := ix.Save(idx); err != nil {
		return nil, err
	}
	ui.Info("Gentoo repository %s: %d packages", ix.Timestamp, len(ix.Pkgs))
	return ix, nil
}

// gentooIndex loads the index, syncing first when there is none.
func (a app) gentooIndex() (*gentoorepo.Index, error) {
	idx := filepath.Join(a.gentooDir(), "index.gob.gz")
	fi, err := os.Stat(idx)
	if err != nil {
		if a.Opts.Bool("offline") || a.Cfg.Settings.Offline {
			return nil, errors.New("no Gentoo repository yet and offline (lpm gentoo sync)")
		}
		ui.Info("fetching Gentoo's repository snapshot (about 50 MB, once; lpm gentoo sync refreshes it)")
		return a.gentooSync()
	}
	if age := time.Since(fi.ModTime()); age > 7*24*time.Hour {
		ui.Warn("the Gentoo repository is %d days old (lpm gentoo sync)", int(age.Hours()/24))
	}
	return gentoorepo.Load(idx)
}

// gentooResolve picks the package and version a gentoo: spec means and
// completes the reference (category, version).
func (a app) gentooResolve(r *forge.Ref) (*gentoorepo.Index, *gentoorepo.Package, *gentoorepo.Ebuild, error) {
	ix, err := a.gentooIndex()
	if err != nil {
		return nil, nil, nil, err
	}
	name := r.Repo
	if r.Owner != "" {
		name = r.Owner + "/" + r.Repo
	}
	p, err := ix.Find(name)
	if err != nil {
		return nil, nil, nil, err
	}
	k, err := a.gentooArch()
	if err != nil {
		return nil, nil, nil, err
	}
	e, err := p.Best(k, r.Ref, a.Opts.Bool("testing"))
	if err != nil {
		return nil, nil, nil, err
	}
	r.Owner, r.Repo, r.Ref = p.Cat, p.PN, e.PV
	return ix, p, e, nil
}

// gentooSources puts a Gentoo package's source tree into srcDir: distfiles
// verified against the Manifest, the first archive unpacked, Gentoo's
// patches applied. Further distfiles are left in work/distfiles.
func (a app) gentooSources(r *forge.Ref, work, srcDir string) error {
	ix, p, e, err := a.gentooResolve(r)
	if err != nil {
		return err
	}
	k, _ := a.gentooArch()
	srcs, err := ix.Sources(p, e, e.Enabled(k))
	if err != nil {
		return err
	}
	if len(srcs) == 0 {
		return fmt.Errorf("%s-%s downloads nothing (a live or meta ebuild)", p.Atom(), e.PV)
	}
	if strings.Contains(" "+e.Restrict+" ", " fetch ") {
		return fmt.Errorf("%s-%s has fetch restrictions: its files must be downloaded by hand", p.Atom(), e.PV)
	}
	dd := filepath.Join(a.gentooDir(), "distfiles")
	os.MkdirAll(dd, 0o755)
	unpacked := false
	for _, s := range srcs {
		dest := filepath.Join(dd, s.Name)
		if gentoorepo.VerifyDist(dest, s.Dist) != nil {
			os.Remove(dest)
			if _, err := a.Env.Fetch.Fetch(a.Ctx, s.URLs, dest, fetch.Opts{Label: s.Name, Size: s.Dist.Size}); err != nil {
				return err
			}
			if err := gentoorepo.VerifyDist(dest, s.Dist); err != nil {
				os.Remove(dest)
				return err
			}
		}
		lower := strings.ToLower(s.Name)
		if !unpacked && (strings.Contains(lower, ".tar") || strings.HasSuffix(lower, ".tgz") || strings.HasSuffix(lower, ".zip")) {
			if err := cli.UnpackAsset(dest, s.Name, srcDir, p.PN); err != nil {
				return err
			}
			unpacked = true
			continue
		}
		os.MkdirAll(filepath.Join(work, "distfiles"), 0o755)
		if err := fsx.CopyFile(dest, filepath.Join(work, "distfiles", s.Name)); err != nil {
			return err
		}
	}
	if !unpacked {
		return fmt.Errorf("%s-%s has no source archive", p.Atom(), e.PV)
	}
	ui.Info("%s-%s: %d distfile(s) match Gentoo's Manifest", p.Atom(), e.PV, len(srcs))
	if sys := e.System(); sys != "" {
		a.Env.Logf("Gentoo builds it with %s", sys)
	}
	if deps := e.Deps(); len(deps) > 0 && !ui.Quiet {
		fmt.Printf("  Gentoo dependencies (build and run time, all USE flags): %s\n", ui.Dim(strings.Join(deps, " ")))
	}
	// Gentoo's patches
	if a.Opts.Bool("no-patches") {
		return nil
	}
	if err := a.gentooVerify(); err != nil {
		return err
	}
	gdir := filepath.Join(work, "gentoo")
	if err := gentoorepo.ExtractPackage(a.gentooTarball(), ix.Top, p.Atom(), gdir); err != nil {
		return err
	}
	ebuild, err := os.ReadFile(filepath.Join(gdir, p.PN+"-"+e.PV+".ebuild"))
	if err != nil {
		return err
	}
	patches, skipped := gentoorepo.Patches(string(ebuild), p.PN, e.PV)
	for _, s := range skipped {
		ui.Info("not applied (conditional or not resolvable): %s", s)
	}
	for _, pt := range patches {
		file := filepath.Join(gdir, "files", pt)
		if _, err := os.Stat(file); err != nil {
			ui.Warn("the ebuild names %s, which is not in files/", pt)
			continue
		}
		cmd := exec.Command("patch", "-p1", "-N", "-s", "-i", file)
		cmd.Dir = srcDir
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("Gentoo's patch %s does not apply: %v\n%s(--no-patches builds without Gentoo's patches)", pt, err, out)
		}
		ui.Info("applied Gentoo's %s", pt)
	}
	return nil
}

func cmdGentoo(a app) error {
	if len(a.Opts.Pos) == 0 {
		return errors.New("usage: lpm gentoo sync | search TERM... | info [CAT/]PN")
	}
	sub, args := a.Opts.Pos[0], a.Opts.Pos[1:]
	switch sub {
	case "sync":
		_, err := a.gentooSync()
		return err
	case "search":
		if len(args) == 0 {
			return errors.New("usage: lpm gentoo search TERM...")
		}
		ix, err := a.gentooIndex()
		if err != nil {
			return err
		}
		k, _ := a.gentooArch()
		w := ui.Table(os.Stdout)
		for _, p := range ix.Search(args) {
			ver := ui.Dim("(no " + k + " keyword)")
			if e, err := p.Best(k, "", false); err == nil {
				ver = e.PV
			} else if e, err := p.Best(k, "", true); err == nil {
				ver = e.PV + ui.Dim(" (testing)")
			}
			fmt.Fprintf(w, "%s\t%s\t%s\n", p.Atom(), ver, p.Desc)
		}
		return w.Flush()
	case "info":
		if len(args) != 1 {
			return errors.New("usage: lpm gentoo info [CAT/]PN")
		}
		ix, err := a.gentooIndex()
		if err != nil {
			return err
		}
		p, err := ix.Find(args[0])
		if err != nil {
			return err
		}
		k, _ := a.gentooArch()
		fmt.Printf("%s  %s\n  %s\n  license %s\n", ui.Bold(p.Atom()), p.Desc, p.Homepage, p.License)
		for i := len(p.Ebuilds) - 1; i >= 0; i-- {
			e := &p.Ebuilds[i]
			st := e.Status(k)
			if st == "" {
				st = "no " + k + " keyword"
			}
			fmt.Printf("  %-14s %-8s %s\n", e.PV, st, ui.Dim(strings.TrimSpace(e.Inherit)))
		}
		e, err := p.Best(k, "", a.Opts.Bool("testing"))
		if err != nil {
			return err
		}
		srcs, err := ix.Sources(p, e, e.Enabled(k))
		if err != nil {
			return err
		}
		fmt.Printf("lpm build gentoo:%s would build %s:\n", p.Atom(), e.PV)
		for _, s := range srcs {
			fmt.Printf("  source  %s (%s)\n", s.Name, fetch.HumanSize(s.Dist.Size))
		}
		if sys := e.System(); sys != "" {
			fmt.Printf("  system  %s (Gentoo's eclass)\n", sys)
		}
		if d := e.Deps(); len(d) > 0 {
			fmt.Printf("  deps    %s\n", strings.Join(d, " "))
		}
		return nil
	}
	return fmt.Errorf("unknown subcommand %q (lpm help gentoo)", sub)
}
