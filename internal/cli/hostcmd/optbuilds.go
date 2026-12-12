package hostcmd

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/IgorCielniak/lpm/internal/cli"
	"github.com/IgorCielniak/lpm/internal/forge"
	"github.com/IgorCielniak/lpm/internal/optstore"
	"github.com/IgorCielniak/lpm/internal/ui"
	"github.com/IgorCielniak/lpm/internal/version"
)

// /opt packages that lpm build --native made on Linux From Scratch carry a
// BUILD-INFO file (origin, ref); lpm upgrade checks those origins for newer
// releases, lpm remove takes packages out of /opt.

type optBuild struct {
	Name, Version string // /opt/NAME/VERSION (the current one)
	Origin        string // forge spec, e.g. github:owner/repo
	Ref           string // tag, or branch@sha
	Verified      string // how its sources were checked ("" for builds before lpm recorded it)
	Info          string // the BUILD-INFO file
}

// verifiedShort sums up a BUILD-INFO verified line for lpm opt builds.
func verifiedShort(v string) string {
	switch {
	case v == "":
		return "-"
	case v == notRecorded:
		return "not recorded"
	case strings.Contains(v, "OpenPGP signature"):
		return "signature"
	case strings.Contains(v, "in the signed checksum list"):
		return "signed sums"
	case strings.Contains(v, "Gentoo's Manifest"):
		return "Gentoo"
	case strings.Contains(v, "Fedora's sources"):
		return "Fedora"
	case strings.Contains(v, "from the BLFS"), strings.Contains(v, "in the BLFS"):
		return "BLFS md5"
	case strings.Contains(v, "unsigned checksum list"):
		return "upstream sums"
	case strings.Contains(v, "not verified"), strings.Contains(v, "no checksum"), strings.Contains(v, "not signature-checked"):
		return "unverified"
	case strings.HasPrefix(v, "git commit"):
		return "pinned commit"
	case strings.HasPrefix(v, "sha256"):
		return "pinned sha256"
	}
	return "see info"
}

// readBuildInfo parses a BUILD-INFO file ("key   value" lines).
func readBuildInfo(path string) map[string]string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	m := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), " ")
		if ok && k != "built" {
			if _, dup := m[k]; !dup {
				m[k] = strings.TrimSpace(v)
			}
		}
	}
	return m
}

// optBuilds lists the current versions in /opt that lpm built.
func optBuilds(l *optstore.Layout) []optBuild {
	pkgs, err := l.List()
	if err != nil {
		return nil
	}
	var out []optBuild
	for _, p := range pkgs {
		if p.Script || !p.Managed {
			continue
		}
		info := readBuildInfo(filepath.Join(l.Opt, p.Name, p.Current, "BUILD-INFO"))
		if info["origin"] == "" {
			continue
		}
		out = append(out, optBuild{Name: p.Name, Version: p.Current, Origin: info["origin"], Ref: info["ref"],
			Verified: info["verified"], Info: filepath.Join(l.Opt, p.Name, p.Current, "BUILD-INFO")})
	}
	return out
}

