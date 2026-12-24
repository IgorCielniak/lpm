package hostcmd

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/IgorCielniak/lpm/internal/arch"
	"github.com/IgorCielniak/lpm/internal/build"
	"github.com/IgorCielniak/lpm/internal/cli"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/forge"
	"github.com/IgorCielniak/lpm/internal/fsx"
	"github.com/IgorCielniak/lpm/internal/recipe"
	"github.com/IgorCielniak/lpm/internal/ui"
)

// Machine recipes (package recipe): how this machine builds a package, so
// that lpm build recipe:NAME rebuilds it after the source tree is gone.

func init() {
	cli.Register(&cli.Command{Name: "recipes", Dry: cli.ReadOnly, DrySub: map[string]cli.DryMode{"bump": cli.DryRun, "new": cli.DryRun, "audit": cli.DryRun, "depends": cli.DryRun,
		"repo": cli.ReadOnly, "repo init": cli.DryRefused, "repo remote": cli.DryRefused, "repo sync": cli.DryRefused,
		"repo undo": cli.DryRun}, Args: "[list] | show NAME | check [NAME...] | bump NAME [VERSION] [--unverified] [-n] | new NAME URL | audit [NAME...] [--apply]",
		Help: "Machine recipes: how this machine builds a package, kept for rebuilding it later\n\n" +
			"A recipe lives in <config>/recipes/NAME (/etc/lpm/recipes/NAME for root): recipe.toml\n" +
			"says where the source comes from (an archive with its sha256 and an optional local\n" +
			"copy, or a git commit) and what this machine changes in it (patches, files, extra\n" +
			"archives); build.toml is an ordinary build override (system, steps, env; see\n" +
			"`lpm help build`) with the exact configure options. Build it with\n" +
			"  sudo lpm build --native recipe:NAME     (into /opt on Linux From Scratch)\n\n" +
			"  list         recipes, their version and source\n" +
			"  show NAME    the recipe, its patches and its build steps\n" +
			"  check        patches, files and local archive copies present and matching\n" +
			"  bump NAME [VERSION]  point an archive recipe at a new release (default: the one\n" +
			"               lpm upgrade reports), after checking the download (see below)\n" +
			"  new NAME URL [--version V] [--file F] [-n]  write a recipe for a release archive: downloads it\n" +
			"               and looks it up by hash in Gentoo (packages called NAME), Fedora\n" +
			"               (package NAME) and the BLFS book; a match verifies it and fills in\n" +
			"               checksums (and upstream, when the URL is not on a forge). Without\n" +
			"               a match it stops unless --unverified (you checked the file). --file F:\n" +
			"               the copy this machine has (the one it built from) instead of a download,\n" +
			"               looked up the same way, and the recipe's cache\n" +
			"  audit [NAME...] [--apply]  archive recipes that lpm upgrade --builds cannot\n" +
			"               upgrade (no checksums/signature, no release source) and the lines\n" +
			"               the distributions offer for them; --apply adds those lines\n" +
			"  new NAME --from lfs:PKG|blfs:PKG  a system recipe from the LFS or BLFS book: the\n" +
			"               download checked against the book's MD5 (and by hash in the\n" +
			"               distributions), patches in files/, the book's build steps as steps and\n" +
			"               its install steps as install (as root over an overlay of /)\n" +
			"  depends [NAME...] [--apply]  what the installed builds link (libraries of other\n" +
			"               recipes' builds) against their depends; --apply adds the missing ones\n" +
			"               (every build from a recipe adds them by itself)\n" +
			"  repo init | status | log [NAME] | undo [COMMIT] | remote URL [--key SSH-KEY] | sync\n" +
			"               the recipes as a git repository: after init, every change lpm makes\n" +
			"               to a recipe is a commit (upgrades, bumps, audit, depends, new recipes);\n" +
			"               undo reverts one; remote and sync keep a copy on a forge (--key: the\n" +
			"               SSH key root pushes with). After a successful build from a recipe lpm\n" +
			"               pushes by itself when nothing is uncommitted, every recipe parses and every\n" +
			"               recipe changed since the last push is built at its version and works (git\n" +
			"               config lpm.autopush false in the repository turns that off)\n\n" +
			"Run as a user, list, show, check and the lpm upgrade report also read the machine's\n" +
			"recipes in /etc/lpm/recipes (your own ~/.config/lpm/recipes come first).\n\n" +
			"recipe.toml keys: version, source, sha256, cache, git, commit, patches, files,\n" +
			"installed, notes, upstream, track, upgrade, checksums, signature, signing_key, depends\n" +
			"(recipes lpm upgrade --builds builds first; a program that loses a library through an\n" +
			"upgrade is rebuilt against the new one when it is a recipe build), target = \"system\"\n" +
			"(install into /usr as a system package: lpm help sys), follows = NAME or\n" +
			"pkg-config:MODULE (the version is that package's: lpm upgrade moves the recipe with it,\n" +
			"after it; harfbuzz-gir follows harfbuzz), and\n" +
			"an [extra] table: NAME = [url,\n" +
			"sha256, cache], unpacked next to the source tree (../NAME from the build steps), and\n" +
			"program = NAME (the source is a ready-to-run program: lpm install recipe:NAME as a\n" +
			"user puts it with the release binaries and exports it as NAME, no build; lpm upgrade\n" +
			"follows the recipe's version), and\n" +
			"an [arch] table: ARCH = [url, sha256, cache] (lpm's names: x86_64, aarch64, armv7, …),\n" +
			"the source on that architecture instead of source/sha256/cache (prebuilt releases);\n" +
			"lpm recipes bump moves and checks every one of them with the release.\n\n" +
			"Following upstream (git recipes): upstream = the repository new commits come from,\n" +
			"track = its branch. git may then be a bare mirror in /sources (git clone --bare;\n" +
			"--depth 1 keeps only one commit). lpm upgrade reports a newer commit on the branch;\n" +
			"sudo lpm upgrade --builds [NAME] fetches it into the mirror (as the mirror's owner),\n" +
			"sets commit and version in recipe.toml (the old file stays as recipe.toml.prev),\n" +
			"builds it into /opt/NAME/NEWVERSION and makes that current; the old version stays\n" +
			"for lpm opt switch. A version ending in -SHORTHASH keeps its base (0.18.0-dev-aa5d942f\n" +
			"becomes 0.18.0-dev-3eb15387), others become git-DATE-HASH. upgrade = \"manual\" builds\n" +
			"only when the recipe is named (for builds that take hours). A failed build puts the\n" +
			"recipe back.\n\n" +
			"New releases (archive recipes): lpm upgrade asks where the source URL comes from\n" +
			"(github.com, gitlab.com, codeberg.org) for the latest release, or upstream =\n" +
			"\"github:OWNER/REPO\" (gitlab:, codeberg:), \"blfs:ID\" (the BLFS book) or\n" +
			"\"mozilla:firefox\" (-esr, -beta, -devedition, -nightly: Mozilla's release list) or\n" +
			"\"gentoo:CATEGORY/PACKAGE\" (the newest version Gentoo's Manifest lists of the same file) for\n" +
			"other sources, and reports one newer than the installed version (1.6.12-bt, a\n" +
			"local revision, counts as newer than 1.6.12). sudo lpm upgrade --builds [NAME] then moves\n" +
			"the recipe to it and builds it (as lpm recipes bump + lpm build; a failed build puts\n" +
			"the recipe back), but only for recipes that can verify the download (checksums,\n" +
			"signature, signing_key below) and, with upgrade = \"manual\", only when named.\n\n" +
			"lpm recipes bump NAME [VERSION] moves an archive recipe to a release: the version in\n" +
			"the source URL and in the cache file name is replaced, the file is downloaded and\n" +
			"checked, and version, source, sha256 and cache are rewritten (the old file stays as\n" +
			"recipe.toml.prev); versioned doc directories in build.toml (.../share/doc/NAME-VERSION,\n" +
			"the books' --docdir) move to the new version. The check comes from the recipe ({version} is filled in, {series}\n" +
			"its major.minor: 4.24 of 4.24.2):\n" +
			"  checksums   = \"URL\"   a list of sha256/sha512 lines naming the file (matched on the\n" +
			"                        longest path suffix of the download URL)\n" +
			"  checksums   = \"gentoo:CATEGORY/PACKAGE\"   Gentoo's Manifest of that package must list\n" +
			"                        the file's SHA512 and size (any file name); until Gentoo\n" +
			"                        lists a release, lpm upgrade waits and downloads nothing\n" +
			"  checksums   = \"fedora:PACKAGE\"   the same against Fedora's sources file of the\n" +
			"                        package (rawhide, then the newest release branches, SHA512)\n" +
			"  checksums   = \"kernel.org:linux\"   the same against kernel.org's sha256sums.asc of the\n" +
			"                        release's series, signed by its checksum autosigner (pinned key)\n" +
			"  checksums   = \"arch:PACKAGE\"   the same against the sha256sums/sha512sums of Arch's\n" +
			"                        PKGBUILD of that release (its tag VERSION-1..3 in Arch's packaging)\n" +
			"  checksums   = \"blfs:ID\"   the same against the BLFS book's MD5 (a weak hash; the\n" +
			"                        book from lpm blfs update)\n" +
			"  signature   = \"URL\"   a detached OpenPGP signature over that list (or over the file)\n" +
			"  signing_key = \"FPR\"   the signer's fingerprint; the key comes from keys.openpgp.org\n" +
			"                        and is checked with sqv: a key with another fingerprint fails\n" +
			"Without checksums or signature, bump refuses unless --unverified (you checked the\n" +
			"download yourself). On any failure the download is deleted and the recipe is kept.",
		Run: func(c *cli.App) error { return cmdRecipes(app{c}) }})
}

