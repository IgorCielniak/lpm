package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/IgorCielniak/getod/internal/backend"
	"github.com/IgorCielniak/getod/internal/config"
	"github.com/IgorCielniak/getod/internal/export"
	"github.com/IgorCielniak/getod/internal/pkg"
	"github.com/IgorCielniak/getod/internal/store"
	"github.com/IgorCielniak/getod/internal/ui"
)

func init() {
	register(&command{name: "autoupdate", args: "enable|disable|status [--interval daily|hourly|weekly]",
		help: "Refresh package indexes periodically (systemd user timer running `getod update -q`)\n\nWithout systemd (e.g. Termux) a crontab line is printed instead. With GETOD_ROOT set the units\nare written to $GETOD_ROOT/systemd-user and systemctl is not called.",
		run:  cmdAutoupdate})
	register(&command{name: "__complete", stop: true, args: "-- <words...> | --line <command line>",
		help: "internal: shell completion candidates", run: cmdComplete})
	valueFlags["interval"] = true
	valueFlags["color"] = true
	// user hooks: the directories are only read when a transaction runs
	store.OnBeforeTransaction(func(s *store.Store, tx *store.Tx) error {
		return runHooks(hookDir(s.Env.Paths, "pre"), "pre", s, tx)
	})
	store.OnTransaction(func(s *store.Store, tx *store.Tx) {
		if err := runHooks(hookDir(s.Env.Paths, "post"), "post", s, tx); err != nil {
			ui.Warn("%v", err)
		}
	})
}

// applyGlobalFlags handles --color, GETOD_YES and --json (which keeps
// informational output off stdout).
func applyGlobalFlags(fl *Flags) error {
	if c := fl.Value("color"); c != "" {
		switch c {
		case "auto", "never":
			ui.SetColor(c)
		case "always":
			ui.Color = true // an explicit request beats NO_COLOR
		default:
			return fmt.Errorf("--color must be auto, always or never (got %q)", c)
		}
	}
	if envYes(os.Getenv("GETOD_YES")) {
		ui.Yes = true
	}
	if fl.Bool("json") {
		ui.Quiet = true
	}
	return nil
}

func envYes(v string) bool {
	switch strings.ToLower(v) {
	case "1", "y", "yes", "true", "on":
		return true
	}
	return false
}

// ---------------------------------------------------------------- --json

// outdatedRow is one line of `getod outdated --json`.
type outdatedRow struct {
	Source    string `json:"source"` // store name, or "program"
	Name      string `json:"name"`
	Installed string `json:"installed"`
	Available string `json:"available"`
	Held      bool   `json:"held"`
}

// tableOut is where a command's table goes: nowhere with --json.
func tableOut(a *App) io.Writer {
	if a.Opts.Bool("json") {
		return io.Discard
	}
	return os.Stdout
}

// infoJSON is one entry of `getod info --json`.
func infoJSON(s *config.Source, p *pkg.Package, inst *store.Installed) map[string]any {
	deps := []string{}
	for _, d := range p.Depends {
		deps = append(deps, d.String())
	}
	provides := []string{}
	for _, pr := range p.Provides {
		if !strings.HasPrefix(pr.Name, "/") {
			provides = append(provides, pr.String())
		}
	}
	conflicts := []string{}
	for _, c := range p.Conflicts {
		conflicts = append(conflicts, c.String())
	}
	m := map[string]any{
		"source": s.Name, "flavor": s.Flavor, "backend": s.Backend,
		"name": p.Name, "version": p.Version, "description": p.Description, "arch": p.Arch,
		"repository": p.Repo, "url": p.URL, "license": p.License, "section": p.Section,
		"maintainer": p.Maintainer, "source_package": p.Origin,
		"download_size": p.Size, "installed_size": p.InstalledSize,
		"depends": deps, "provides": provides, "conflicts": conflicts,
		"installed": inst != nil, "installed_version": "", "explicit": false,
	}
	if inst != nil {
		m["installed_version"] = inst.Pkg.Version
		m["explicit"] = inst.Explicit
	}
	return m
}

