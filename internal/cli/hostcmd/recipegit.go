package hostcmd

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/IgorCielniak/lpm/internal/fsx"
	"github.com/IgorCielniak/lpm/internal/recipe"
	"github.com/IgorCielniak/lpm/internal/ui"
)

// The recipes as a git repository: every change lpm makes to a recipe
// (upgrades, bumps, audit and depends additions, new recipes, the restore
// after a failed build) is a commit, so the recipes have a history, an undo
// and, with a remote, a copy elsewhere.

func init() { recipe.Changed = commitRecipe }

// gitIn runs git in dir and returns its trimmed output.
func gitIn(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	s := strings.TrimSpace(string(out))
	if err != nil {
		return s, fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, s)
	}
	return s, nil
}

// recipeRepo is the top of the git repository dir is in ("" when none).
func recipeRepo(dir string) string {
	if _, err := exec.LookPath("git"); err != nil {
		return ""
	}
	top, err := gitIn(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return ""
	}
	return top
}

// identity is -c options naming lpm as the committer when the repository
// has no user of its own.
func identity(top string) []string {
	if e, _ := gitIn(top, "config", "user.email"); e != "" {
		return nil
	}
	host, _ := os.Hostname()
	return []string{"-c", "user.name=lpm", "-c", "user.email=lpm@" + cmp.Or(host, "localhost")}
}

// commitRecipe commits the changes to one recipe's directory (recipe.Changed),
// its removal too.
func commitRecipe(dir, name, what string) {
	top := recipeRepo(dir)
	if top == "" {
		top = recipeRepo(filepath.Dir(dir)) // the directory is gone: removed
	}
	if top == "" {
		return
	}
	rel, err := filepath.Rel(top, dir)
	if err != nil {
		return
	}
	// a recipe written by hand and not committed yet comes in with the
	// change: the message says so (not just "depends = [glibc]")
	tracked, _ := gitIn(top, "ls-files", "--", rel)
	if tracked == "" && !strings.Contains(what, "new recipe") {
		if _, err := os.Stat(dir); err == nil {
			what = "new recipe (" + what + ")"
		}
	}
	if _, err := gitIn(top, "add", "-A", "--", rel); err != nil {
		ui.Warn("recipes repository: %v", err)
		return
	}
	if _, err := gitIn(top, "diff", "--cached", "--quiet", "--", rel); err == nil {
		return // nothing changed
	}
	args := append(identity(top), "commit", "-q", "-m", name+": "+what, "--", rel)
	if _, err := gitIn(top, args...); err != nil {
		ui.Warn("recipes repository: %v", err)
	}
}

const recipesGitignore = `# lpm's backups next to recipes (the repository has the history)
*.prev
*.before-*
*.tmp
*.lpm-tmp
`

