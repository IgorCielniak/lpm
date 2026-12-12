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

// commitRecipe commits the changes to one recipe's directory (recipe.Changed).
func commitRecipe(dir, name, what string) {
	top := recipeRepo(dir)
	if top == "" {
		return
	}
	rel, err := filepath.Rel(top, dir)
	if err != nil {
		return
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
		if _, err := gitIn(top, "remote", "get-url", "origin"); err == nil {
			if err := run("remote", "set-url", "origin", args[0]); err != nil {
				return err
			}
		} else if err := run("remote", "add", "origin", args[0]); err != nil {
			return err
		}
		if k := a.Opts.Value("key"); k != "" {
			k, _ = filepath.Abs(k)
			if _, err := os.Stat(k); err != nil {
				return err
			}
			// root pushes with the user's key: git's own setting, in the repository;
			// the host keys the key's owner trusts (known_hosts next to it) are used too
			sshCmd := "ssh -i " + k + " -o IdentitiesOnly=yes -o BatchMode=yes"
			if kh := filepath.Join(filepath.Dir(k), "known_hosts"); fsx.IsDir(filepath.Dir(kh)) {
				if _, err := os.Stat(kh); err == nil {
					sshCmd += " -o UserKnownHostsFile=" + kh
				}
			}
			if err := run("config", "core.sshCommand", sshCmd); err != nil {
				return err
			}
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