// ---------------------------------------------------------------- hooks

func hookDir(p config.Paths, phase string) string {
	return filepath.Join(p.Config, "hooks", phase+"-transaction.d")
}

// hookTimeout limits each hook (GETOD_HOOK_TIMEOUT seconds, default 120).
func hookTimeout() time.Duration {
	if n, err := strconv.Atoi(os.Getenv("GETOD_HOOK_TIMEOUT")); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	return 120 * time.Second
}

// hookScripts lists the executables of a hook directory in name order.
func hookScripts(dir string) []string {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		n := e.Name()
		if strings.HasPrefix(n, ".") || strings.HasSuffix(n, "~") {
			continue
		}
		p := filepath.Join(dir, n)
		fi, err := os.Stat(p)
		if err != nil || !fi.Mode().IsRegular() || fi.Mode()&0o111 == 0 {
			continue
		}
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// runHooks runs the hooks of one phase with the transaction as JSON on
// stdin. Their output goes to stderr. The first failure is returned.
func runHooks(dir, phase string, s *store.Store, tx *store.Tx) error {
	scripts := hookScripts(dir)
	if len(scripts) == 0 {
		return nil
	}
	data, err := json.Marshal(tx)
	if err != nil {
		return err
	}
	env := append(os.Environ(), "GETOD_HOOK="+phase, "GETOD_STORE="+tx.Store, "GETOD_OP="+tx.Op)
	if s != nil {
		env = append(env, "GETOD_STORE_ROOT="+s.Root)
	}
	for _, p := range scripts {
		ctx, cancel := context.WithTimeout(context.Background(), hookTimeout())
		cmd := exec.CommandContext(ctx, p)
		cmd.Stdin = bytes.NewReader(data)
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		cmd.Env = env
		cmd.WaitDelay = 2 * time.Second
		// on timeout kill the hook's whole process group, not just the script
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		err := cmd.Run()
		timedOut := ctx.Err() == context.DeadlineExceeded
		cancel()
		if err != nil {
			if timedOut {
				err = fmt.Errorf("timed out after %s", hookTimeout())
			}
			if phase == "pre" {
				return fmt.Errorf("pre-transaction hook %s failed (%v); %s transaction aborted", filepath.Base(p), err, tx.Store)
			}
			return fmt.Errorf("post-transaction hook %s failed: %v", filepath.Base(p), err)
		}
	}
	return nil
}

// ---------------------------------------------------------------- autoupdate

const (
	unitName       = "getod-update"
	legacyUnitName = "lpm-update" // before the rename
)

func unitDir() (dir string, dry bool) {
	if r := os.Getenv("GETOD_ROOT"); r != "" {
		r, _ = filepath.Abs(r)
		return filepath.Join(r, "systemd-user"), true
	}
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "systemd", "user"), false
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "systemd", "user"), false
}

func haveSystemd(termux bool) bool {
	if termux {
		return false
	}
	if _, err := exec.LookPath("systemctl"); err != nil {
		return false
	}
	_, err := os.Stat("/run/systemd/system")
	return err == nil
}

// systemdQuote quotes an ExecStart word when needed.
func systemdQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\"'\\$%;") {
		return s
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", "$$", "%", "%%")
	return `"` + r.Replace(s) + `"`
}

func autoupdateUnits(getod, root, interval string) (service, timer string) {
	envLine := ""
	if root != "" {
		envLine = "Environment=" + systemdQuote("GETOD_ROOT="+root) + "\n"
	}
	service = fmt.Sprintf(`[Unit]
Description=Refresh getod package indexes
After=network-online.target
Wants=network-online.target

[Service]
Type=oneshot
%sExecStart=%s update -q
Nice=10
IOSchedulingClass=idle
`, envLine, systemdQuote(getod))
	delay := "1h"
	if interval == "hourly" {
		delay = "5m"
	}
	timer = fmt.Sprintf(`[Unit]
Description=Refresh getod package indexes (%s)

[Timer]
OnCalendar=%s
Persistent=true
RandomizedDelaySec=%s

[Install]
WantedBy=timers.target
`, interval, interval, delay)
	return
}