func (a app) recipeRoot() string { return filepath.Join(a.Cfg.Paths.Config, "recipes") }

// systemRecipeRoot is where the machine's recipes are (root's recipeRoot).
// LPM_SYSTEM_RECIPES overrides it (tests); with LPM_ROOT there is none.
func systemRecipeRoot() string {
	if v := os.Getenv("LPM_SYSTEM_RECIPES"); v != "" {
		return v
	}
	if os.Getenv("LPM_ROOT") != "" {
		return ""
	}
	return "/etc/lpm/recipes"
}

// recipeRoots are the directories recipes are read from, first match wins:
// your own, then (when that is not the same directory) the machine's.
func (a app) recipeRoots() []string {
	own, sys := a.recipeRoot(), systemRecipeRoot()
	if sys == "" || filepath.Clean(sys) == filepath.Clean(own) {
		return []string{own}
	}
	return []string{own, sys}
}

// findRecipe loads recipe name from the first root that has it.
func (a app) findRecipe(name string) (*recipe.Recipe, error) {
	roots := a.recipeRoots()
	for _, root := range roots {
		if _, err := os.Stat(filepath.Join(root, name, "recipe.toml")); err == nil {
			return recipe.Load(root, name)
		}
	}
	if !recipe.ValidName(name) {
		return nil, fmt.Errorf("invalid recipe name %q", name)
	}
	return nil, fmt.Errorf("no recipe %s (looked in %s; lpm recipes lists them)", name, strings.Join(roots, ", "))
}

