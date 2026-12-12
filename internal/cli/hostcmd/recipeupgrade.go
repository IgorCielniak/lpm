package hostcmd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/IgorCielniak/lpm/internal/forge"
	"github.com/IgorCielniak/lpm/internal/recipe"
	"github.com/IgorCielniak/lpm/internal/ui"
	"github.com/IgorCielniak/lpm/internal/version"
)

// Git recipes that track an upstream branch (recipe.toml: upstream, track).
// lpm upgrade asks upstream for the branch's commit and reports a newer one;
// lpm upgrade --builds fetches it into the recipe's git mirror (usually a bare
// repository in /sources), points the recipe at it and builds it into
// /opt/NAME/NEWVERSION, which becomes current. The previous version stays.

// recipeGit runs git in a recipe's mirror as the mirror's owner, so root
// never runs git (hooks, config) in a repository a user can change.
func recipeGit(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	env := []string{"PATH=" + os.Getenv("PATH"), "LANG=C", "GIT_TERMINAL_PROMPT=0"}
	home := os.Getenv("HOME")
	if os.Geteuid() == 0 {
		var st syscall.Stat_t
		if err := syscall.Stat(dir, &st); err != nil {
			return "", err
		}
		if st.Uid != 0 {
			cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: st.Uid, Gid: st.Gid}}
			home = "/"
			if u, err := user.LookupId(strconv.Itoa(int(st.Uid))); err == nil {
				home = u.HomeDir
			}
		}
	}
	cmd.Env = append(env, "HOME="+home)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

// upstreamCommit asks upstream for the commit at the tip of branch.
func upstreamCommit(ctx context.Context, upstream, branch string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "ls-remote", "--", upstream, "refs/heads/"+branch)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git ls-remote %s: %v", upstream, err)
	}
	f := strings.Fields(string(out))
	if len(f) < 2 || !recipe.IsCommit(f[0]) {
		return "", fmt.Errorf("%s has no branch %s", upstream, branch)
	}
	return f[0], nil
}

// upgradeTrackedRecipe reports or (rebuild) builds a newer upstream commit of
// a tracked git recipe whose current version is installed as /opt/NAME/cur.
func (a app) upgradeTrackedRecipe(name, cur string, rec *recipe.Recipe, rebuild bool) {
	if _, held := a.Global.Holds[kindOf(rec).prefix+":"+name]; held {
		ui.Info("%s: held at %s", name, cur)
		return
	}
	next, err := upstreamCommit(a.Ctx, rec.Upstream, rec.Track)
	if err != nil {
		ui.Warn("%s: %v", name, err)
		return
	}
	if next == rec.Commit {
		a.Env.Logf("%s: %s is the newest commit on %s", name, rec.Commit[:8], rec.Track)
		return
	}
	named := slices.Contains(a.Opts.Pos, name) || slices.Contains(a.Opts.Pos, kindOf(rec).prefix+":"+name) || slices.Contains(namedBuilds, name)
	if !rebuild || (rec.Upgrade == "manual" && !named) {
		how := "sudo lpm upgrade --builds " + name
		if rec.Upgrade == "manual" {
			how += "; recipe upgrade = \"manual\": rebuilt only when named"
		}
		ui.Info("%s (%s, follows %s): %s → %s (%s)", name, kindOf(rec).label, rec.Track, rec.Commit[:8], next[:8], how)
		return
	}
	if err := a.buildTrackedRecipe(name, cur, rec, next); err != nil {
		ui.Error("%s: %v", name, err)
	}
}

