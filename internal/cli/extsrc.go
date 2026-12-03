package cli

// AUR, Flatpak and AppImage: three more places software comes from.
//
//   aur:<pkg>          built from its PKGBUILD with makepkg inside an Arch
//                      store, then installed into that store
//   flatpak:<app>      installed with flatpak (the host's, or one getod keeps
//                      in a store) into the user installation
//   appimage:<app>     from the AppImageHub catalog, downloaded from the
//                      app's GitHub releases; ./file.AppImage works too
//
// Flatpaks and AppImages are host programs (getod list shows them, getod remove
// / upgrade / outdated handle them); AUR packages live in the Arch store.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/IgorCielniak/getod/internal/appimage"
	"github.com/IgorCielniak/getod/internal/arch"
	"github.com/IgorCielniak/getod/internal/archive"
	"github.com/IgorCielniak/getod/internal/aur"
	"github.com/IgorCielniak/getod/internal/backend"
	"github.com/IgorCielniak/getod/internal/config"
	"github.com/IgorCielniak/getod/internal/db"
	"github.com/IgorCielniak/getod/internal/export"
	"github.com/IgorCielniak/getod/internal/fetch"
	"github.com/IgorCielniak/getod/internal/flatpak"
	"github.com/IgorCielniak/getod/internal/forge"
	"github.com/IgorCielniak/getod/internal/runtime"
	"github.com/IgorCielniak/getod/internal/store"
	"github.com/IgorCielniak/getod/internal/ui"
	"github.com/IgorCielniak/getod/internal/version"
)

func init() {
	register(&command{name: "flatpak", stop: true, args: "<flatpak arguments...>",
		help: `Run flatpak as getod uses it

getod installs Flatpak apps with the host's flatpak, or, when the host has
none, with flatpak from one of its stores (set up by the first
"getod install flatpak:<app>"). This runs that flatpak with getod's settings,
for anything getod does not wrap: "getod flatpak run org.gimp.GIMP",
"getod flatpak list", "getod flatpak override --user …".`,
		run: cmdFlatpak})
	register(&command{name: "aur", args: "pkgbuild <pkg> | search <query> | info <pkg>",
		help: `Look at AUR packages before building them

  getod aur pkgbuild <pkg>    print the PKGBUILD
  getod aur search <query>    search the AUR (also: getod search --aur)
  getod aur info <pkg>        details (also: getod info aur:<pkg>)

Install with "getod install aur:<pkg>": the package and its AUR dependencies
are built with makepkg inside an Arch store (base-devel is installed there
for the build) and installed into it. AUR packages are user-submitted: add
--review to read every PKGBUILD before anything runs.`,
		run: cmdAUR})
}

// extSpec recognises aur:, flatpak: and appimage: specs and AppImage files.
func extSpec(arg string) (kind, name string, ok bool) {
	for _, k := range []string{"aur", "flatpak", "appimage"} {
		if rest, found := strings.CutPrefix(arg, k+":"); found && rest != "" {
			return k, rest, true
		}
	}
	if isAppImageFile(arg) {
		return "appimage-file", arg, true
	}
	return "", "", false
}

func isAppImageFile(arg string) bool {
	if !strings.ContainsRune(arg, '/') && !strings.HasSuffix(strings.ToLower(arg), ".appimage") {
		return false
	}
	fi, err := os.Stat(arg)
	return err == nil && fi.Mode().IsRegular() && appimage.Is(arg)
}

// splitExt separates specs handled here from the rest.
func splitExt(args []string) (ext, rest []string) {
	for _, a := range args {
		if _, _, ok := extSpec(a); ok {
			ext = append(ext, a)
		} else {
			rest = append(rest, a)
		}
	}
	return
}

// installExt installs aur:/flatpak:/appimage: specs.
func (a *App) installExt(args []string) error {
	var aurNames []string
	for _, arg := range args {
		kind, name, _ := extSpec(arg)
		var err error
		switch kind {
		case "aur":
			aurNames = append(aurNames, name)
		case "flatpak":
			err = a.installFlatpak(name)
		case "appimage":
			err = a.installAppImageApp(name)
		case "appimage-file":
			err = a.installAppImageFile(name)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", arg, err)
		}
	}
	if len(aurNames) > 0 {
		return a.installAUR(aurNames, nil)
	}
	return nil
}

// ---------------------------------------------------------------- flatpak

// flatpakDir keeps the wrapper and helpers.
func (a *App) flatpakDir() string { return filepath.Join(a.Cfg.Paths.Data, "flatpak-getod") }

// flatpakEnv keeps tests and GETOD_ROOT installs away from the real home.
func (a *App) flatpakEnv() (env []string, userDir string) {
	if os.Getenv("GETOD_ROOT") == "" {
		return nil, ""
	}
	home, _ := rcHome()
	userDir = filepath.Join(a.Cfg.Paths.Data, "flatpak")
	return []string{"FLATPAK_USER_DIR=" + userDir, "HOME=" + home}, userDir
}

// hostFlatpak finds the host's flatpak, ignoring getod's own exports.
func (a *App) hostFlatpak() string {
	for _, d := range filepath.SplitList(os.Getenv("PATH")) {
		if d == "" || filepath.Clean(d) == filepath.Clean(a.Cfg.Paths.Bin) || strings.HasPrefix(d, a.flatpakDir()) {
			continue
		}
		p := filepath.Join(d, "flatpak")
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 && !export.IsShim(p) {
			return p
		}
	}
	return ""
}

// flatpakStore finds a store that has flatpak installed.
func (a *App) flatpakStore() *config.Source {
	for _, s := range a.Cfg.Sources {
		if store.Exists(a.Cfg.Paths, s.Name) {
			if _, err := os.Stat(filepath.Join(a.Cfg.Paths.StoreDir(s.Name), "root/usr/bin/flatpak")); err == nil {
				return s
			}
		}
	}
	return nil
}