// listRecipes lists the recipes of all roots; a name in an earlier root hides
// the same name in a later one.
func (a app) listRecipes() ([]*recipe.Recipe, []error) {
	var out []*recipe.Recipe
	var errs []error
	seen := map[string]bool{}
	for _, root := range a.recipeRoots() {
		recs, es := recipe.List(root)
		errs = append(errs, es...)
		for _, r := range recs {
			if !seen[r.Name] {
				seen[r.Name] = true
				out = append(out, r)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, errs
}

// recipeArchive returns a verified local copy of an archive: the recipe's
// cache when it matches, else a download checked against sha256.
func (a app) recipeArchive(arc recipe.Archive) (string, error) {
	if arc.Cache != "" {
		if err := recipe.VerifySHA256(arc.Cache, arc.SHA256); err == nil {
			return arc.Cache, nil
		} else if _, statErr := os.Stat(arc.Cache); statErr == nil {
			return "", err // present but different: do not silently use another copy
		}
	}
	if arc.URL == "" {
		return "", fmt.Errorf("%s: %s is missing and the recipe has no source URL", arc.Name, arc.Cache)
	}
	dir := filepath.Join(a.Cfg.Paths.Cache, "recipes")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	dest := filepath.Join(dir, filepath.Base(arc.URL))
	if arc.Cache != "" {
		dest = filepath.Join(dir, filepath.Base(arc.Cache))
	}
	if _, err := a.Env.Fetch.Fetch(a.Ctx, []string{arc.URL}, dest, fetch.Opts{Checksum: "sha256:" + arc.SHA256, Label: filepath.Base(dest)}); err != nil {
		return "", err
	}
	return dest, nil
}

// recipePrebuilt is a recipe whose source is a ready-to-run program
// (program = NAME) for lpm install, or nil.
func (a app) recipePrebuilt(r *forge.Ref) (*cli.Prebuilt, error) {
	rec, err := a.loadRecipe(r)
	if err != nil || rec.Program == "" {
		return nil, err
	}
	src := rec.HostArchive()
	check := "sha256 " + src.SHA256 + " pinned in the recipe"
	if rec.Verified != "" {
		check += "; that release: " + rec.Verified
	}
	from := cmp.Or(src.URL, src.Cache)
	return &cli.Prebuilt{Version: rec.Version, Command: rec.Program, Source: from, Check: check, Asset: path.Base(from),
		Description: strings.TrimSpace(strings.SplitN(rec.Notes, "\n", 2)[0]),
		Fetch: func(dir string) error {
			file, err := a.recipeArchive(src)
			if err != nil {
				return err
			}
			if err := cli.UnpackAsset(file, filepath.Base(file), dir, rec.Program); err != nil {
				return err
			}
			if src.Cache == "" {
				os.Remove(file) // a download into lpm's cache: the program is the copy kept
			}
			return nil
		}}, nil
}

func (a app) loadRecipe(r *forge.Ref) (*recipe.Recipe, error) {
	rec, err := a.findRecipe(r.Repo)
	if err != nil {
		return nil, err
	}
	if r.Ref != "" && r.Ref != rec.Version {
		return nil, fmt.Errorf("the recipe builds %s %s, not %s", rec.Name, rec.Version, r.Ref)
	}
	r.Ref = rec.Version
	return rec, nil
}

// recipeSources assembles the source tree of a recipe in srcDir.
func (a app) recipeSources(r *forge.Ref, work, srcDir string) error {
	rec, err := a.loadRecipe(r)
	if err != nil {
		return err
	}
	if rec.Git != "" {
		if _, err := exec.LookPath("git"); err != nil {
			return errors.New("this recipe needs git, which is not installed")
		}
		for _, args := range [][]string{{"init", "-q", srcDir}, {"-C", srcDir, "fetch", "-q", "--depth", "1", rec.Git, rec.Commit},
			{"-C", srcDir, "-c", "advice.detachedHead=false", "checkout", "-q", "FETCH_HEAD"}} {
			cmd := exec.Command("git", args...)
			cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
			if err := cmd.Run(); err != nil {
				return fmt.Errorf("git %s: %v", strings.Join(args, " "), err)
			}
		}
		verifiedHow = "git commit " + rec.Commit + " (pinned in the recipe) from " + rec.Git
	} else {
		src := rec.HostArchive() // [arch]: this machine's source
		file, err := a.recipeArchive(src)
		if err != nil {
			return err
		}
		verifiedHow = "sha256 " + src.SHA256 + " pinned in the recipe"
		if src.URL != rec.Archive.URL || src.Cache != rec.Archive.Cache {
			verifiedHow += " for " + string(arch.Host())
		}
		if len(rec.Extra) > 0 {
			verifiedHow += fmt.Sprintf(" (and %d extra archive(s) by theirs)", len(rec.Extra))
		}
		if rec.Verified != "" {
			verifiedHow += "; that release: " + rec.Verified
		}
		if err := cli.UnpackAsset(file, filepath.Base(file), srcDir, rec.Name); err != nil {
			return err
		}
	}
	for _, x := range rec.Extra {
		file, err := a.recipeArchive(x)
		if err != nil {
			return err
		}
		if err := cli.UnpackAsset(file, filepath.Base(file), filepath.Join(work, x.Name), x.Name); err != nil {
			return err
		}
	}
	for _, f := range rec.Files {
		src, dst := filepath.Join(rec.Dir, "files", f), filepath.Join(srcDir, f)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := fsx.CopyFile(src, dst); err != nil {
			return err
		}
		if fi, err := os.Stat(src); err == nil {
			os.Chmod(dst, fi.Mode().Perm())
		}
		a.Env.Logf("recipe file %s", f)
	}
	for _, p := range rec.Patches {
		cmd := exec.Command("patch", "-p1", "--forward", "--batch", "-s", "-i", rec.PatchPath(p))
		cmd.Dir = srcDir
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("patch %s does not apply: %v\n%s", p, err, out)
		}
		ui.Info("applied %s", p)
	}
	if b, err := os.ReadFile(rec.BuildFile()); err == nil {
		if err := os.WriteFile(filepath.Join(srcDir, build.TreeOverrideFile), b, 0o644); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func cmdRecipes(a app) error {
	sub, args := "list", []string(nil)
	if len(a.Opts.Pos) > 0 {
		sub, args = a.Opts.Pos[0], a.Opts.Pos[1:]
	}
	roots := a.recipeRoots()
	switch sub {
	case "list":
		recs, errs := a.listRecipes()
		for _, e := range errs {
			ui.Warn("%v", e)
		}
		if len(recs) == 0 {
			ui.Info("no recipes in %s", strings.Join(roots, " or "))
			return nil
		}
		w := ui.Table(os.Stdout)
		for _, r := range recs {
			src := r.Archive.URL
			if r.Git != "" {
				src = r.Git + " @" + r.Commit[:12]
			} else if src == "" {
				src = r.Archive.Cache
			}
			extra := ""
			if n := len(r.Patches); n > 0 {
				extra = fmt.Sprintf(" +%d patch", n)
				if n > 1 {
					extra += "es"
				}
			}
			if n := len(r.Files); n > 0 {
				extra += fmt.Sprintf(" +%d file(s)", n)
			}
			where := ""
			if len(roots) > 1 {
				where = "\t" + ui.Dim(filepath.Dir(r.Dir))
			}
			fmt.Fprintf(w, "%s\t%s\t%s%s%s\n", ui.Bold(r.Name), ui.Green(r.Version), ui.Dim(src), extra, where)
		}
		return w.Flush()
	case "show":
		if len(args) != 1 {
			return errors.New("usage: lpm recipes show NAME")
		}
		r, err := a.findRecipe(args[0])
		if err != nil {
			return err
		}
		b, _ := os.ReadFile(filepath.Join(r.Dir, "recipe.toml"))
		fmt.Printf("%s\n%s\n", ui.Bold(filepath.Join(r.Dir, "recipe.toml")), strings.TrimSpace(string(b)))
		if bt, err := os.ReadFile(r.BuildFile()); err == nil {
			fmt.Printf("\n%s\n%s\n", ui.Bold(r.BuildFile()), strings.TrimSpace(string(bt)))
		}
		for _, p := range r.Patches {
			fmt.Printf("\n%s\n", ui.Bold("patch "+r.PatchPath(p)))
			if !filepath.IsAbs(p) {
				if pb, err := os.ReadFile(r.PatchPath(p)); err == nil {
					fmt.Println(strings.TrimSpace(string(pb)))
				}
			}
		}
		return nil
	case "bump":
		return a.recipeBump(args)
	case "new":
		return a.recipeNew(args)
	case "audit":
		return a.recipeAudit(args)
	case "depends":
		return a.recipeDepends(args)
	case "repo":
		return a.recipeRepoCmd(args)
	case "check":
		recs, errs := a.listRecipes()
		bad := len(errs)
		for _, e := range errs {
			ui.Error("%v", e)
		}
		found := map[string]bool{}
		for _, r := range recs {
			if len(args) > 0 && !slices.Contains(args, r.Name) {
				continue
			}
			found[r.Name] = true
			probs := r.Check()
			for _, d := range r.Depends {
				if _, err := a.findRecipe(d); err != nil {
					probs = append(probs, "depends on "+d+", which has no recipe")
				}
			}
			if len(probs) > 0 {
				bad++
				for _, p := range probs {
					fmt.Printf("%s %s: %s\n", ui.Mark(false), r.Name, p)
				}
			} else {
				fmt.Printf("%s %s %s\n", ui.Mark(true), r.Name, r.Version)
			}
		}
		for _, n := range args {
			if !found[n] {
				bad++
				fmt.Printf("%s %s: no recipe (looked in %s)\n", ui.Mark(false), n, strings.Join(roots, ", "))
			}
		}
		if bad > 0 {
			return &cli.ExitError{Code: 1}
		}
		return nil
	}
	return fmt.Errorf("unknown subcommand %q (lpm help recipes)", sub)
}