func cronLine(getod, root, interval string) string {
	when := map[string]string{"hourly": "17 * * * *", "daily": "17 4 * * *", "weekly": "17 4 * * 0"}[interval]
	env := ""
	if root != "" {
		env = "GETOD_ROOT=" + shellQuote(root) + " "
	}
	return fmt.Sprintf("%s %s%s update -q", when, env, shellQuote(getod))
}

func cmdAutoupdate(a *App) error {
	sub := "status"
	if len(a.Opts.Pos) > 0 {
		sub = a.Opts.Pos[0]
	}
	interval := a.Opts.Value("interval")
	if interval == "" {
		interval = "daily"
	}
	if interval != "daily" && interval != "hourly" && interval != "weekly" {
		return fmt.Errorf("--interval must be daily, hourly or weekly")
	}
	dir, dry := unitDir()
	root := ""
	if r := os.Getenv("GETOD_ROOT"); r != "" {
		root, _ = filepath.Abs(r)
	}
	getod := export.Exe()
	svcPath, tmrPath := filepath.Join(dir, unitName+".service"), filepath.Join(dir, unitName+".timer")
	systemd := haveSystemd(a.Cfg.Paths.Termux)
	systemctl := func(args ...string) error {
		argv := append([]string{"systemctl", "--user"}, args...)
		if dry || !systemd {
			fmt.Println("would run:", strings.Join(argv, " "))
			return nil
		}
		c := exec.Command(argv[0], argv[1:]...)
		c.Stdout, c.Stderr = os.Stderr, os.Stderr
		return c.Run()
	}
	// the timer an lpm (the old name) install set up: replaced by ours
	dropLegacy := func() {
		old := filepath.Join(dir, legacyUnitName+".timer")
		if _, err := os.Stat(old); err != nil {
			return
		}
		if err := systemctl("disable", "--now", legacyUnitName+".timer"); err != nil {
			ui.Warn("%v", err)
		}
		os.Remove(old)
		os.Remove(filepath.Join(dir, legacyUnitName+".service"))
		ui.Info("removed the old %s timer", legacyUnitName)
	}
	switch sub {
	case "enable", "on":
		dropLegacy()
		if !systemd && !dry {
			fmt.Println("systemd is not available; add this line to your crontab (crontab -e):")
			fmt.Println("  " + cronLine(getod, root, interval))
			return nil
		}
		svc, tmr := autoupdateUnits(getod, root, interval)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(svcPath, []byte(svc), 0o644); err != nil {
			return err
		}
		if err := os.WriteFile(tmrPath, []byte(tmr), 0o644); err != nil {
			return err
		}
		ui.Info("wrote %s and %s", svcPath, tmrPath)
		if err := systemctl("daemon-reload"); err != nil {
			return err
		}
		if err := systemctl("enable", "--now", unitName+".timer"); err != nil {
			return err
		}
		if !systemd {
			fmt.Println("without systemd, use this crontab line instead:")
			fmt.Println("  " + cronLine(getod, root, interval))
		}
		ui.Info("package indexes will be refreshed %s", interval)
		return nil
	case "disable", "off":
		dropLegacy()
		_, err := os.Stat(tmrPath)
		if err != nil && !systemd && !dry {
			fmt.Println("systemd is not available; remove the `getod update` line from your crontab (crontab -e)")
			return nil
		}
		if err == nil {
			if err := systemctl("disable", "--now", unitName+".timer"); err != nil {
				ui.Warn("%v", err)
			}
		}
		removed := false
		for _, p := range []string{tmrPath, svcPath} {
			if os.Remove(p) == nil {
				removed = true
				ui.Info("removed %s", p)
			}
		}
		if removed {
			systemctl("daemon-reload")
		} else {
			ui.Info("automatic updates are not enabled")
		}
		return nil
	case "status":
		b, err := os.ReadFile(tmrPath)
		if err != nil {
			fmt.Println("automatic updates: disabled (no " + unitName + ".timer in " + dir + ")")
			if !systemd {
				fmt.Println("systemd is not available; a crontab entry is used instead if you added one")
			}
			return nil
		}
		iv := "?"
		for _, l := range strings.Split(string(b), "\n") {
			if v, ok := strings.CutPrefix(l, "OnCalendar="); ok {
				iv = v
			}
		}
		fmt.Printf("automatic updates: units installed in %s (%s)\n", dir, iv)
		if dry {
			fmt.Println("GETOD_ROOT is set: units are not registered with systemd")
			return nil
		}
		if systemd {
			for _, q := range []string{"is-enabled", "is-active"} {
				out, _ := exec.Command("systemctl", "--user", q, unitName+".timer").Output()
				fmt.Printf("  %-10s %s\n", q, strings.TrimSpace(string(out)))
			}
		}
		return nil
	}
	return fmt.Errorf("usage: getod autoupdate enable|disable|status [--interval daily|hourly|weekly]")
}