// upgradeOptBuilds reports (or with rebuild, builds) newer upstream versions
// of lpm's /opt builds. Like other builds, a build follows the latest release
// when it was built from one, else its branch.
func (a app) upgradeOptBuilds(rebuild bool) {
	c := a.ForgeClient()
	// /opt builds and system packages from recipes, libraries before what needs them
	builds := a.orderBuilds(append(optBuilds(a.OptLayout()), a.sysBuilds()...))
	only := a.followersOf(builds, a.Opts.Pos) // naming a package takes what follows it along
	namedBuilds = only
	for _, b := range builds {
		if len(only) > 0 && !slices.Contains(only, b.Name) && !slices.Contains(only, "opt:"+b.Name) && !slices.Contains(only, "sys:"+b.Name) {
			continue
		}
		if id, ok := strings.CutPrefix(b.Origin, "blfs:"); ok {
			// the book is rebuilt by hand: report, never run steps unasked
			if book, err := a.blfsIndex(); err == nil {
				// only a newer one: a build can be newer than the book (built from upstream)
				if p := book.Pkgs[id]; p != nil && p.Version != "" && (version.Alpm{}).Compare(p.Version, b.Ref) > 0 {
					ui.Info("%s (/opt build from BLFS): %s → %s in BLFS %s (sudo lpm blfs install %s)", b.Name, b.Ref, p.Version, book.Release, id)
				}
			}
			continue
		}
		r, ok := forge.Parse(b.Origin)
		if !ok || r.Host == "dir" || r.Host == "git" {
			continue
		}
		if r.Host == "recipe" { // rebuilt when the recipe changes version, or follows upstream
			rec, err := a.findRecipe(r.Repo)
			switch {
			case err != nil:
			case rec.Version != b.Ref:
				how := "sudo lpm build --native recipe:" + r.Repo
				if kindOf(rec).system {
					how = "sudo lpm sys install " + r.Repo
				}
				ui.Info("%s (%s): %s installed, the recipe builds %s (%s)", b.Name, kindOf(rec).label, b.Ref, rec.Version, how)
			case rec.Tracked():
				a.upgradeTrackedRecipe(r.Repo, b.Ref, rec, rebuild)
			case rec.Git == "":
				a.upgradeArchiveRecipe(r.Repo, b.Ref, rec, rebuild)
			}
			continue
		}
		if r.Host == "gentoo" {
			if _, held := a.Global.Holds["opt:"+b.Name]; held {
				continue
			}
			probe := *r
			probe.Ref = ""
			if _, _, e, err := a.gentooResolve(&probe); err == nil && e.PV != b.Ref {
				if !rebuild {
					ui.Info("%s (/opt build from Gentoo): %s → %s available (run `sudo lpm upgrade --builds %s`)", b.Name, b.Ref, e.PV, b.Name)
					continue
				}
				a.Opts.Bools["native"], a.Opts.Bools["build"] = true, true
				if err := a.InstallForge(&probe); err != nil {
					ui.Error("%s: %v", b.Name, err)
				}
			}
			continue
		}
		if _, held := a.Global.Holds["opt:"+b.Name]; held {
			ui.Info("%s: held at %s", b.Name, b.Ref)
			continue
		}
		latest := ""
		branch, _, onBranch := strings.Cut(b.Ref, "@")
		if !onBranch {
			if rel, err := c.LatestRelease(a.Ctx, r, ""); err == nil && rel != nil {
				latest = rel.Tag
			}
		} else if sha, err := c.Commit(a.Ctx, r, branch); err == nil && len(sha) >= 7 {
			latest = branch + "@" + sha[:7]
		}
		if latest == "" || latest == b.Ref {
			a.Env.Logf("%s: %s is the latest", b.Name, b.Ref)
			continue
		}
		if !rebuild {
			ui.Info("%s (/opt build): %s → %s available (run `sudo lpm upgrade --builds %s`)", b.Name, b.Ref, latest, b.Name)
			continue
		}
		ui.Info("%s: building %s (was %s)", b.Name, latest, b.Ref)
		r.Ref = ""
		if onBranch {
			r.Ref = branch
		}
		a.Opts.Bools["native"] = true
		a.Opts.Bools["build"] = true
		if err := a.InstallForge(r); err != nil {
			ui.Error("%s: %v", b.Name, err)
			continue
		}
		ui.Info("%s: the previous version stays in /opt/%s/%s (`lpm opt switch %s %s` goes back, `lpm opt remove %s %s` deletes it)",
			b.Name, b.Name, b.Version, b.Name, b.Version, b.Name, b.Version)
	}
}

// removeOpt removes whole packages from /opt after a confirmation.
func (a app) removeOpt(names []string) error {
	l := a.OptLayout()
	if os.Geteuid() != 0 && os.Getenv("LPM_OPT_ROOT") == "" {
		return errors.New("removing from /opt needs root (sudo lpm remove …)")
	}
	self, _ := os.Executable()
	self, _ = filepath.EvalSymlinks(self)
	for _, n := range names {
		dir := filepath.Join(l.Opt, n)
		if self != "" && strings.HasPrefix(self, dir+"/") {
			return fmt.Errorf("%s is the lpm that is running; it does not remove itself", n)
		}
		if !optstore.ValidName(n) {
			return fmt.Errorf("%q is not a package name", n)
		}
		if _, err := os.Stat(dir); err != nil {
			return fmt.Errorf("%s is not installed", n)
		}
	}
	fmt.Println("Remove from /opt (links in /usr/local and every version):")
	for _, n := range names {
		fmt.Printf("  %s %s\n", ui.Red("remove"), filepath.Join(l.Opt, n))
	}
	if a.Dry() || !ui.Confirm("Proceed?") {
		return nil
	}
	for _, n := range names {
		res, err := l.Remove(n, "")
		if res != nil {
			cli.ShowSnapshot(res.Snapshot)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", n, err)
		}
		ui.Info("%s: removed (%d link(s)); files it installed in /etc or /var stay", n, res.Removed)
	}
	return optCheck(l, true)
}

