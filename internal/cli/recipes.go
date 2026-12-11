package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/IgorCielniak/lpm/internal/build"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/forge"
	"github.com/IgorCielniak/lpm/internal/recipe"
	"github.com/IgorCielniak/lpm/internal/ui"
)

// Machine recipes (package recipe): how this machine builds a package, so
// that lpm build recipe:NAME rebuilds it after the source tree is gone.

func init() {
	register(&command{name: "recipes", args: "[list] | show NAME | check [NAME...]",
		help: "Machine recipes: how this machine builds a package, kept for rebuilding it later\n\n" +
			"A recipe lives in <config>/recipes/NAME (/etc/lpm/recipes/NAME for root): recipe.toml\n" +
			"says where the source comes from (an archive with its sha256 and an optional local\n" +
			"copy, or a git commit) and what this machine changes in it (patches, files, extra\n" +
			"archives); build.toml is an ordinary build override (system, steps, env; see\n" +
			"`lpm help build`) with the exact configure options. Build it with\n" +
			"  sudo lpm build --native recipe:NAME     (into /opt on Linux From Scratch)\n\n" +
			"  list         recipes, their version and source\n" +
			"  show NAME    the recipe, its patches and its build steps\n" +
			"  check        patches, files and local archive copies present and matching\n\n" +
			"recipe.toml keys: version, source, sha256, cache, git, commit, patches, files,\n" +
			"installed, notes, upstream, track, upgrade, and an [extra] table: NAME = [url,\n" +
			"sha256, cache], unpacked next to the source tree (../NAME from the build steps).\n\n" +
			"Following upstream (git recipes): upstream = the repository new commits come from,\n" +
			"track = its branch. git may then be a bare mirror in /sources (git clone --bare;\n" +
			"--depth 1 keeps only one commit). lpm upgrade reports a newer commit on the branch;\n" +
			"sudo lpm upgrade --builds [NAME] fetches it into the mirror (as the mirror's owner),\n" +
			"sets commit and version in recipe.toml (the old file stays as recipe.toml.prev),\n" +
			"builds it into /opt/NAME/NEWVERSION and makes that current; the old version stays\n" +
			"for lpm opt switch. A version ending in -SHORTHASH keeps its base (0.18.0-dev-aa5d942f\n" +
			"becomes 0.18.0-dev-3eb15387), others become git-DATE-HASH. upgrade = \"manual\" builds\n" +
			"only when the recipe is named (for builds that take hours). A failed build puts the\n" +
			"recipe back.",
		run: cmdRecipes})
}

func (a *App) recipeRoot() string { return filepath.Join(a.Cfg.Paths.Config, "recipes") }

// recipeArchive returns a verified local copy of an archive: the recipe's
// cache when it matches, else a download checked against sha256.
func (a *App) recipeArchive(arc recipe.Archive) (string, error) {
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

func (a *App) loadRecipe(r *forge.Ref) (*recipe.Recipe, error) {
	rec, err := recipe.Load(a.recipeRoot(), r.Repo)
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
func (a *App) recipeSources(r *forge.Ref, work, srcDir string) error {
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
	} else {
		file, err := a.recipeArchive(rec.Archive)
		if err != nil {
			return err
		}
		if err := unpackAsset(file, filepath.Base(file), srcDir, rec.Name); err != nil {
			return err
		}
	}
	for _, x := range rec.Extra {
		file, err := a.recipeArchive(x)
		if err != nil {
			return err
		}
		if err := unpackAsset(file, filepath.Base(file), filepath.Join(work, x.Name), x.Name); err != nil {
			return err
		}
	}
	for _, f := range rec.Files {
		src, dst := filepath.Join(rec.Dir, "files", f), filepath.Join(srcDir, f)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := copyFile(src, dst); err != nil {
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

func cmdRecipes(a *App) error {
	sub, args := "list", []string(nil)
	if len(a.Opts.Pos) > 0 {
		sub, args = a.Opts.Pos[0], a.Opts.Pos[1:]
	}
	root := a.recipeRoot()
	switch sub {
	case "list":
		recs, errs := recipe.List(root)
		for _, e := range errs {
			ui.Warn("%v", e)
		}
		if len(recs) == 0 {
			ui.Info("no recipes in %s", root)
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
			fmt.Fprintf(w, "%s\t%s\t%s%s\n", ui.Bold(r.Name), ui.Green(r.Version), ui.Dim(src), extra)
		}
		return w.Flush()
	case "show":
		if len(args) != 1 {
			return errors.New("usage: lpm recipes show NAME")
		}
		r, err := recipe.Load(root, args[0])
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
	case "check":
		recs, errs := recipe.List(root)
		bad := len(errs)
		for _, e := range errs {
			ui.Error("%v", e)
		}
		for _, r := range recs {
			if len(args) > 0 && !contains(args, r.Name) {
				continue
			}
			if probs := r.Check(); len(probs) > 0 {
				bad++
				for _, p := range probs {
					fmt.Printf("%s %s: %s\n", mark(false), r.Name, p)
				}
			} else {
				fmt.Printf("%s %s %s\n", mark(true), r.Name, r.Version)
			}
		}
		if bad > 0 {
			return &exitError{code: 1}
		}
		return nil
	}
	return fmt.Errorf("unknown subcommand %q (lpm help recipes)", sub)
}