// ---------------------------------------------------------------- completion

const maxCandidates = 200

var globalFlags = []string{"--yes", "--quiet", "--verbose", "--dry-run", "--source", "--color", "--no-color", "--help"}

func cmdComplete(a *App) error {
	var words []string
	if a.Opts.Bool("line") && len(a.Opts.Pos) > 0 {
		line := a.Opts.Pos[0]
		words = strings.Fields(line)
		if len(words) > 0 {
			words = words[1:] // the program name
		}
		if line == "" || line[len(line)-1] == ' ' || line[len(line)-1] == '\t' {
			words = append(words, "")
		}
	} else {
		words = append(append(words, a.Opts.Pos...), a.Opts.Trailing...)
	}
	for _, c := range completions(a, words) {
		fmt.Println(c)
	}
	return nil
}

func addPrefixed(out []string, cur string, cands ...string) []string {
	for _, c := range cands {
		if len(out) >= maxCandidates {
			break
		}
		if strings.HasPrefix(c, cur) {
			out = append(out, c)
		}
	}
	return out
}

// completions returns candidates for the last word (words exclude "getod").
func completions(a *App, words []string) []string {
	if len(words) == 0 {
		words = []string{""}
	}
	cur, prev := words[len(words)-1], words[:len(words)-1]
	var out []string
	if len(prev) == 0 {
		if strings.HasPrefix(cur, "-") {
			return addPrefixed(nil, cur, append([]string{"--version"}, globalFlags...)...)
		}
		for _, c := range commands {
			if !strings.HasPrefix(c.name, "__") {
				out = addPrefixed(out, cur, c.name)
			}
		}
		return out
	}
	c := findCommand(prev[0])
	if c == nil {
		return nil
	}
	switch last := prev[len(prev)-1]; strings.TrimLeft(last, "-") {
	case "s", "source":
		if strings.HasPrefix(last, "-") {
			return addPrefixed(nil, cur, sourceNames(a, false)...)
		}
	case "format":
		return addPrefixed(nil, cur, "spdx", "cyclonedx")
	case "interval":
		return addPrefixed(nil, cur, "daily", "hourly", "weekly")
	case "color":
		return addPrefixed(nil, cur, "auto", "always", "never")
	case "runtime":
		return addPrefixed(nil, cur, "auto", "bwrap", "proot", "direct")
	case "export":
		return addPrefixed(nil, cur, "shim", "symlink", "alias")
	case "o", "output", "home", "bin", "file", "keys":
		return nil // file names: the shell's default completion
	}
	if strings.HasPrefix(cur, "-") {
		return addPrefixed(nil, cur, commandFlags(c)...)
	}
	npos := 0 // positional arguments before the current word
	for _, w := range prev[1:] {
		if !strings.HasPrefix(w, "-") {
			npos++
		}
	}
	switch c.name {
	case "help":
		for _, x := range commands {
			if !strings.HasPrefix(x.name, "__") {
				out = addPrefixed(out, cur, x.name)
			}
		}
		return out
	case "install", "info", "bundle", "provides":
		return packageCandidates(a, cur)
	case "remove", "files", "export", "unexport", "hold", "unhold", "upgrade":
		return installedCandidates(a, cur)
	case "update", "shell", "rollback", "generations", "destroy", "repair", "sbom", "audit", "licenses", "list":
		return addPrefixed(nil, cur, sourceNames(a, c.name == "update")...)
	case "sources":
		if npos == 0 {
			return addPrefixed(nil, cur, "list", "enable", "disable", "rm", "add", "set")
		}
		return addPrefixed(nil, cur, sourceNames(a, true)...)
	case "completion", "hook":
		return addPrefixed(nil, cur, "bash", "zsh", "fish")
	case "autoupdate":
		return addPrefixed(nil, cur, "enable", "disable", "status")
	case "run", "owns":
		if npos > 0 {
			return nil
		}
		return runCandidates(a, cur)
	}
	return nil
}