func (a app) buildTrackedRecipe(name, cur string, rec *recipe.Recipe, next string) error {
	if os.Geteuid() != 0 && os.Getenv("LPM_OPT_ROOT") == "" {
		return errors.New("installing a build needs root (sudo lpm upgrade --builds …)")
	}
	ctx, cancel := context.WithTimeout(a.Ctx, 2*time.Hour)
	defer cancel()
	fetch := []string{"fetch", "-q", "--no-tags"}
	if sh, _ := recipeGit(ctx, rec.Git, "rev-parse", "--is-shallow-repository"); sh == "true" {
		fetch = append(fetch, "--depth", "1")
	}
	ui.Info("%s: fetching %s %s into %s", name, rec.Upstream, rec.Track, rec.Git)
	if _, err := recipeGit(ctx, rec.Git, append(fetch, "--", rec.Upstream, "+refs/heads/"+rec.Track+":refs/heads/"+rec.Track)...); err != nil {
		return err
	}
	got, err := recipeGit(ctx, rec.Git, "rev-parse", "--verify", "refs/heads/"+rec.Track+"^{commit}")
	if err != nil {
		return err
	}
	if got != next { // the branch moved between ls-remote and fetch: build what was fetched
		next = got
	}
	date, err := recipeGit(ctx, rec.Git, "log", "-1", "--format=%cd", "--date=format:%Y%m%d", next)
	if err != nil {
		return err
	}
	ver := recipe.NextVersion(rec.Version, rec.Commit, next, date)
	what := next[:8]
	if n, err := recipeGit(ctx, rec.Git, "rev-list", "--count", rec.Commit+".."+next); err == nil {
		what += " (" + n + " new commits)"
	}
	ui.Info("%s: building %s %s, was %s", name, ver, what, cur)
	prevVer, prevCommit := rec.Version, rec.Commit
	if err := rec.SetCommit(next, ver); err != nil {
		return err
	}
	r, ok := forge.Parse("recipe:" + name)
	if !ok {
		return fmt.Errorf("recipe:%s: not a build spec", name)
	}
	a.Opts.Bools["native"], a.Opts.Bools["build"] = true, true
	if err := a.InstallForge(r); err != nil {
		if rerr := rec.RestorePrev(); rerr != nil {
			ui.Warn("%s: restoring the recipe: %v (the previous one is recipe.toml.prev)", name, rerr)
		} else {
			ui.Info("%s: the recipe points at %s (%s) again", name, prevVer, prevCommit[:8])
		}
		return err
	}
	previousNote(name, cur, rec)
	a.rebuildBroken(name)
	return nil
}

// Archive recipes (source + sha256): lpm upgrade reports a newer release where
// the recipe's ReleaseSource publishes one (GitHub/GitLab/Codeberg releases, the
// BLFS book, Mozilla). lpm upgrade --builds moves the recipe to it and builds it
// (lpm recipes bump, then lpm build) only when the recipe says how to verify a
// new download (checksums/signature/signing_key): an unverified new sha256 is
// never written for you.

// latestRecipeRelease returns the newest released version of an archive
// recipe and where it was found; "" when there is none to compare.
func (a app) latestRecipeRelease(name string, rec *recipe.Recipe) (string, string, error) {
	if rec.Follows != "" {
		v, err := a.followedVersion(rec.Follows)
		return v, rec.Follows + " (followed)", err
	}
	src := rec.ReleaseSource()
	if src == "" {
		return "", "", nil
	}
	if prod, ok := strings.CutPrefix(src, "mozilla:"); ok {
		return a.mozillaRelease(prod)
	}
	if u, ok := strings.CutPrefix(src, "version:"); ok { // a plain-text "latest" file
		b, err := a.Env.Fetch.Get(a.Ctx, u, nil)
		if err != nil {
			return "", src, err
		}
		v := strings.TrimPrefix(strings.TrimSpace(string(b)), "v")
		if !versionLikeRE.MatchString(v) {
			return "", src, fmt.Errorf("%s does not give a version (%.40q)", u, v)
		}
		return v, u, nil
	}
	if src == "golang:" {
		return a.golangRelease()
	}
	if name, ok := strings.CutPrefix(src, "crates:"); ok {
		return a.cratesRelease(name)
	}
	if atom, ok := strings.CutPrefix(src, "gentoo:"); ok {
		return a.gentooRelease(atom, rec)
	}
	if id, ok := strings.CutPrefix(src, "lfs:"); ok {
		book, err := a.lfsIndex()
		if err != nil {
			return "", src, fmt.Errorf("no LFS book (lpm lfs sync fetches it)")
		}
		p := book.Pkgs[id]
		if p == nil || p.Version == "" {
			return "", src, fmt.Errorf("LFS %s has no package %s", book.Release, id)
		}
		return p.Version, "LFS " + book.Release, nil
	}
	if id, ok := strings.CutPrefix(src, "blfs:"); ok {
		book, err := a.blfsIndex()
		if err != nil {
			return "", src, fmt.Errorf("no BLFS index (lpm blfs update fetches it)")
		}
		p := book.Pkgs[id]
		if p == nil || p.Version == "" {
			return "", src, fmt.Errorf("BLFS %s has no package %s", book.Release, id)
		}
		return p.Version, "BLFS " + book.Release, nil
	}
	r, ok := forge.Parse(src)
	if !ok {
		return "", src, fmt.Errorf("upstream %q is not a forge project", src)
	}
	rel, err := a.ForgeClient().LatestRelease(a.Ctx, r, "")
	if err != nil || rel == nil {
		return "", src, err
	}
	project := r.Repo
	if i := strings.LastIndex(project, "/"); i >= 0 {
		project = project[i+1:]
	}
	return recipe.ReleaseVersion(rel.Tag, project), src, nil
}