// optPackage reports whether arg names a package in /opt on an LFS system
// ("opt:NAME", or a bare NAME no store has).
func (a app) optPackage(arg string) (string, bool) {
	if !a.Native().LFS && !strings.HasPrefix(arg, "opt:") {
		return "", false
	}
	n := strings.TrimPrefix(arg, "opt:")
	if !optstore.ValidName(n) {
		return "", false
	}
	if fi, err := os.Stat(filepath.Join(a.OptLayout().Opt, n)); err == nil && fi.IsDir() {
		return n, true
	}
	return "", false
}

// orderBuilds puts recipe builds after the recipes they depend on (recipe
// depends = [...]), keeping the order otherwise: a library is upgraded before
// the programs that need its new version (mpv 0.42 needs libplacebo 7.387).
func (a app) orderBuilds(builds []optBuild) []optBuild {
	deps := map[string][]string{}
	index := map[string]int{}
	for i, b := range builds {
		index[b.Name] = i
		if r, ok := forge.Parse(b.Origin); ok && r.Host == "recipe" {
			if rec, err := a.findRecipe(r.Repo); err == nil {
				deps[b.Name] = rec.Depends
				if rec.Follows != "" && !strings.HasPrefix(rec.Follows, "pkg-config:") {
					deps[b.Name] = append(slices.Clone(rec.Depends), rec.Follows) // after what it follows
				}
			}
		}
	}
	var out []optBuild
	state := map[string]int{} // 1 visiting, 2 done
	var visit func(i int)
	visit = func(i int) {
		n := builds[i].Name
		if state[n] != 0 {
			if state[n] == 1 {
				ui.Warn("recipes depend on each other in a cycle around %s", n)
			}
			return
		}
		state[n] = 1
		for _, d := range deps[n] {
			if j, ok := index[d]; ok {
				visit(j)
			}
		}
		state[n] = 2
		out = append(out, builds[i])
	}
	for i := range builds {
		visit(i)
	}
	return out
}

// rebuildBroken rebuilds, at the same version, the recipe builds that lost a
// library they need through an upgrade (warnMissingLibs found them), so they
// link against the new one. Builds not from a recipe are only reported.
func (a app) rebuildBroken(after string) {
	broken := brokenByInstall
	brokenByInstall = nil
	if len(broken) == 0 {
		return
	}
	builds := map[string]optBuild{}
	for _, b := range optBuilds(a.OptLayout()) {
		builds[b.Name] = b
	}
	for _, name := range broken {
		b, ok := builds[name]
		r, rok := forge.Parse(b.Origin)
		if !ok || !rok || r.Host != "recipe" {
			ui.Warn("%s lost a library through the upgrade of %s and is not a recipe build: rebuild it by hand", name, after)
			continue
		}
		ui.Info("%s: rebuilding %s against the new libraries of %s", name, b.Version, after)
		a.Opts.Bools["native"], a.Opts.Bools["build"], a.Opts.Bools["rebuild"] = true, true, true
		err := a.InstallForge(r)
		a.Opts.Bools["rebuild"] = false
		if err != nil {
			ui.Error("%s: %v", name, err)
		}
	}
}

func init() {
	cli.RegisterDoctorCheck(cli.DoctorCheck{Name: "opt", Order: 10, Run: func(a *cli.App) {
		if a.Native().LFS {
			doctorOpt()
		}
	}})
	cli.RegisterUpgradeStep(cli.UpgradeStep{Name: "opt builds", Order: 10, Run: func(a *cli.App) {
		if a.Native().LFS {
			app{a}.upgradeOptBuilds(a.Opts.Bool("builds") && !a.Dry())
		}
	}})
}

// followersOf adds to the names given the recipe builds that follow one of
// them (recipe follows = NAME), and those that follow those.
func (a app) followersOf(builds []optBuild, names []string) []string {
	if len(names) == 0 {
		return nil
	}
	out := slices.Clone(names)
	for changed := true; changed; {
		changed = false
		for _, b := range builds {
			r, ok := forge.Parse(b.Origin)
			if !ok || r.Host != "recipe" || slices.Contains(out, b.Name) {
				continue
			}
			if rec, err := a.findRecipe(r.Repo); err == nil && rec.Follows != "" {
				f := rec.Follows
				if slices.Contains(out, f) || slices.Contains(out, "sys:"+f) || slices.Contains(out, "opt:"+f) {
					out = append(out, b.Name)
					changed = true
				}
			}
		}
	}
	return out
}
