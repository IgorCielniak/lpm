package forge

import (
	"context"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// GitHub's API allows 60 unauthenticated requests an hour, which a system
// with many GitHub recipes exhausts in one lpm upgrade. GITHUB_TOKEN or
// GH_TOKEN are used when set; otherwise the token of the GitHub CLI's login
// (gh auth token), run as the user who ran sudo when lpm runs as root, so the
// user's own login counts without copying a token anywhere. LPM_GH=0 turns
// that off; LPM_GH=PATH names the gh program.

var (
	ghOnce  sync.Once
	ghValue string
)

// githubToken returns the token for GitHub's API, or "".
func githubToken() string {
	for _, v := range []string{"GITHUB_TOKEN", "GH_TOKEN"} {
		if t := os.Getenv(v); t != "" {
			return t
		}
	}
	ghOnce.Do(func() { ghValue = ghAuthToken() })
	return ghValue
}

func ghAuthToken() string {
	prog := os.Getenv("LPM_GH")
	switch prog {
	case "0", "off", "no":
		return ""
	case "":
		prog = "gh"
	}
	path, err := exec.LookPath(prog)
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "auth", "token", "--hostname", "github.com")
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1")
	if os.Geteuid() == 0 {
		if u := sudoUser(); u != nil {
			uid, _ := strconv.Atoi(u.Uid)
			gid, _ := strconv.Atoi(u.Gid)
			cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}}
			cmd.Env = append(cmd.Env, "HOME="+u.HomeDir, "USER="+u.Username, "XDG_CONFIG_HOME="+u.HomeDir+"/.config")
			cmd.Dir = "/"
		}
	}
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	t := strings.TrimSpace(string(out))
	if strings.ContainsAny(t, " \n\t") {
		return ""
	}
	return t
}

// sudoUser is the user who ran sudo (SUDO_UID), unless that is root.
func sudoUser() *user.User {
	id := os.Getenv("SUDO_UID")
	if id == "" || id == "0" {
		return nil
	}
	u, err := user.LookupId(id)
	if err != nil {
		return nil
	}
	return u
}