// flatpakRunner returns the flatpak to use; setup=true may install flatpak
// into a store (after asking).
func (a *App) flatpakRunner(setup bool) (*flatpak.Runner, error) {
	env, userDir := a.flatpakEnv()
	if p := a.hostFlatpak(); p != "" && !a.Opts.Bool("store-flatpak") {
		return flatpak.New(flatpak.Setup{Dir: a.flatpakDir(), Exec: []string{p}, Env: env, Host: true, UserDir: userDir})
	}
	bw, ok := runtime.BwrapPath()
	if !ok {
		return nil, errors.New("Flatpak apps need bubblewrap with user namespaces on this host; install flatpak natively instead: getod install native:flatpak")
	}
	src := a.flatpakStore()
	if src == nil {
		if !setup {
			return nil, errors.New("flatpak is not set up (getod install flatpak:<app> does that)")
		}
		var err error
		if src, err = a.setupStoreFlatpak(); err != nil {
			return nil, err
		}
	}
	root := filepath.Join(a.Cfg.Paths.StoreDir(src.Name), "root")
	prog := filepath.Join(root, "usr/bin/flatpak")
	interp, err := runtime.ElfInterp(prog)
	if err != nil || interp == "" {
		return nil, fmt.Errorf("cannot run flatpak from the %s store: %v", src.Name, err)
	}
	ld, err := archive.ResolveAll(root, strings.TrimPrefix(interp, "/"))
	if err != nil {
		return nil, err
	}
	loader := []string{ld, "--library-path", strings.Join(runtime.LibDirs(root), ":")}
	return flatpak.New(flatpak.Setup{Dir: a.flatpakDir(), Exec: append(append([]string{}, loader...), "--argv0", "flatpak", prog),
		Root: root, Loader: loader, Bwrap: bw, Env: env, Store: src.Name, UserDir: userDir})
}

// setupStoreFlatpak installs flatpak into a store when the host has none.
func (a *App) setupStoreFlatpak() (*config.Source, error) {
	name := a.Opts.Value("in")
	if name == "" {
		srcs, _ := a.syncedSources()
		for _, pref := range []string{"arch", "fedora", "debian", "ubuntu", "opensuse", "void", "alpine"} {
			for _, s := range srcs {
				if s.Flavor == pref || s.Name == pref {
					if ix, err := a.Index(s.Name); err == nil && ix.HasName("flatpak") {
						name = s.Name
						break
					}
				}
			}
			if name != "" {
				break
			}
		}
	}
	src := a.Cfg.Source(name)
	if src == nil {
		return nil, errors.New("no source provides flatpak; install it natively: getod install native:flatpak")
	}
	ix, err := a.Index(src.Name)
	if err != nil {
		return nil, err
	}
	st, err := store.Open(a.Env, src)
	if err != nil {
		return nil, err
	}
	ui.Info("the host has no flatpak; getod will keep one in the %s store (no root needed; `getod install native:flatpak` is the alternative)", src.Name)
	if !ui.Confirm("Set up flatpak in the " + src.Name + " store?") {
		return nil, &exitError{code: 1}
	}
	plan, err := st.PlanInstall(ix, []version.Constraint{{Name: "flatpak"}}, false)
	if err != nil {
		return nil, err
	}
	if err := a.applyPlan(st, plan, store.ApplyOpts{Parallel: a.Cfg.Settings.Parallel, Progress: !ui.Quiet}); err != nil {
		return nil, err
	}
	return src, nil
}

// refreshAppstream updates search data once a day.
func (a *App) refreshAppstream(r *flatpak.Runner, remote string) {
	stamp := filepath.Join(a.flatpakDir(), "appstream-"+remote)
	if fi, err := os.Stat(stamp); err == nil && time.Since(fi.ModTime()) < 24*time.Hour {
		return
	}
	ui.Info("updating Flatpak app data from %s", remote)
	if _, err := r.Output(a.Ctx, "update", "--user", "--appstream", remote); err != nil {
		ui.Warn("%v", err)
		return
	}
	os.WriteFile(stamp, nil, 0o644)
}

func (a *App) flatpakRemote(r *flatpak.Runner) (string, error) {
	if err := r.EnsureRemote(a.Ctx, flatpak.DefaultRemote, flatpak.DefaultRemoteURL); err != nil {
		return "", err
	}
	return flatpak.DefaultRemote, nil
}

// resolveFlatpak maps a name to an application ID.
func (a *App) resolveFlatpak(r *flatpak.Runner, remote, name string) (string, error) {
	if flatpak.IsID(name) {
		return name, nil
	}
	a.refreshAppstream(r, remote)
	apps, err := r.Search(a.Ctx, name)
	if err != nil {
		return "", err
	}
	app, cands := flatpak.Pick(apps, name)
	if app != nil {
		return app.ID, nil
	}
	if len(cands) == 0 {
		return "", fmt.Errorf("no Flatpak app matches %q", name)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%q matches several apps; name one by its ID:", name)
	for i, c := range cands {
		if i == 8 {
			fmt.Fprintf(&b, "\n  … %d more (getod search --flatpak %s)", len(cands)-8, name)
			break
		}
		fmt.Fprintf(&b, "\n  flatpak:%s  %s — %s", c.ID, c.Name, c.Description)
	}
	return "", errors.New(b.String())
}

// remoteInfo returns "Key: value" fields of flatpak remote-info.
func remoteInfo(r *flatpak.Runner, a *App, remote, id string) map[string]string {
	out, err := r.Output(a.Ctx, "remote-info", "--user", remote, id)
	m := map[string]string{}
	if err != nil {
		return m
	}
	for _, l := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(l, ":"); ok {
			m[strings.TrimSpace(k)] = strings.TrimSpace(v)
		} else if t := strings.TrimSpace(l); t != "" && m["Title"] == "" {
			m["Title"] = t
		}
	}
	return m
}