// commandFlags extracts the --options of a command from its usage text.
func commandFlags(c *command) []string {
	seen := map[string]bool{}
	var out []string
	for _, text := range []string{c.args, c.help} {
		for i := 0; i+2 < len(text); i++ {
			if text[i] != '-' || text[i+1] != '-' || (i > 0 && text[i-1] != ' ' && text[i-1] != '[' && text[i-1] != '|' && text[i-1] != '\n') {
				continue
			}
			j := i + 2
			for j < len(text) && (text[j] >= 'a' && text[j] <= 'z' || text[j] == '-') {
				j++
			}
			if f := text[i:j]; len(f) > 3 && !seen[f] {
				seen[f] = true
				out = append(out, f)
			}
			i = j
		}
	}
	for _, g := range globalFlags {
		if !seen[g] {
			out = append(out, g)
		}
	}
	return out
}

func sourceNames(a *App, all bool) []string {
	var out []string
	for _, s := range a.Cfg.Sources {
		if all || store.Exists(a.Cfg.Paths, s.Name) || s.Enabled {
			out = append(out, s.Name)
		}
	}
	return out
}

// packageCandidates completes package names from the synced indexes
// ("source:prefix" restricts to one source).
func packageCandidates(a *App, cur string) []string {
	srcs := a.Cfg.EnabledSources()
	prefix, q := "", cur
	if i := strings.IndexByte(cur, ':'); i > 0 {
		s := a.Cfg.Source(cur[:i])
		if s == nil {
			return nil
		}
		srcs, prefix, q = []*config.Source{s}, cur[:i+1], cur[i+1:]
	}
	var out []string
	if prefix == "" {
		for _, s := range srcs {
			out = addPrefixed(out, cur, s.Name+":")
		}
	}
	seen := map[string]bool{}
	for _, s := range srcs {
		ix, err := backend.LoadIndex(a.Cfg.Paths, s.Name)
		if err != nil {
			continue
		}
		ix.EachPrefix(q, func(name string) bool {
			if !seen[name] {
				seen[name] = true
				out = append(out, prefix+strings.Clone(name))
			}
			return len(out) < maxCandidates
		})
		if len(out) >= maxCandidates {
			break
		}
	}
	sort.Strings(out)
	return out
}

func installedCandidates(a *App, cur string) []string {
	only, prefix, q := "", "", cur
	if i := strings.IndexByte(cur, ':'); i > 0 {
		only, prefix, q = cur[:i], cur[:i+1], cur[i+1:]
	}
	var out []string
	seen := map[string]bool{}
	for _, s := range a.Cfg.Sources {
		if only != "" && s.Name != only {
			continue
		}
		vers := store.InstalledVersions(a.Cfg.Paths, s.Name)
		if vers == nil {
			continue
		}
		if only == "" {
			out = addPrefixed(out, cur, s.Name+":")
		}
		for n := range vers {
			if strings.HasPrefix(n, q) && !seen[n] && len(out) < maxCandidates {
				seen[n] = true
				out = append(out, prefix+n)
			}
		}
	}
	if only == "" {
		for k := range a.Global.Programs {
			out = addPrefixed(out, cur, k)
		}
	}
	sort.Strings(out)
	return out
}