// upgradeArchiveRecipe reports, or with --builds builds, a release of an
// archive recipe newer than the installed version cur (version comparison as
// dpkg: 1.6.12-bt, a local revision of 1.6.12, is older than 1.6.13 and newer
// than 1.6.12). Building needs a verifiable recipe; upgrade = "manual" builds
// only when the recipe is named.
func (a app) upgradeArchiveRecipe(name, cur string, rec *recipe.Recipe, rebuild bool) {
	if _, held := a.Global.Holds[kindOf(rec).prefix+":"+name]; held {
		return
	}
	latest, src, err := a.latestRecipeRelease(name, rec)
	if err != nil {
		// said, not only logged: a report that skips what it could not check looks like "all current"
		ui.Warn("%s: could not check for new releases (%s: %v)", name, src, err)
		return
	}
	if rec.Follows != "" && latest != "" && (version.Dpkg{}).Compare(latest, cur) < 0 {
		// what it follows went back (lpm sys undo): rebuilding at that version is a decision
		ui.Info("%s (%s): %s installed, but %s is %s (sudo lpm recipes bump %s %s, then build it)", name, kindOf(rec).label, cur, rec.Follows, latest, rec.Name, latest)
		return
	}
	if latest == "" || (version.Dpkg{}).Compare(latest, cur) <= 0 {
		a.Env.Logf("%s: %s is the newest release (%s)", name, cur, src)
		return
	}
	verifiable := rec.Checksums != "" || rec.Signature != ""
	named := slices.Contains(a.Opts.Pos, name) || slices.Contains(a.Opts.Pos, kindOf(rec).prefix+":"+name) || slices.Contains(namedBuilds, name)
	if where, files, ok, err := a.distroFiles(rec, latest); ok {
		// verified against a distribution: wait until it lists the release (no download before)
		if err != nil {
			ui.Info("%s (%s): %s installed, %s released %s (%s, which verifies it, is unavailable: %v)", name, kindOf(rec).label, cur, src, latest, where, err)
			return
		}
		if !distLists(files, latest) {
			ui.Info("%s (%s): %s installed, %s released %s (waiting for %s to list it: the download is verified against it)", name, kindOf(rec).label, cur, src, latest, where)
			return
		}
	}
	if !rebuild || !verifiable || (rec.Upgrade == "manual" && !named) {
		how := "sudo lpm upgrade --builds " + name
		switch {
		case !verifiable:
			how = "the recipe cannot verify a new download: check it, then sudo lpm recipes bump " + rec.Name +
				" --unverified && sudo lpm build --native recipe:" + rec.Name +
				"; or give the recipe checksums/signature/signing_key for automatic upgrades"
		case rec.Upgrade == "manual":
			how += "; recipe upgrade = \"manual\": built only when named"
		}
		ui.Info("%s (%s): %s installed, %s released %s (%s)", name, kindOf(rec).label, cur, src, latest, how)
		return
	}
	if err := a.buildArchiveRecipe(name, cur, rec, latest); err != nil {
		ui.Error("%s: %v", name, err)
	}
}

// buildArchiveRecipe moves an archive recipe to release next (verified) and
// builds it into /opt/NAME/NEXT, which becomes current. A failed build puts the
// previous recipe back; the previous version stays installed.
func (a app) buildArchiveRecipe(name, cur string, rec *recipe.Recipe, next string) error {
	if os.Geteuid() != 0 && os.Getenv("LPM_OPT_ROOT") == "" {
		return errors.New("installing a build needs root (sudo lpm upgrade --builds …)")
	}
	prev := rec.Version
	if _, err := a.applyBump(rec, next); err != nil {
		return err
	}
	ui.Info("%s: building %s, was %s", name, next, cur)
	r, ok := forge.Parse("recipe:" + name)
	if !ok {
		return fmt.Errorf("recipe:%s: not a build spec", name)
	}
	a.Opts.Bools["native"], a.Opts.Bools["build"] = true, true
	if err := a.InstallForge(r); err != nil {
		if rerr := rec.RestorePrev(); rerr != nil {
			ui.Warn("%s: restoring the recipe: %v (the previous one is recipe.toml.prev)", name, rerr)
		} else {
			ui.Info("%s: the recipe points at %s again", name, prev)
		}
		return err
	}
	previousNote(name, cur, rec)
	a.rebuildBroken(name)
	return nil
}