func (a *App) installFlatpak(name string) error {
	r, err := a.flatpakRunner(true)
	if err != nil {
		return err
	}
	remote, err := a.flatpakRemote(r)
	if err != nil {
		return err
	}
	id, err := a.resolveFlatpak(r, remote, name)
	if err != nil {
		return err
	}
	key := "flatpak:" + id
	if a.Global.Programs[key] != nil && !a.Opts.Bool("reinstall") {
		ui.Info("%s is already installed (getod upgrade updates it)", key)
		return nil
	}
	info := remoteInfo(r, a, remote, id)
	if !ui.Quiet {
		via := "host flatpak"
		if !r.Host {
			via = "flatpak from the " + r.Store + " store"
		}
		fmt.Printf("%s %s %s\n", ui.Bold(key), ui.Green(info["Version"]), ui.Dim("("+remote+", "+via+")"))
		if t := info["Title"]; t != "" {
			fmt.Printf("  %s\n", t)
		}
		if rt := info["Runtime"]; rt != "" {
			fmt.Printf("  runtime %s · download %s (runtimes not yet installed come on top)\n", rt, info["Download"])
		}
	}
	if a.Opts.Bool("dry-run", "n") {
		return nil
	}
	if !ui.Confirm("Install?") {
		return &exitError{code: 1}
	}
	args := []string{"install", "--user", "--noninteractive", "-y"}
	if a.Opts.Bool("reinstall") {
		args = append(args, "--reinstall")
	}
	if err := r.Run(a.Ctx, append(args, remote, id)...); err != nil {
		return fmt.Errorf("flatpak install: %w", err)
	}
	return a.registerFlatpak(r, id, remote)
}

// registerFlatpak records an installed app: a launcher, a command and its
// desktop entry.
func (a *App) registerFlatpak(r *flatpak.Runner, id, remote string) error {
	key := "flatpak:" + id
	ver := ""
	if apps, err := r.Installed(a.Ctx); err == nil {
		for _, ap := range apps {
			if ap.ID == id {
				ver = ap.Version
				if ver == "" {
					ver = ap.Branch
				}
			}
		}
	}
	cmd := flatpak.CommandName(id)
	if as := a.Opts.Value("as"); as != "" {
		cmd = as
	}
	dir := filepath.Join(a.Cfg.Paths.ProgramsDir(), "flatpak", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	launcher := filepath.Join(dir, cmd)
	body := "#!/bin/sh\nexec " + shellQuote(r.Wrapper) + " run " + shellQuote(id) + " \"$@\"\n"
	if err := os.WriteFile(launcher, []byte(body), 0o755); err != nil {
		return err
	}
	old := a.Global.Programs[key]
	a.noteProgram(key, old, ver)
	a.Global.Programs[key] = &db.Program{Key: key, Version: ver, Dir: dir, Commands: map[string]string{cmd: launcher},
		Kind: "flatpak", Origin: remote, Installed: time.Now()}
	if !a.Opts.Bool("no-export") {
		res := export.ProgramShims(a.Global, a.Cfg.Paths, a.Cfg.Settings.ExportMode, key, map[string]string{cmd: launcher}, a.Opts.Bool("force-export"))
		a.reportExport(res, key)
		// a host flatpak's own exports are already visible to desktops
		if !r.Host || r.UserDir != "" {
			icon := r.BestIcon(id)
			for _, f := range r.Exports(id) {
				b, err := os.ReadFile(f)
				if err != nil {
					continue
				}
				exec := ""
				if r.Host { // its Exec names the host flatpak; route through the wrapper for getod's settings
					exec = launcher
				}
				export.ProgramDesktop(a.Global, a.Cfg.Paths, key, "flatpak-"+strings.TrimSuffix(filepath.Base(f), ".desktop"), b, exec, icon)
			}
		}
	}
	ui.Info("installed %s %s (run it as %s)", key, ver, cmd)
	return a.saveGlobal()
}

func cmdFlatpak(a *App) error {
	r, err := a.flatpakRunner(false)
	if err != nil {
		return err
	}
	args := append(append([]string{}, a.Opts.Pos...), a.Opts.Trailing...)
	if len(args) == 0 {
		args = []string{"--help"}
	}
	c := r.Cmd(a.Ctx, args...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := c.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return &exitError{code: ee.ExitCode()}
		}
		return err
	}
	return nil
}

func (a *App) removeFlatpak(pr *db.Program) error {
	r, err := a.flatpakRunner(false)
	if err != nil { // flatpak itself is gone: forget the app, its files stay
		ui.Warn("%v; removing getod's records of %s only", err, pr.Key)
		return nil
	}
	id := strings.TrimPrefix(pr.Key, "flatpak:")
	if err := r.Run(a.Ctx, "uninstall", "--user", "--noninteractive", "-y", id); err != nil {
		return fmt.Errorf("flatpak uninstall: %w", err)
	}
	r.Run(a.Ctx, "uninstall", "--user", "--noninteractive", "-y", "--unused") // runtimes nothing needs any more
	return nil
}