func runCandidates(a *App, cur string) []string {
	var out []string
	if i := strings.IndexByte(cur, ':'); i > 0 {
		s := a.Cfg.Source(cur[:i])
		if s == nil {
			return nil
		}
		root := filepath.Join(a.Cfg.Paths.StoreDir(s.Name), "root")
		for _, d := range []string{"usr/bin", "bin", "usr/sbin", "sbin"} {
			ents, _ := os.ReadDir(filepath.Join(root, d))
			for _, e := range ents {
				out = addPrefixed(out, cur, cur[:i+1]+e.Name())
			}
		}
	} else {
		for n := range a.Global.Shims {
			out = addPrefixed(out, cur, n)
		}
		for _, s := range a.Cfg.Sources {
			if store.Exists(a.Cfg.Paths, s.Name) {
				out = addPrefixed(out, cur, s.Name+":")
			}
		}
	}
	sort.Strings(out)
	return dedupeSorted(out)
}

func dedupeSorted(l []string) []string {
	out := l[:0]
	for i, s := range l {
		if i == 0 || s != l[i-1] {
			out = append(out, s)
		}
	}
	return out
}

// completionScript returns the shell glue that calls `getod __complete`.
func completionScript(shell string) (string, error) {
	switch shell {
	case "bash":
		return `# getod completion for bash
_getod() {
  local IFS=$'\n' line=${COMP_LINE:0:COMP_POINT}
  COMPREPLY=($(getod __complete --line "$line" 2>/dev/null))
  # bash splits words at ':' (source:package): drop what is already typed
  local w=${line##*[[:space:]]}
  if [[ $COMP_WORDBREAKS == *:* && $w == *:* ]]; then
    COMPREPLY=("${COMPREPLY[@]#"${w%:*}:"}")
  fi
  if [[ ${#COMPREPLY[@]} -eq 1 && ${COMPREPLY[0]} == *: ]]; then compopt -o nospace 2>/dev/null; fi
}
complete -o default -F _getod getod
`, nil
	case "zsh":
		return `#compdef getod
_getod() {
  local -a reply
  reply=("${(@f)$(getod __complete -- "${(@)words[2,CURRENT]}" 2>/dev/null)}")
  reply=(${reply:#})
  (( ${#reply} )) || { _files; return }
  compadd -S '' -- ${(M)reply:#*:}
  compadd -- ${reply:#*:}
}
if [ "$funcstack[1]" = "_getod" ]; then _getod "$@"; else compdef _getod getod; fi
`, nil
	case "fish":
		var b strings.Builder
		b.WriteString("# getod completion for fish\ncomplete -c getod -f\n")
		for _, c := range commands {
			if strings.HasPrefix(c.name, "__") {
				continue
			}
			first, _, _ := strings.Cut(c.help, "\n")
			fmt.Fprintf(&b, "complete -c getod -n __fish_use_subcommand -a %s -d %s\n", c.name, shellQuote(first))
		}
		b.WriteString("complete -c getod -n 'not __fish_use_subcommand' -a '(getod __complete -- (commandline -opc)[2..-1] (commandline -ct) 2>/dev/null)'\n")
		return b.String(), nil
	}
	return "", fmt.Errorf("unsupported shell %q", shell)
}

// ---------------------------------------------------------------- doctor --fix

const (
	pathMarker       = "# added by getod (PATH)"
	legacyPathMarker = "# added by lpm (PATH)" // before the rename
)

// rcHome is the home directory whose startup files doctor may edit; under
// GETOD_ROOT it is $GETOD_ROOT/home so tests never touch the real one.
func rcHome() (string, error) {
	if r := os.Getenv("GETOD_ROOT"); r != "" {
		r, _ = filepath.Abs(r)
		return filepath.Join(r, "home"), nil
	}
	return os.UserHomeDir()
}