// mozillaProductDetails is Mozilla's list of current Firefox versions;
// LPM_MOZILLA_PRODUCT_DETAILS overrides it (tests).
var mozillaProductDetails = func() string {
	if u := os.Getenv("LPM_MOZILLA_PRODUCT_DETAILS"); u != "" {
		return u
	}
	return "https://product-details.mozilla.org/1.0/firefox_versions.json"
}()

// mozillaRelease returns the current version of a Firefox channel
// (upstream = "mozilla:firefox", "mozilla:firefox-esr", …).
func (a app) mozillaRelease(prod string) (string, string, error) {
	key := map[string]string{
		"firefox":            "LATEST_FIREFOX_VERSION",
		"firefox-esr":        "FIREFOX_ESR",
		"firefox-beta":       "LATEST_FIREFOX_RELEASED_DEVEL_VERSION",
		"firefox-devedition": "FIREFOX_DEVEDITION",
		"firefox-nightly":    "FIREFOX_NIGHTLY",
	}[prod]
	where := "Mozilla (" + prod + ")"
	if key == "" {
		return "", where, fmt.Errorf("unknown Mozilla product %q", prod)
	}
	b, err := a.Env.Fetch.Get(a.Ctx, mozillaProductDetails, nil)
	if err != nil {
		return "", where, err
	}
	var versions map[string]string
	if err := json.Unmarshal(b, &versions); err != nil {
		return "", where, fmt.Errorf("%s: %v", mozillaProductDetails, err)
	}
	if versions[key] == "" {
		return "", where, fmt.Errorf("%s has no %s", mozillaProductDetails, key)
	}
	return versions[key], where, nil
}

// gentooRelease finds the newest version of an archive recipe in Gentoo's
// Manifest: the file Gentoo lists for the recipe's current source (same SHA512
// and size, under Gentoo's name for it) is the pattern, and the other files
// of that pattern are its other versions. Pre-releases (rc, alpha, beta, pre,
// dev, git, snapshot, 3.3.0b1) are left out.
func (a app) gentooRelease(atom string, rec *recipe.Recipe) (string, string, error) {
	where := "Gentoo (" + atom + ")"
	// the recipe's own file (its cache, or the download checked against its
	// sha256): its hash finds Gentoo's name for it
	local, err := a.recipeArchive(rec.Archive)
	if err != nil {
		return "", where, err
	}
	size, sum, err := fileSizeSHA512(local)
	if err != nil {
		return "", where, err
	}
	dists, err := a.gentooManifest(atom)
	if err != nil {
		return "", where, err
	}
	mine := ""
	for _, d := range dists {
		if d.SHA512 == sum && d.Size == size {
			mine = d.Name
		}
	}
	rel, _ := rec.SourceVersion() // 1.6.12 for a local build 1.6.12-bt
	if mine == "" {
		// Gentoo dropped this release: its other releases named like ours
		// (pygobject-3.56.3.tar.gz) still give the newest one
		if own := path.Base(rec.Archive.URL); strings.Contains(own, rel) {
			mine = own
		}
	}
	if mine == "" || !strings.Contains(mine, rel) {
		return "", where, fmt.Errorf("Gentoo's Manifest does not list %s (version %s)", filepath.Base(local), rel)
	}
	i := strings.Index(mine, rel)
	pat, err := regexp.Compile("^" + regexp.QuoteMeta(mine[:i]) + `([0-9][0-9A-Za-z.+_~-]*?)` + regexp.QuoteMeta(mine[i+len(rel):]) + "$")
	if err != nil {
		return "", where, err
	}
	best := ""
	for _, d := range dists {
		m := pat.FindStringSubmatch(d.Name)
		if m == nil || gentooPreRE.MatchString(m[1]) {
			continue
		}
		if best == "" || (version.Dpkg{}).Compare(m[1], best) > 0 {
			best = m[1]
		}
	}
	return best, where, nil
}

