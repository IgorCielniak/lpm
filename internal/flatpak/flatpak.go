// Package flatpak drives a flatpak installation for getod: the host's own
// flatpak when there is one, otherwise flatpak from a getod store run
// directly on the host (Flatpak sandboxes every app with bubblewrap, which
// cannot be nested inside getod's own sandbox on hosts that restrict user
// namespaces, e.g. Ubuntu's AppArmor profile).
//
// Either way getod writes one wrapper script, <dir>/flatpak, that sets the
// environment and runs the real binary; command shims and desktop entries
// call the wrapper, so starting an app costs no getod startup.
package flatpak

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// DefaultRemote is the remote apps come from unless another is configured.
const (
	DefaultRemote    = "flathub"
	DefaultRemoteURL = "https://dl.flathub.org/repo/flathub.flatpakrepo"
)

// Runner runs one flatpak installation (always with --user).
type Runner struct {
	Wrapper string // <dir>/flatpak
	Host    bool   // the host's flatpak (else from a store)
	Store   string // source of the store providing it
	UserDir string // FLATPAK_USER_DIR, "" = flatpak's default
}

// Setup describes how to build a Runner.
type Setup struct {
	Dir     string   // where getod keeps the wrapper and helper scripts
	Exec    []string // command that runs the flatpak binary
	Root    string   // store root (store flatpak only)
	Loader  []string // prefix running a store binary on the host: ld.so --library-path …
	Bwrap   string   // host bubblewrap (store flatpak only)
	Env     []string // extra environment (FLATPAK_USER_DIR, HOME under GETOD_ROOT)
	Host    bool
	Store   string
	UserDir string
}

func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func shJoin(v []string) string {
	q := make([]string, len(v))
	for i, s := range v {
		q[i] = shq(s)
	}
	return strings.Join(q, " ")
}

// helper writes an executable script atomically (only when it changed).
func helper(path, body string) error {
	if b, err := os.ReadFile(path); err == nil && string(b) == body {
		return nil
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(body), 0o755); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// New writes the wrapper (and, for a store flatpak, helper programs flatpak
// starts itself) and returns the Runner.
func New(s Setup) (*Runner, error) {
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return nil, err
	}
	wrapper := filepath.Join(s.Dir, "flatpak")
	var b strings.Builder
	b.WriteString("#!/bin/sh\n# written by getod: runs flatpak with getod's settings\n")
	env := append([]string{}, s.Env...)
	if !s.Host {
		// helpers flatpak would look for under the store's /usr on the host
		run := func(name, prog string) (string, error) {
			p := filepath.Join(s.Dir, name)
			return p, helper(p, "#!/bin/sh\nexec "+shJoin(append(append([]string{}, s.Loader...), "--argv0", filepath.Base(prog), filepath.Join(s.Root, prog)))+` "$@"`+"\n")
		}
		proxy, err := run("xdg-dbus-proxy", "usr/bin/xdg-dbus-proxy")
		if err != nil {
			return nil, err
		}
		icon, err := run("flatpak-validate-icon", "usr/lib/flatpak-validate-icon")
		if err != nil {
			return nil, err
		}
		trig := filepath.Join(s.Dir, "triggers") // none: getod exports desktop files itself
		os.MkdirAll(trig, 0o755)
		env = append(env, "FLATPAK_BWRAP="+s.Bwrap, "FLATPAK_DBUSPROXY="+proxy, "FLATPAK_VALIDATE_ICON="+icon,
			"FLATPAK_TRIGGERSDIR="+trig, "FLATPAK_BINARY="+wrapper)
		if _, err := os.Stat("/etc/ssl/certs/ca-certificates.crt"); err != nil {
			if ca := filepath.Join(s.Root, "etc/ssl/certs/ca-certificates.crt"); fileExists(ca) {
				env = append(env, "SSL_CERT_FILE="+ca)
			}
		}
	}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		b.WriteString("export " + k + "=" + shq(v) + "\n")
	}
	b.WriteString("exec " + shJoin(s.Exec) + ` "$@"` + "\n")
	if err := helper(wrapper, b.String()); err != nil {
		return nil, err
	}
	return &Runner{Wrapper: wrapper, Host: s.Host, Store: s.Store, UserDir: s.UserDir}, nil
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// Cmd prepares `flatpak args…`.
func (r *Runner) Cmd(ctx context.Context, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, r.Wrapper, args...)
}

// Run runs flatpak with the terminal attached.
func (r *Runner) Run(ctx context.Context, args ...string) error {
	c := r.Cmd(ctx, args...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	return c.Run()
}

// Output runs flatpak and returns its standard output.
func (r *Runner) Output(ctx context.Context, args ...string) (string, error) {
	c := r.Cmd(ctx, args...)
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr = &out, &errb
	if err := c.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return out.String(), fmt.Errorf("flatpak %s: %s", args[0], msg)
	}
	return out.String(), nil
}

// EnsureRemote adds the remote to the user installation if missing.
func (r *Runner) EnsureRemote(ctx context.Context, name, url string) error {
	out, err := r.Output(ctx, "remotes", "--user", "--columns=name")
	if err != nil {
		return err
	}
	for _, l := range strings.Fields(out) {
		if l == name {
			return nil
		}
	}
	_, err = r.Output(ctx, "remote-add", "--user", "--if-not-exists", name, url)
	return err
}