// ensurePathRC adds the bin directory to PATH in existing bash/zsh/profile
// startup files and fish's conf.d; returns the files it changed.
func ensurePathRC(home, bin string) ([]string, error) {
	var changed []string
	line := fmt.Sprintf("case \":$PATH:\" in *:%s:*) ;; *) export PATH=%s:\"$PATH\" ;; esac  %s\n", bin, shellQuote(bin), pathMarker)
	for _, rc := range []string{".bashrc", ".zshrc", ".profile"} {
		f := filepath.Join(home, rc)
		b, err := os.ReadFile(f)
		if err != nil || bytes.Contains(b, []byte(pathMarker)) || bytes.Contains(b, []byte(legacyPathMarker)) {
			continue
		}
		sep := ""
		if len(b) > 0 && b[len(b)-1] != '\n' {
			sep = "\n"
		}
		fh, err := os.OpenFile(f, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			return changed, err
		}
		_, err = fh.WriteString(sep + line)
		fh.Close()
		if err != nil {
			return changed, err
		}
		changed = append(changed, f)
	}
	if fi, err := os.Stat(filepath.Join(home, ".config/fish")); err == nil && fi.IsDir() {
		conf := filepath.Join(home, ".config/fish/conf.d/getod-path.fish")
		if _, err := os.Stat(conf); err != nil {
			os.MkdirAll(filepath.Dir(conf), 0o755)
			if os.WriteFile(conf, []byte(pathMarker+"\nfish_add_path -g "+shellQuote(bin)+"\n"), 0o644) == nil {
				changed = append(changed, conf)
			}
		}
	}
	return changed, nil
}