// pre-releases: rc, alpha, beta, pre, dev, git, snapshot, and Python-style 3.3.0b1 / 1.0a2
var gentooPreRE = regexp.MustCompile(`(?i)(rc|alpha|beta|pre|dev|git|snap|[0-9](a|b)[0-9])`)

// recipeKind is how a recipe's builds are installed.
type recipeKind struct {
	label  string // in lpm upgrade's report
	prefix string // of its package specs and holds: opt:NAME, sys:NAME
	system bool
}

// kindOf: into /opt (the default), or into the system (target = "system").
func kindOf(rec *recipe.Recipe) recipeKind {
	if rec.Target == "system" {
		return recipeKind{"system package from a recipe", "sys", true}
	}
	return recipeKind{"/opt build from a recipe", "opt", false}
}

// previousNote says how to go back after a build replaced version cur.
func previousNote(name, cur string, rec *recipe.Recipe) {
	if kindOf(rec).system {
		ui.Info("%s: %s was replaced; `lpm sys undo` puts it back", name, cur)
		return
	}
	ui.Info("%s: the previous version stays in /opt/%s/%s (`lpm opt switch %s %s` goes back, `lpm opt remove %s %s` deletes it)",
		name, name, cur, name, cur, name, cur)
}

// followedVersion is the installed version of what a recipe follows: a
// system package, an /opt build, or pkg-config:MODULE.
func (a app) followedVersion(f string) (string, error) {
	if mod, ok := strings.CutPrefix(f, "pkg-config:"); ok {
		pcPath, _ := lfsSearchPaths()
		cmd := exec.Command("pkg-config", "--modversion", mod)
		cmd.Env = append(os.Environ(), "PKG_CONFIG_PATH="+pcPath)
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("pkg-config does not know %s", mod)
		}
		return strings.TrimSpace(string(out)), nil
	}
	if p, err := a.sysStore().Load(f); err == nil {
		return p.Version, nil
	}
	if pkgs, err := a.OptLayout().List(); err == nil {
		for _, p := range pkgs {
			if p.Name == f && p.Current != "" {
				return p.Current, nil
			}
		}
	}
	return "", fmt.Errorf("%s is not installed (no system package or /opt build of that name)", f)
}

// namedBuilds: the builds lpm upgrade NAME… concerns, with those that follow
// a named one (set by upgradeOptBuilds for this run)
var namedBuilds []string

var versionLikeRE = regexp.MustCompile(`^[0-9][0-9A-Za-z.+~-]{0,40}$`)

// golangDL is go.dev's list of current Go releases (LPM_GOLANG_DL in tests).
var golangDL = cmp.Or(os.Getenv("LPM_GOLANG_DL"), "https://go.dev/dl/?mode=json")

// golangRelease is the newest stable Go (upstream = "golang:").
func (a app) golangRelease() (string, string, error) {
	where := "go.dev"
	b, err := a.Env.Fetch.Get(a.Ctx, golangDL, nil)
	if err != nil {
		return "", where, err
	}
	var rels []struct {
		Version string `json:"version"`
		Stable  bool   `json:"stable"`
	}
	if err := json.Unmarshal(b, &rels); err != nil {
		return "", where, err
	}
	best := ""
	for _, r := range rels {
		v := strings.TrimPrefix(r.Version, "go")
		if r.Stable && (best == "" || (version.Dpkg{}).Compare(v, best) > 0) {
			best = v
		}
	}
	if best == "" {
		return "", where, errors.New("go.dev lists no stable release")
	}
	return best, where, nil
}

// cratesAPI is crates.io's API (LPM_CRATES_API in tests).
var cratesAPI = cmp.Or(os.Getenv("LPM_CRATES_API"), "https://crates.io/api/v1/crates")

// cratesRelease is the newest stable version of a crate (upstream = "crates:NAME").
func (a app) cratesRelease(name string) (string, string, error) {
	where := "crates.io (" + name + ")"
	b, err := a.Env.Fetch.Get(a.Ctx, cratesAPI+"/"+url.PathEscape(name), nil)
	if err != nil {
		return "", where, err
	}
	var doc struct {
		Crate struct {
			MaxStable string `json:"max_stable_version"`
		} `json:"crate"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return "", where, err
	}
	if doc.Crate.MaxStable == "" {
		return "", where, errors.New("crates.io gives no stable version")
	}
	return doc.Crate.MaxStable, where, nil
}