// recipeRepoCmd is lpm recipes repo …: the recipes as a git repository.
func (a app) recipeRepoCmd(args []string) error {
	dir := a.recipeRoot()
	if _, err := exec.LookPath("git"); err != nil {
		return errors.New("the recipes repository needs git, which is not installed")
	}
	sub := "status"
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	top := recipeRepo(dir)
	if sub != "init" && top == "" {
		return fmt.Errorf("%s is not a git repository yet (lpm recipes repo init)", dir)
	}
	run := func(args ...string) error {
		out, err := gitIn(top, args...)
		if out != "" {
			fmt.Println(out)
		}
		return err
	}
	switch sub {
	case "init":
		if top != "" {
			return fmt.Errorf("%s is in the git repository %s already", dir, top)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if _, err := gitIn(dir, "init", "-q", "-b", "main"); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(recipesGitignore), 0o644); err != nil {
			return err
		}
		if _, err := gitIn(dir, "add", "-A"); err != nil {
			return err
		}
		n, _ := gitIn(dir, "ls-files")
		recipes := map[string]bool{}
		for _, f := range strings.Split(n, "\n") {
			if d, _, ok := strings.Cut(f, "/"); ok {
				recipes[d] = true
			}
		}
		if _, err := gitIn(dir, append(identity(dir), "commit", "-q", "-m", fmt.Sprintf("the recipes of this machine (%s)", ui.NOf(len(recipes), "recipe")))...); err != nil {
			return err
		}
		ui.Info("%s is a git repository now (%s); lpm commits every change it makes to a recipe", dir, ui.NOf(len(recipes), "recipe"))
		ui.Info("a copy elsewhere: lpm recipes repo remote URL [--key SSH-KEY], then lpm recipes repo sync")
		return nil
	case "status":
		fmt.Printf("%s (git repository %s)\n", dir, top)
		if r, _ := gitIn(top, "remote", "get-url", "origin"); r != "" {
			fmt.Printf("remote  %s\n", r)
			if ab, err := gitIn(top, "rev-list", "--left-right", "--count", "HEAD...@{upstream}"); err == nil {
				if f := strings.Fields(ab); len(f) == 2 {
					fmt.Printf("        %s ahead, %s behind (lpm recipes repo sync)\n", f[0], f[1])
				}
			}
		}
		if err := run("status", "--short"); err != nil {
			return err
		}
		return run("log", "--oneline", "-5")
	case "log":
		args = append([]string{"log", "--format=%h %ad %s", "--date=short"}, args...)
		if len(args) > 3 {
			args = append(args[:3], append([]string{"--"}, args[3:]...)...)
		}
		return run(args...)
	case "undo":
		if len(args) > 1 {
			return errors.New("usage: lpm recipes repo undo [COMMIT]")
		}
		c := "HEAD"
		if len(args) == 1 {
			c = args[0]
		}
		subject, err := gitIn(top, "log", "-1", "--format=%h %s", c)
		if err != nil {
			return err
		}
		fmt.Printf("revert %s\n", subject)
		if a.Dry() || !ui.Confirm("Revert it (a new commit undoes it)?") {
			return nil
		}
		return run(append(identity(top), "revert", "--no-edit", c)...)
	case "remote":
		if len(args) != 1 {
			return errors.New("usage: lpm recipes repo remote URL [--key SSH-KEY]")
		}
		if err := setGitRemote(top, args[0], a.Opts.Value("key")); err != nil {
			return err
		}
		ui.Info("remote origin: %s (lpm recipes repo sync pushes there)", args[0])
		return nil
	case "sync":
		if _, err := gitIn(top, "remote", "get-url", "origin"); err != nil {
			return errors.New("no remote yet (lpm recipes repo remote URL [--key SSH-KEY])")
		}
		if out, err := gitIn(top, "ls-remote", "--heads", "origin", "main"); err == nil && out != "" {
			if err := run(append(identity(top), "pull", "--rebase", "-q", "origin", "main")...); err != nil {
				return err
			}
		}
		if err := run("push", "-q", "-u", "origin", "main"); err != nil {
			return err
		}
		ui.Info("the recipes are in sync with origin")
		return nil
	}
	return fmt.Errorf("unknown subcommand %q (lpm recipes repo init | status | log [NAME] | undo [COMMIT] | remote URL [--key FILE] | sync)", sub)
}

// autoPushRecipes pushes the recipes to their remote after a successful
// build from a recipe, when everything is in order: nothing uncommitted,
// every recipe parses, and every recipe that changed since the last push has
// its current version installed and working (an /opt build without missing
// libraries, a system package whose files are as installed). The push is a
// fast-forward only; anything else is reported and left to lpm recipes repo
// sync. git config lpm.autopush false (in the repository) turns it off.
func (a app) autoPushRecipes() {
	if a.Dry() {
		return
	}
	top := recipeRepo(a.recipeRoot())
	if top == "" {
		return
	}
	if v, _ := gitIn(top, "config", "--bool", "lpm.autopush"); v == "false" {
		return
	}
	if _, err := gitIn(top, "remote", "get-url", "origin"); err != nil {
		return // no remote: nothing to push to
	}
	skip := func(why string) {
		ui.Info("recipes not pushed: %s (lpm recipes repo sync pushes them)", why)
	}
	if st, err := gitIn(top, "status", "--porcelain"); err != nil || st != "" {
		skip("the repository has uncommitted changes")
		return
	}
	if _, errs := a.listRecipes(); len(errs) > 0 {
		skip(fmt.Sprintf("%s does not parse", ui.NOf(len(errs), "recipe")))
		return
	}
	// what changed since the last push (everything, before the first)
	base := "origin/main"
	if _, err := gitIn(top, "rev-parse", "--verify", "-q", base); err != nil {
		base = ""
	}
	var changed string
	if base != "" {
		ahead, err := gitIn(top, "rev-list", "--count", base+"..HEAD")
		if err != nil || ahead == "0" {
			return // nothing to push
		}
		changed, _ = gitIn(top, "diff", "--name-only", base, "HEAD")
	} else {
		changed, _ = gitIn(top, "ls-files")
	}
	dirs := map[string]bool{}
	for _, f := range strings.Split(changed, "\n") {
		if d, _, ok := strings.Cut(f, "/"); ok && d != "" {
			dirs[d] = true
		}
	}
	for d := range dirs {
		if why := a.recipeNotWorking(d); why != "" {
			skip(why)
			return
		}
	}
	if _, err := gitIn(top, "push", "-q", "origin", "HEAD:main"); err != nil {
		ui.Warn("pushing the recipes failed: %v (lpm recipes repo sync)", err)
		return
	}
	gitIn(top, "fetch", "-q", "origin") // the tracking ref for the next comparison
	ui.Info("recipes pushed to %s", firstLine(mustGit(top, "remote", "get-url", "origin")))
}