// danglingShims returns exported commands whose package is gone.
func (a *App) danglingShims() []string {
	installed := map[string]map[string]string{}
	var out []string
	for name, sh := range a.Global.Shims {
		gone := false
		if sh.Source == "program" {
			pr := a.Global.Programs[sh.Package]
			gone = pr == nil
			if sh.Path != "" {
				if _, err := os.Stat(sh.Path); err != nil {
					gone = true
				}
			}
		} else if a.Cfg.Source(sh.Source) == nil {
			gone = true
		} else {
			v, ok := installed[sh.Source]
			if !ok {
				v = store.InstalledVersions(a.Cfg.Paths, sh.Source)
				installed[sh.Source] = v
			}
			gone = v[sh.Package] == ""
		}
		if gone {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// doctorRepairs checks what `doctor --fix` can repair and, with fix, does it.
func (a *App) doctorRepairs(fix bool) error {
	mark := func(ok bool) string {
		if ok {
			return ui.Green("✓")
		}
		return ui.Yellow("!")
	}
	p := a.Cfg.Paths
	changedGlobal := false
	// PATH
	if !inPath(p.Bin) {
		if fix {
			home, err := rcHome()
			if err == nil {
				os.MkdirAll(home, 0o755)
				var files []string
				files, err = ensurePathRC(home, p.Bin)
				if export.Mode(a.Cfg.Settings.ExportMode) == "alias" && err == nil {
					more, aerr := ensureAliasRC(home, p)
					files, err = append(files, more...), aerr
				}
				for _, f := range files {
					fmt.Printf("%s added %s to PATH in %s (open a new shell)\n", mark(true), p.Bin, f)
				}
				if len(files) == 0 && err == nil {
					fmt.Printf("%s PATH setup already present in the startup files under %s (open a new shell)\n", mark(true), home)
				}
			}
			if err != nil {
				fmt.Printf("%s could not update shell startup files: %v\n", mark(false), err)
			}
		} else {
			fmt.Println("    `getod doctor --fix` adds it to your shell startup files")
		}
	}
	// exported commands of packages that no longer exist
	if d := a.danglingShims(); len(d) > 0 {
		if fix {
			for _, name := range d {
				sh := a.Global.Shims[name]
				if sh == nil {
					continue
				}
				removed := export.RemoveShims(a.Global, p, sh.Source, sh.Package)
				export.RemoveDesktop(a.Global, sh.Source, sh.Package)
				fmt.Printf("%s removed dangling export(s) of %s:%s: %s\n", mark(true), sh.Source, sh.Package, strings.Join(removed, ", "))
			}
			changedGlobal = true
		} else {
			fmt.Printf("%s %d exported command(s) point at removed packages: %s (getod doctor --fix removes them)\n", mark(false), len(d), strings.Join(d, ", "))
		}
	}
	// leftover temporary files of interrupted writes, interrupted transactions
	var stale []string
	filepath.WalkDir(p.Data, func(path string, e os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if e.IsDir() {
			if path != p.Data && (e.Name() == "root" || e.Name() == "programs") {
				return filepath.SkipDir // package contents are not ours to judge
			}
			return nil
		}
		if strings.Contains(e.Name(), ".tmp") && staleTemp(e.Name()) {
			stale = append(stale, path)
		}
		return nil
	})
	if len(stale) > 0 {
		if fix {
			for _, f := range stale {
				if os.Remove(f) == nil {
					fmt.Printf("%s removed stale temporary file %s\n", mark(true), f)
				}
			}
		} else {
			fmt.Printf("%s %d stale temporary file(s) in %s (getod doctor --fix removes them)\n", mark(false), len(stale), p.Data)
		}
	}
	// the lock is an flock(2): the kernel drops it when its holder exits, so
	// a leftover lock file never blocks getod (and this run holds it now)
	fmt.Printf("%s lock %s acquired (released automatically when getod exits; never stale)\n", mark(true), p.LockFile())
	for _, s := range a.Cfg.Sources {
		if !store.Exists(p, s.Name) {
			continue
		}
		if st, err := store.Open(a.Env, s); err == nil && st.State.Pending != nil {
			fmt.Printf("%s %s: a transaction was interrupted on %s; run `getod repair %s`\n", mark(false), s.Name,
				st.State.Pending.Started.Format("2006-01-02 15:04"), s.Name)
		}
	}
	// enabled sources without an index
	var missing []*config.Source
	for _, s := range a.Cfg.EnabledSources() {
		if _, err := os.Stat(backend.IndexPath(p, s.Name)); err != nil {
			missing = append(missing, s)
		}
	}
	if len(missing) > 0 {
		var names []string
		for _, s := range missing {
			names = append(names, s.Name)
		}
		if fix {
			fmt.Printf("%s downloading missing indexes: %s\n", mark(true), strings.Join(names, ", "))
			if err := a.syncSources(missing); err != nil {
				fmt.Printf("%s update failed: %v\n", mark(false), err)
			}
		} else {
			fmt.Printf("%s no index yet for %s (run `getod update` or `getod doctor --fix`)\n", mark(false), strings.Join(names, ", "))
		}
	}
	if changedGlobal {
		return a.saveGlobal()
	}
	return nil
}

// ensureAliasRC runs export.EnsureShellRC against home (which it resolves
// through $HOME).
func ensureAliasRC(home string, p config.Paths) ([]string, error) {
	if old, ok := os.LookupEnv("HOME"); ok && old != home {
		os.Setenv("HOME", home)
		defer os.Setenv("HOME", old)
	}
	return export.EnsureShellRC(p)
}

// staleTemp reports whether a "<file>.tmp<pid>" (or ".tmp") belongs to a
// process that is gone.
func staleTemp(name string) bool {
	i := strings.LastIndex(name, ".tmp")
	pid := name[i+4:]
	if pid == "" {
		return true
	}
	n, err := strconv.Atoi(pid)
	if err != nil {
		return false
	}
	if n == os.Getpid() {
		return false
	}
	_, err = os.Stat(fmt.Sprintf("/proc/%d", n))
	return errors.Is(err, os.ErrNotExist)
}