// upgradeFlatpaks updates every user-installed app and runtime.
func (a *App) upgradeFlatpaks(dry bool) {
	var keys []string
	for k, pr := range a.Global.Programs {
		if pr.Kind == "flatpak" {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return
	}
	r, err := a.flatpakRunner(false)
	if err != nil {
		ui.Warn("flatpak: %v", err)
		return
	}
	ups, err := r.Updates(a.Ctx)
	if err != nil {
		ui.Warn("%v", err)
		return
	}
	if len(ups) == 0 {
		ui.Info("flatpak: up to date")
		return
	}
	for _, u := range ups {
		fmt.Printf("%-30s %s\n", "flatpak:"+u.ID, ui.Green(u.Version))
	}
	if dry {
		return
	}
	if err := r.Run(a.Ctx, "update", "--user", "--noninteractive", "-y"); err != nil {
		ui.Error("flatpak update: %v", err)
		return
	}
	if apps, err := r.Installed(a.Ctx); err == nil {
		for _, ap := range apps {
			if pr := a.Global.Programs["flatpak:"+ap.ID]; pr != nil && ap.Version != "" && ap.Version != pr.Version {
				a.noteProgram(pr.Key, pr, ap.Version)
				pr.Version = ap.Version
			}
		}
	}
	a.saveGlobal()
}

// ---------------------------------------------------------------- AppImage

// appImageFeed returns the AppImageHub catalog, refreshed once a day.
func (a *App) appImageFeed() ([]appimage.App, error) {
	path := filepath.Join(a.Cfg.Paths.IndexDir(), "appimagehub.json")
	if fi, err := os.Stat(path); err != nil || time.Since(fi.ModTime()) > 24*time.Hour {
		if _, err := a.Env.Fetch.Fetch(a.Ctx, []string{appimage.FeedURL}, path, fetch.Opts{Conditional: true, Label: "AppImageHub catalog"}); err != nil {
			if _, serr := os.Stat(path); serr != nil {
				return nil, err
			}
			ui.Warn("AppImageHub catalog: %v (using the cached copy)", err)
		} else {
			now := time.Now()
			os.Chtimes(path, now, now)
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return appimage.ParseFeed(b)
}

// appImageAsset picks the AppImage of a release for this machine.
func appImageAsset(rel *forge.Release) *forge.Asset {
	names := make([]string, len(rel.Assets))
	for i, as := range rel.Assets {
		names[i] = as.Name
	}
	if i := appimage.PickAsset(names, string(arch.Host())); i >= 0 {
		return &rel.Assets[i]
	}
	return nil
}

// installAppImageApp installs an app from the AppImageHub catalog.
func (a *App) installAppImageApp(name string) error {
	apps, err := a.appImageFeed()
	if err != nil {
		return err
	}
	app := appimage.Find(apps, name)
	if app == nil {
		msg := fmt.Sprintf("no AppImage named %q in the AppImageHub catalog", name)
		if s := appimage.Search(apps, name); len(s) > 0 {
			var n []string
			for i := 0; i < len(s) && i < 5; i++ {
				n = append(n, s[i].Name)
			}
			msg += "; did you mean " + strings.Join(n, ", ") + "?"
		}
		return errors.New(msg)
	}
	repo := app.GitHub()
	if repo == "" {
		msg := app.Name + " is not released on GitHub, so getod cannot fetch or update it"
		if d := app.Download(); d != "" {
			msg += "; download it from " + d + " and run: getod install ./<file>.AppImage"
		}
		return errors.New(msg)
	}
	ref, _ := forge.Parse("github:" + repo)
	key := "appimage:" + appimage.CommandName(app.Name)
	return a.installAppImageRelease(key, ref, app.Summary())
}

// installAppImageRelease installs the newest AppImage of a GitHub release.
func (a *App) installAppImageRelease(key string, ref *forge.Ref, desc string) error {
	rel, err := a.forgeClient().LatestRelease(a.Ctx, ref, "")
	if err != nil {
		return err
	}
	asset := appImageAsset(rel)
	if asset == nil {
		return fmt.Errorf("%s %s has no AppImage for %s", ref.Key(), rel.Tag, arch.Host())
	}
	if old := a.Global.Programs[key]; old != nil && old.Version == rel.Tag && !a.Opts.Bool("reinstall") {
		ui.Info("%s %s is already installed", key, rel.Tag)
		return nil
	}
	if !ui.Quiet {
		fmt.Printf("%s %s %s\n", ui.Bold(key), ui.Green(rel.Tag), ui.Dim("(AppImage from "+ref.Key()+")"))
		if desc != "" {
			fmt.Printf("  %s\n", ui.Truncate(desc, max(ui.Width()-4, 30)))
		}
		fmt.Printf("  asset  %s · %s\n", asset.Name, fetch.HumanSize(asset.Size))
	}
	if a.Opts.Bool("dry-run", "n") {
		return nil
	}
	if !ui.Confirm("Install?") {
		return &exitError{code: 1}
	}
	dl := filepath.Join(a.Cfg.Paths.PkgCacheDir(), "programs", "appimage", asset.Name)
	if _, err := a.Env.Fetch.Fetch(a.Ctx, []string{asset.URL}, dl, fetch.Opts{Checksum: asset.Digest, Size: asset.Size, Label: asset.Name}); err != nil {
		return err
	}
	return a.placeAppImage(key, dl, rel.Tag, ref.Key(), asset.Name)
}

func (a *App) installAppImageFile(file string) error {
	abs, err := filepath.Abs(file)
	if err != nil {
		return err
	}
	name := appimage.CommandName(filepath.Base(abs))
	if as := a.Opts.Value("as"); as != "" {
		name = as
	}
	key := "appimage:" + name
	ver := "local"
	if fi, err := os.Stat(abs); err == nil {
		ver = "local-" + fi.ModTime().Format("20060102.150405")
	}
	if !ui.Quiet {
		fmt.Printf("%s %s %s\n", ui.Bold(key), ui.Green(ver), ui.Dim("("+abs+"; local file, updates are up to you)"))
	}
	if a.Opts.Bool("dry-run", "n") {
		return nil
	}
	if !ui.Confirm("Install?") {
		return &exitError{code: 1}
	}
	return a.placeAppImage(key, abs, ver, "", filepath.Base(abs))
}

// placeAppImage installs an AppImage file as program key: kept as one file
// when FUSE works here, else unpacked (AppRun is started directly).
func (a *App) placeAppImage(key, file, ver, origin, asset string) error {
	name := strings.TrimPrefix(key, "appimage:")
	if r, ok := forge.Parse(key); ok {
		name = appimage.CommandName(r.Repo)
	}
	dir := filepath.Join(a.Cfg.Paths.ProgramsDir(), "appimage", name, strings.ReplaceAll(ver, "/", "_"))
	tmp := dir + ".tmp"
	os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return err
	}
	fail := func(err error) error { os.RemoveAll(tmp); return err }
	img := filepath.Join(tmp, name+".AppImage")
	if err := copyFile(file, img); err != nil {
		return fail(err)
	}
	os.Chmod(img, 0o755)
	unpack := a.Opts.Bool("extract") || (!appimage.FUSEWorks(img) && !a.Opts.Bool("no-extract"))
	if appimage.Type(img) != 2 {
		unpack = false // type 1 cannot be unpacked by its runtime; it needs FUSE
	}
	var metaRoot string
	if unpack {
		ui.Info("unpacking %s (FUSE is not usable here, or --extract): starts faster, uses more disk", filepath.Base(file))
		root, err := appimage.Extract(a.Ctx, img, tmp, "")
		if err != nil {
			return fail(err)
		}
		if err := os.Rename(root, filepath.Join(tmp, "app")); err != nil {
			return fail(err)
		}
		os.Remove(img)
		metaRoot = filepath.Join(tmp, "app")
	} else if appimage.Type(img) == 2 {
		mdir := filepath.Join(tmp, "meta")
		for _, pat := range []string{"*.desktop", ".DirIcon", "*.png", "*.svg"} {
			appimage.Extract(a.Ctx, img, mdir, pat) // best effort
		}
		metaRoot = filepath.Join(mdir, "squashfs-root")
	}
	meta := appimage.ReadMeta(metaRoot, name)
	cmd := name
	if meta.Command != "" { // what its desktop entry runs: nvim, not neovim
		cmd = meta.Command
	}
	if old := a.Global.Programs[key]; old != nil { // keep the name across upgrades
		for c := range old.Commands {
			cmd = c
		}
	}
	if as := a.Opts.Value("as"); as != "" {
		cmd = as
	}
	icon := ""
	if meta.Icon != "" {
		ext := filepath.Ext(meta.Icon)
		if ext == "" {
			ext = ".png"
		}
		if copyFile(meta.Icon, filepath.Join(tmp, "icon"+ext)) == nil {
			icon = filepath.Join(dir, "icon"+ext)
		}
	}
	var launcher string
	if unpack {
		launcher = filepath.Join(dir, cmd)
		appdir := filepath.Join(dir, "app")
		body := "#!/bin/sh\nAPPDIR=" + shellQuote(appdir) + "\nAPPIMAGE=" + shellQuote(appdir) + "\nexport APPDIR APPIMAGE\nexec \"$APPDIR/AppRun\" \"$@\"\n"
		if err := os.WriteFile(filepath.Join(tmp, cmd), []byte(body), 0o755); err != nil {
			return fail(err)
		}
	} else {
		launcher = filepath.Join(dir, name+".AppImage")
	}
	os.RemoveAll(filepath.Join(tmp, "meta"))
	old := a.Global.Programs[key]
	if old != nil {
		export.RemoveShims(a.Global, a.Cfg.Paths, "program", key)
		export.RemoveDesktop(a.Global, "program", key)
		if old.Dir != dir {
			os.RemoveAll(old.Dir)
		}
	}
	os.RemoveAll(dir)
	if err := os.Rename(tmp, dir); err != nil {
		return fail(err)
	}
	if origin == "" && old != nil && strings.HasPrefix(key, "github:") {
		origin = key
	}
	a.noteProgram(key, old, ver)
	a.Global.Programs[key] = &db.Program{Key: key, Version: ver, Dir: dir, Commands: map[string]string{cmd: launcher},
		Asset: asset, Installed: time.Now(), Kind: "appimage", Origin: origin}
	if !a.Opts.Bool("no-export") {
		res := export.ProgramShims(a.Global, a.Cfg.Paths, a.Cfg.Settings.ExportMode, key, map[string]string{cmd: launcher}, a.Opts.Bool("force-export"))
		a.reportExport(res, key)
		if meta.Desktop != nil {
			if f, err := export.ProgramDesktop(a.Global, a.Cfg.Paths, key, "appimage-"+name, meta.Desktop, launcher, icon); err == nil {
				a.Env.Logf("desktop entry %s", f)
			}
		}
	}
	how := "single file, mounted with FUSE when run"
	if unpack {
		how = "unpacked"
	}
	ui.Info("installed %s %s → %s (%s)", key, ver, dir, how)
	return a.saveGlobal()
}

// upgradeAppImage updates an AppImage that came from GitHub.
func (a *App) upgradeAppImage(pr *db.Program, dry bool) {
	origin := pr.Origin
	if origin == "" && strings.HasPrefix(pr.Key, "github:") {
		origin = pr.Key
	}
	ref, ok := forge.Parse(origin)
	if !ok {
		ui.Info("%s: installed from a file; nothing to check", pr.Key)
		return
	}
	rel, err := a.forgeClient().LatestRelease(a.Ctx, ref, "")
	if err != nil || rel == nil {
		a.Env.Logf("%s: %v", pr.Key, err)
		return
	}
	if rel.Tag == pr.Version {
		ui.Info("%s: up to date (%s)", pr.Key, pr.Version)
		return
	}
	asset := appImageAsset(rel)
	if asset == nil {
		ui.Warn("%s %s has no AppImage for this machine", pr.Key, rel.Tag)
		return
	}
	fmt.Printf("%-30s %s → %s\n", pr.Key, ui.Dim(pr.Version), ui.Green(rel.Tag))
	if dry {
		return
	}
	dl := filepath.Join(a.Cfg.Paths.PkgCacheDir(), "programs", "appimage", asset.Name)
	if _, err := a.Env.Fetch.Fetch(a.Ctx, []string{asset.URL}, dl, fetch.Opts{Checksum: asset.Digest, Size: asset.Size, Label: asset.Name}); err != nil {
		ui.Error("%s: %v", pr.Key, err)
		return
	}
	if err := a.placeAppImage(pr.Key, dl, rel.Tag, origin, asset.Name); err != nil {
		ui.Error("%s: %v", pr.Key, err)
	}
}

// ---------------------------------------------------------------- AUR

func (a *App) aurClient() *aur.Client {
	return &aur.Client{Get: func(ctx context.Context, u string) ([]byte, error) { return a.Env.Fetch.Get(ctx, u, nil) }}
}

// aurSource is the Arch store AUR packages are built in.
func (a *App) aurSource() (*config.Source, error) {
	if n := a.Opts.Value("in"); n != "" {
		s := a.Cfg.Source(n)
		if s == nil || s.Backend != "pacman" {
			return nil, fmt.Errorf("--in %s: AUR packages need an Arch (pacman) source", n)
		}
		return s, nil
	}
	for _, r := range a.Global.AUR {
		if s := a.Cfg.Source(r.Store); s != nil {
			return s, nil
		}
	}
	for _, s := range a.Cfg.Sources {
		if s.Enabled && s.Backend == "pacman" && s.Flavor == "arch" && s.Installable(a.Cfg.Paths.Termux) {
			return s, nil
		}
	}
	return nil, errors.New("AUR packages are built in an Arch store, but no Arch source is enabled (getod source enable arch)")
}

// installAUR builds and installs AUR packages. keep, when set, gives the
// explicit flags to restore (upgrades), else targets become explicit.
func (a *App) installAUR(names []string, keep map[string]bool) error {
	src, err := a.aurSource()
	if err != nil {
		return err
	}
	ix, err := a.Index(src.Name)
	if err != nil {
		return fmt.Errorf("%s: %w (run getod update %s)", src.Name, err, src.Name)
	}
	st, err := store.Open(a.Env, src)
	if err != nil {
		return err
	}
	sch := version.ForBackend("pacman")
	repo := func(c version.Constraint) bool {
		if in := st.State.Packages[c.Name]; in != nil && (a.Global.AUR[c.Name] == nil || !keepRebuilding(names, c.Name)) {
			return true
		}
		for _, p := range append(ix.Lookup(c.Name), ix.Providers(c.Name)...) {
			if c.Op == "" || c.Name != p.Name || version.Satisfied(sch, p.Version, c.Op, c.Version) {
				return true
			}
		}
		return false
	}
	check := a.Opts.Bool("check")
	plan, err := a.aurClient().Resolve(a.Ctx, names, repo, check)
	if err != nil {
		return err
	}
	if len(plan.Missing) > 0 {
		return fmt.Errorf("dependencies found neither in %s nor in the AUR: %s", src.Name, strings.Join(plan.Missing, ", "))
	}
	if !ui.Quiet {
		fmt.Printf("%s %s\n", ui.Bold("AUR"), ui.Dim("(built with makepkg in the "+src.Name+" store)"))
		for _, base := range plan.Build {
			for _, p := range base {
				role := "dependency"
				if plan.Explicit[p.Name] {
					role = "requested"
				}
				flags := fmt.Sprintf("%d votes, %s", p.NumVotes, role)
				if p.Maintainer == "" {
					flags += ", " + ui.Yellow("orphaned")
				}
				if p.OutOfDate != 0 {
					flags += ", " + ui.Yellow("flagged out of date")
				}
				fmt.Printf("  %s %s %s\n", ui.Bold(p.Name), ui.Green(p.Version), ui.Dim("("+flags+")"))
			}
		}
		if len(plan.RepoDeps) > 0 {
			fmt.Printf("  %d package(s) from %s to build and run them\n", len(plan.RepoDeps), src.Name)
		}
		fmt.Println(ui.Dim("  AUR packages are user-submitted; --review shows each PKGBUILD first. Sources are checksum-verified; PGP signatures are not checked."))
	}
	if a.Opts.Bool("review") {
		for _, base := range plan.Build {
			b, err := a.Env.Fetch.Get(a.Ctx, aur.PKGBUILDURL(base[0].PackageBase), nil)
			if err != nil {
				return err
			}
			fmt.Printf("\n%s\n%s\n", ui.Bold("==> PKGBUILD of "+base[0].PackageBase), string(b))
		}
	}
	if a.Opts.Bool("dry-run", "n") {
		return nil
	}
	if !ui.Confirm("Build and install?") {
		return &exitError{code: 1}
	}
	tools := []string{"base-devel"}
	if err := a.ensureStorePackages(st, ix, tools, plan.RepoDeps); err != nil {
		return err
	}
	// the toolchain stays for later AUR builds instead of going with the
	// next `getod remove`; dependencies of a single build still do
	if st, err := store.Open(a.Env, src); err == nil {
		if in := st.State.Packages["base-devel"]; in != nil && !in.Explicit {
			st.SetExplicit(tools, true)
		}
	}
	work := filepath.Join(st.Root, "var/tmp/getod-aur")
	if err := os.MkdirAll(work, 0o755); err != nil {
		return err
	}
	conf := "source /etc/makepkg.conf\nOPTIONS+=(!debug)\nMAKEFLAGS=\"-j$(nproc)\"\nPKGEXT='.pkg.tar.zst'\nCOMPRESSZST=(zstd -c -T0 -1 -)\n"
	if err := os.WriteFile(filepath.Join(work, "makepkg.conf"), []byte(conf), 0o644); err != nil {
		return err
	}
	for _, base := range plan.Build {
		if err := a.buildAURBase(src, base, plan, keep); err != nil {
			return err
		}
	}
	ui.Info("base-devel stays in the %s store for AUR builds (getod remove %s:base-devel drops it); other build dependencies go with getod autoremove", src.Name, src.Name)
	return nil
}

// keepRebuilding: during an upgrade, an AUR package being upgraded is not
// "satisfied" by its own installed copy.
func keepRebuilding(names []string, n string) bool {
	for _, x := range names {
		if x == n {
			return true
		}
	}
	return false
}

func (a *App) buildAURBase(src *config.Source, base []*aur.Package, plan *aur.Plan, keep map[string]bool) error {
	p0 := base[0]
	st, err := store.Open(a.Env, src)
	if err != nil {
		return err
	}
	tarball := filepath.Join(a.Cfg.Paths.PkgCacheDir(), "aur", p0.PackageBase+"-"+p0.Version+".tar.gz")
	if _, err := a.Env.Fetch.Fetch(a.Ctx, []string{p0.SnapshotURL()}, tarball, fetch.Opts{Label: p0.PackageBase + " (AUR)"}); err != nil {
		return err
	}
	work := filepath.Join(st.Root, "var/tmp/getod-aur")
	bdir := filepath.Join(work, p0.PackageBase)
	out := filepath.Join(work, "out-"+p0.PackageBase)
	os.RemoveAll(bdir)
	os.RemoveAll(out)
	f, err := os.Open(tarball)
	if err != nil {
		return err
	}
	x := &archive.Extractor{Root: work}
	err = x.Tar(f, nil)
	f.Close()
	if err != nil {
		return fmt.Errorf("unpacking %s: %w", filepath.Base(tarball), err)
	}
	if _, err := os.Stat(filepath.Join(bdir, "PKGBUILD")); err != nil {
		return fmt.Errorf("%s: no PKGBUILD in the AUR snapshot", p0.PackageBase)
	}
	os.MkdirAll(out, 0o755)
	flags := "--noconfirm --nodeps --skippgpcheck --noprogressbar -f"
	if !a.Opts.Bool("check") {
		flags += " --nocheck"
	}
	ui.Info("building %s %s from the AUR", p0.PackageBase, p0.Version)
	inner := "/var/tmp/getod-aur/" + p0.PackageBase
	script := "export PKGDEST=/var/tmp/getod-aur/out-" + p0.PackageBase + " MAKEPKG_CONF=/var/tmp/getod-aur/makepkg.conf BUILDDIR=" + inner + "/build\nmakepkg " + flags
	code, err := a.runInStore(st, inner, script, nil)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("makepkg failed for %s (exit %d); the build directory is %s", p0.PackageBase, code, bdir)
	}
	want := map[string]bool{}
	for _, p := range base {
		want[p.Name] = true
	}
	built, _ := filepath.Glob(filepath.Join(out, "*.pkg.tar*"))
	var files []string
	for _, b := range built {
		if p, err := readPacman(b); err == nil && want[p] {
			files = append(files, b)
		}
	}
	if len(files) == 0 {
		return fmt.Errorf("makepkg produced no package for %s", p0.PackageBase)
	}
	// install the built files into the store like `getod install ./file`
	saved, savedYes := a.Opts, ui.Yes
	a.Opts = &Flags{Bools: map[string]bool{"y": true, "foreign": true, "no-export": saved.Bool("no-export"), "force-export": saved.Bool("force-export")},
		Values: map[string]string{"s": src.Name}, Pos: files}
	ui.Yes = true
	err = cmdInstall(a)
	a.Opts, ui.Yes = saved, savedYes
	if err != nil {
		return err
	}
	// dependencies stay dependencies; upgrades keep what the user had
	var deps []string
	for _, p := range base {
		explicit := plan.Explicit[p.Name]
		if keep != nil {
			explicit = keep[p.Name]
		}
		if !explicit {
			deps = append(deps, p.Name)
		}
		a.Global.AUR[p.Name] = &db.AURRecord{Store: src.Name, Base: p.PackageBase, Version: p.Version, Built: time.Now()}
	}
	if len(deps) > 0 {
		if st, err := store.Open(a.Env, src); err == nil {
			st.SetExplicit(deps, false)
		}
	}
	os.RemoveAll(bdir)
	os.RemoveAll(out)
	return a.saveGlobal()
}

// readPacman reads a built package's name.
func readPacman(file string) (string, error) {
	be, err := backend.Get("pacman")
	if err != nil {
		return "", err
	}
	lr, ok := be.(backend.LocalReader)
	if !ok {
		return "", errors.New("pacman backend cannot read package files")
	}
	p, err := lr.ReadPackage(file)
	if err != nil {
		return "", err
	}
	return p.Name, nil
}

// pruneAUR forgets AUR records whose package is gone from its store.
func (a *App) pruneAUR() {
	changed := false
	vers := map[string]map[string]string{}
	for n, r := range a.Global.AUR {
		v, ok := vers[r.Store]
		if !ok {
			v = store.InstalledVersions(a.Cfg.Paths, r.Store)
			vers[r.Store] = v
		}
		if v[n] == "" {
			delete(a.Global.AUR, n)
			changed = true
		}
	}
	if changed {
		a.saveGlobal()
	}
}

// aurOutdated returns AUR packages with a newer version in the AUR.
func (a *App) aurOutdated() ([]*aur.Package, error) {
	a.pruneAUR()
	if len(a.Global.AUR) == 0 {
		return nil, nil
	}
	names := make([]string, 0, len(a.Global.AUR))
	for n := range a.Global.AUR {
		names = append(names, n)
	}
	sort.Strings(names)
	info, err := a.aurClient().Info(a.Ctx, names)
	if err != nil {
		return nil, err
	}
	sch := version.ForBackend("pacman")
	var out []*aur.Package
	for _, n := range names {
		p := info[n]
		if p == nil {
			ui.Warn("%s is no longer in the AUR", n)
			continue
		}
		if sch.Compare(p.Version, a.Global.AUR[n].Version) > 0 {
			out = append(out, p)
		}
	}
	return out, nil
}

// upgradeAUR rebuilds AUR packages that have a newer version.
func (a *App) upgradeAUR(dry bool) {
	ups, err := a.aurOutdated()
	if err != nil {
		ui.Warn("AUR: %v", err)
		return
	}
	if len(ups) == 0 {
		if len(a.Global.AUR) > 0 {
			ui.Info("AUR: up to date")
		}
		return
	}
	var names []string
	keep := map[string]bool{}
	for _, p := range ups {
		rec := a.Global.AUR[p.Name]
		fmt.Printf("%-30s %s → %s\n", "aur:"+p.Name, ui.Dim(rec.Version), ui.Green(p.Version))
		if _, held := a.Global.Holds[rec.Store+":"+p.Name]; held {
			ui.Info("aur:%s: held", p.Name)
			continue
		}
		names = append(names, p.Name)
	}
	if dry || len(names) == 0 {
		return
	}
	for _, n := range names {
		keep[n] = false
	}
	if st, err := store.Open(a.Env, a.Cfg.Source(a.Global.AUR[names[0]].Store)); err == nil {
		for _, n := range names {
			if in := st.State.Packages[n]; in != nil {
				keep[n] = in.Explicit
			}
		}
	}
	if err := a.installAUR(names, keep); err != nil {
		ui.Error("AUR: %v", err)
	}
}

func cmdAUR(a *App) error {
	if len(a.Opts.Pos) < 2 {
		return errors.New("usage: getod aur pkgbuild|search|info <name>")
	}
	c := a.aurClient()
	arg := strings.Join(a.Opts.Pos[1:], " ")
	switch a.Opts.Pos[0] {
	case "pkgbuild":
		info, err := c.Info(a.Ctx, []string{arg})
		if err != nil {
			return err
		}
		base := arg
		if p := info[arg]; p != nil {
			base = p.PackageBase
		}
		b, err := a.Env.Fetch.Get(a.Ctx, aur.PKGBUILDURL(base), nil)
		if err != nil {
			return err
		}
		os.Stdout.Write(b)
		return nil
	case "search":
		return a.searchAUR(arg)
	case "info":
		return a.infoAUR(arg)
	}
	return fmt.Errorf("unknown aur subcommand %q", a.Opts.Pos[0])
}

// ---------------------------------------------------------------- search / info

func (a *App) searchAUR(q string) error {
	res, err := a.aurClient().Search(a.Ctx, q, "")
	if err != nil {
		return err
	}
	limit := a.Opts.Int(25, "limit")
	w := ui.Width()
	for i, p := range res {
		if i == limit {
			fmt.Printf("%s\n", ui.Dim(fmt.Sprintf("… %d more (--limit)", len(res)-limit)))
			break
		}
		fmt.Printf("%s %s %s\n", ui.Bold("aur:"+p.Name), ui.Green(p.Version), ui.Dim(fmt.Sprintf("(%d votes)", p.NumVotes)))
		if p.Description != "" {
			fmt.Printf("    %s\n", ui.Truncate(p.Description, max(w-6, 20)))
		}
	}
	if len(res) == 0 {
		return &exitError{code: 1}
	}
	return nil
}

func (a *App) searchFlatpak(q string) error {
	r, err := a.flatpakRunner(false)
	if err != nil {
		return err
	}
	remote, err := a.flatpakRemote(r)
	if err != nil {
		return err
	}
	a.refreshAppstream(r, remote)
	apps, err := r.Search(a.Ctx, q)
	if err != nil {
		return err
	}
	w := ui.Width()
	for _, ap := range apps {
		fmt.Printf("%s %s %s\n", ui.Bold("flatpak:"+ap.ID), ui.Green(ap.Version), ui.Dim(ap.Name))
		if ap.Description != "" {
			fmt.Printf("    %s\n", ui.Truncate(ap.Description, max(w-6, 20)))
		}
	}
	if len(apps) == 0 {
		return &exitError{code: 1}
	}
	return nil
}

func (a *App) searchAppImage(q string) error {
	apps, err := a.appImageFeed()
	if err != nil {
		return err
	}
	res := appimage.Search(apps, q)
	limit := a.Opts.Int(25, "limit")
	w := ui.Width()
	for i, ap := range res {
		if i == limit {
			fmt.Printf("%s\n", ui.Dim(fmt.Sprintf("… %d more (--limit)", len(res)-limit)))
			break
		}
		where := ui.Dim("(download page only)")
		if r := ap.GitHub(); r != "" {
			where = ui.Dim("(github:" + r + ")")
		}
		fmt.Printf("%s %s\n", ui.Bold("appimage:"+appimage.CommandName(ap.Name)), where)
		if d := ap.Summary(); d != "" {
			fmt.Printf("    %s\n", ui.Truncate(d, max(w-6, 20)))
		}
	}
	if len(res) == 0 {
		return &exitError{code: 1}
	}
	return nil
}

// searchExt handles search --aur / --flatpak / --appimage; ok=false when
// none was asked for.
func (a *App) searchExt() (bool, error) {
	q := strings.Join(a.Opts.Pos, " ")
	switch {
	case a.Opts.Bool("aur"):
		return true, a.searchAUR(q)
	case a.Opts.Bool("flatpak"):
		return true, a.searchFlatpak(q)
	case a.Opts.Bool("appimage"):
		return true, a.searchAppImage(q)
	}
	return false, nil
}

func (a *App) infoAUR(name string) error {
	info, err := a.aurClient().Info(a.Ctx, []string{name})
	if err != nil {
		return err
	}
	p := info[name]
	if p == nil {
		return fmt.Errorf("%s is not in the AUR", name)
	}
	row := func(k, v string) {
		if v != "" {
			fmt.Printf("%-15s: %s\n", ui.Bold(k), v)
		}
	}
	row("Source", "AUR (built in an Arch store)")
	row("Name", p.Name)
	row("Version", p.Version)
	row("Description", p.Description)
	row("URL", p.URL)
	row("Package base", p.PackageBase)
	maint := p.Maintainer
	if maint == "" {
		maint = "none (orphaned)"
	}
	row("Maintainer", maint)
	row("Votes", fmt.Sprintf("%d (popularity %.2f)", p.NumVotes, p.Popularity))
	if p.OutOfDate != 0 {
		row("Out of date", time.Unix(p.OutOfDate, 0).Format("2006-01-02"))
	}
	row("Last modified", time.Unix(p.LastModified, 0).Format("2006-01-02"))
	row("License", strings.Join(p.License, " "))
	row("Depends", strings.Join(p.Depends, " "))
	row("Make depends", strings.Join(p.MakeDepends, " "))
	if r := a.Global.AUR[name]; r != nil {
		row("Installed", r.Version+" in "+r.Store+" ("+r.Built.Format("2006-01-02 15:04")+")")
	}
	return nil
}

func (a *App) infoExt(kind, name string) error {
	switch kind {
	case "aur":
		return a.infoAUR(name)
	case "flatpak":
		r, err := a.flatpakRunner(false)
		if err != nil {
			return err
		}
		remote, err := a.flatpakRemote(r)
		if err != nil {
			return err
		}
		id, err := a.resolveFlatpak(r, remote, name)
		if err != nil {
			return err
		}
		if err := r.Run(a.Ctx, "remote-info", "--user", remote, id); err != nil {
			return err
		}
		if pr := a.Global.Programs["flatpak:"+id]; pr != nil {
			fmt.Printf("\nInstalled: %s (%s)\n", pr.Version, pr.Installed.Format("2006-01-02 15:04"))
		}
		return nil
	case "appimage":
		apps, err := a.appImageFeed()
		if err != nil {
			return err
		}
		app := appimage.Find(apps, name)
		if app == nil {
			return fmt.Errorf("no AppImage named %q in the AppImageHub catalog", name)
		}
		row := func(k, v string) {
			if v != "" {
				fmt.Printf("%-15s: %s\n", ui.Bold(k), v)
			}
		}
		row("Source", "AppImageHub")
		row("Name", app.Name)
		row("Description", app.Summary())
		row("License", app.License)
		row("Categories", strings.Join(app.Categories, ", "))
		if r := app.GitHub(); r != "" {
			row("Releases", "github:"+r)
		} else {
			row("Download", app.Download())
		}
		if pr := a.Global.Programs["appimage:"+appimage.CommandName(app.Name)]; pr != nil {
			row("Installed", pr.Version+" ("+pr.Installed.Format("2006-01-02 15:04")+")")
		}
		return nil
	}
	return fmt.Errorf("getod info does not handle %s", kind)
}

// extProgramKey maps a remove argument to an installed program key.
func (a *App) extProgramKey(kind, name string) string {
	switch kind {
	case "flatpak":
		if a.Global.Programs["flatpak:"+name] != nil {
			return "flatpak:" + name
		}
		for k, pr := range a.Global.Programs {
			if pr.Kind == "flatpak" && (flatpak.CommandName(strings.TrimPrefix(k, "flatpak:")) == strings.ToLower(name) || pr.Commands[name] != "") {
				return k
			}
		}
	case "appimage":
		if a.Global.Programs["appimage:"+name] != nil {
			return "appimage:" + name
		}
		for k, pr := range a.Global.Programs {
			if pr.Kind == "appimage" && pr.Commands[name] != "" {
				return k
			}
		}
	}
	return ""
}