// recipeNotWorking says why recipe name (a directory of the recipes) is not
// built and working at its current version; "" when it is, or when it is
// gone or not a recipe.
func (a app) recipeNotWorking(name string) string {
	rec, err := a.findRecipe(name)
	if err != nil {
		if _, serr := os.Stat(filepath.Join(a.recipeRoot(), name, "recipe.toml")); serr != nil {
			return "" // removed, or not a recipe directory
		}
		return fmt.Sprintf("recipe %s does not parse: %v", name, err)
	}
	if rec.Target == "system" {
		s := a.sysStore()
		p, err := s.Load(name)
		if err != nil || p.Version != rec.Version {
			return fmt.Sprintf("recipe %s %s is not installed yet", name, rec.Version)
		}
		probs, _ := s.Verify(name)
		for _, pr := range probs {
			if pr.What != "config" {
				return fmt.Sprintf("system package %s has a problem (%s %s; lpm sys check)", name, pr.Path, pr.What)
			}
		}
		return ""
	}
	l := a.OptLayout()
	for _, b := range optBuilds(l) {
		if b.Origin != "recipe:"+name { // the /opt name can differ from the recipe's
			continue
		}
		if b.Ref != rec.Version {
			return fmt.Sprintf("recipe %s %s is not built yet (%s is)", name, rec.Version, b.Ref)
		}
		if miss, _ := l.MissingLibs(b.Name); len(miss) > 0 {
			return fmt.Sprintf("the build of %s misses %s", name, miss[0].Lib)
		}
		return ""
	}
	return fmt.Sprintf("recipe %s %s is not built yet", name, rec.Version)
}

func mustGit(dir string, args ...string) string {
	out, _ := gitIn(dir, args...)
	return out
}

func firstLine(s string) string {
	l, _, _ := strings.Cut(s, "\n")
	return l
}

// setGitRemote sets the repository's remote origin to url; key: the SSH
// key to push with (root pushes with the user's key: git's own setting, in
// the repository; the host keys the key's owner trusts, known_hosts next
// to it, are used too).
func setGitRemote(top, url, key string) error {
	if _, err := gitIn(top, "remote", "get-url", "origin"); err == nil {
		if _, err := gitIn(top, "remote", "set-url", "origin", url); err != nil {
			return err
		}
	} else if _, err := gitIn(top, "remote", "add", "origin", url); err != nil {
		return err
	}
	if key == "" {
		return nil
	}
	k, _ := filepath.Abs(key)
	if _, err := os.Stat(k); err != nil {
		return err
	}
	sshCmd := "ssh -i " + k + " -o IdentitiesOnly=yes -o BatchMode=yes"
	if kh := filepath.Join(filepath.Dir(k), "known_hosts"); fsx.IsDir(filepath.Dir(kh)) {
		if _, err := os.Stat(kh); err == nil {
			sshCmd += " -o UserKnownHostsFile=" + kh
		}
	}
	_, err := gitIn(top, "config", "core.sshCommand", sshCmd)
	return err
}