// Row is a tab-separated output row of flatpak's --columns listings.
type Row []string

func rows(out string) []Row {
	var rs []Row
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		if l := sc.Text(); strings.TrimSpace(l) != "" {
			rs = append(rs, Row(strings.Split(l, "\t")))
		}
	}
	return rs
}

func (r Row) col(i int) string {
	if i < len(r) {
		return strings.TrimSpace(r[i])
	}
	return ""
}

// App is an application in a listing or search.
type App struct {
	ID, Name, Version, Branch, Description, Remote string
}

// Search searches the remotes' appstream data.
func (r *Runner) Search(ctx context.Context, q string) ([]App, error) {
	out, err := r.Output(ctx, "search", "--user", "--columns=application,name,version,branch,remotes,description", q)
	if err != nil {
		return nil, err
	}
	var apps []App
	for _, row := range rows(out) {
		if row.col(0) == "" || strings.HasPrefix(row.col(0), "No matches") {
			continue
		}
		apps = append(apps, App{ID: row.col(0), Name: row.col(1), Version: row.col(2), Branch: row.col(3), Remote: row.col(4), Description: row.col(5)})
	}
	return apps, nil
}

// Installed lists user-installed applications.
func (r *Runner) Installed(ctx context.Context) ([]App, error) {
	out, err := r.Output(ctx, "list", "--user", "--app", "--columns=application,name,version,branch,origin")
	if err != nil {
		return nil, err
	}
	var apps []App
	for _, row := range rows(out) {
		apps = append(apps, App{ID: row.col(0), Name: row.col(1), Version: row.col(2), Branch: row.col(3), Remote: row.col(4)})
	}
	return apps, nil
}

// Updates lists applications with an update available.
func (r *Runner) Updates(ctx context.Context) ([]App, error) {
	out, err := r.Output(ctx, "remote-ls", "--user", "--updates", "--app", "--columns=application,version,branch,origin")
	if err != nil {
		return nil, err
	}
	var apps []App
	for _, row := range rows(out) {
		apps = append(apps, App{ID: row.col(0), Version: row.col(1), Branch: row.col(2), Remote: row.col(3)})
	}
	return apps, nil
}

// IsID reports whether s looks like an application ID (org.gimp.GIMP).
func IsID(s string) bool {
	return strings.Count(s, ".") >= 2 && !strings.ContainsAny(s, " /:")
}

// Pick chooses the app a user meant by name among search results: an exact
// ID, then an exact (case-insensitive) name, then the ID's last component.
// It returns nil and the candidates when the choice is ambiguous.
func Pick(apps []App, name string) (*App, []App) {
	for i := range apps {
		if apps[i].ID == name {
			return &apps[i], nil
		}
	}
	// the display name first, then the ID's last part (nvim)
	for _, match := range []func(App) bool{
		func(a App) bool { return strings.EqualFold(a.Name, name) },
		func(a App) bool { return strings.EqualFold(lastPart(a.ID), name) },
	} {
		var exact []App
		for _, a := range apps {
			if match(a) {
				exact = append(exact, a)
			}
		}
		exact = uniq(exact)
		if len(exact) == 1 {
			return &exact[0], nil
		}
		if len(exact) > 1 {
			return nil, exact
		}
	}
	return nil, uniq(apps)
}

func uniq(apps []App) []App {
	seen := map[string]bool{}
	var out []App
	for _, a := range apps {
		if !seen[a.ID] {
			seen[a.ID] = true
			out = append(out, a)
		}
	}
	return out
}

func lastPart(id string) string { return id[strings.LastIndexByte(id, '.')+1:] }

// CommandName is the command an app is exported as: the last part of its
// ID, lower-cased (org.gimp.GIMP → gimp, io.neovim.nvim → nvim).
func CommandName(id string) string { return strings.ToLower(lastPart(id)) }

// Exports returns the desktop files flatpak exported for an app.
func (r *Runner) Exports(id string) []string {
	dir := r.UserDir
	if dir == "" {
		dir = defaultUserDir()
	}
	m, _ := filepath.Glob(filepath.Join(dir, "exports/share/applications", id+"*.desktop"))
	sort.Strings(m)
	return m
}

// AppDir is where the app's current deployment lives.
func (r *Runner) AppDir(id string) string {
	dir := r.UserDir
	if dir == "" {
		dir = defaultUserDir()
	}
	return filepath.Join(dir, "app", id, "current", "active", "files")
}

func defaultUserDir() string {
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		return filepath.Join(d, "flatpak")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local/share/flatpak")
}

// BestIcon finds the app's largest exported icon (or SVG).
func (r *Runner) BestIcon(id string) string {
	dir := r.UserDir
	if dir == "" {
		dir = defaultUserDir()
	}
	best, bestScore := "", -1
	filepath.WalkDir(filepath.Join(dir, "exports/share/icons"), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasPrefix(d.Name(), id) {
			return nil
		}
		score := 0
		if strings.HasSuffix(p, ".svg") {
			score = 100000
		} else {
			fmt.Sscanf(filepath.Base(filepath.Dir(filepath.Dir(p))), "%dx", &score)
		}
		// keep the exports path: flatpak repoints it at each update, while
		// the deployment it links into is deleted then
		if _, err := os.Stat(p); err == nil && score > bestScore {
			best, bestScore = p, score
		}
		return nil
	})
	return best
}
