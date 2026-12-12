package cli

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/IgorCielniak/lpm/internal/export"
	"github.com/IgorCielniak/lpm/internal/runtime"
	"github.com/IgorCielniak/lpm/internal/store"
	"github.com/IgorCielniak/lpm/internal/ui"
	"github.com/IgorCielniak/lpm/internal/version"
)

func init() {
	register(&command{Name: "bundle", Lock: true, Args: "<source:package> [-o FILE.tar.gz] [--cmd COMMAND] [--from-store]",
		Help: "Pack a package into a portable bundle\n\nThe tarball holds a root filesystem with the package and its dependencies, a copy of lpm and\na launcher: unpack it anywhere and run ./run.sh [args] (LPM_BUNDLE_CMD picks another command).\nThe root is built in a temporary store; --from-store packs the existing store instead.",
		Run:  cmdBundle})
	register(&command{Name: "__exec-root", Stop: true, Args: "[--runtime R] <root> <command> [args...]",
		Help: "internal: run a command inside an arbitrary root filesystem (used by bundles)", Run: cmdExecRoot})
	valueFlags["cmd"] = true
}

func cmdExecRoot(a *App) error {
	if len(a.Opts.Pos) == 0 || len(a.Opts.Trailing) == 0 {
		return errors.New("usage: lpm __exec-root <root> <command> [args...]")
	}
	root, err := filepath.Abs(a.Opts.Pos[0])
	if err != nil {
		return err
	}
	if fi, err := os.Stat(root); err != nil || !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", root)
	}
	pref := a.Opts.Value("runtime")
	if pref == "" {
		pref = a.Cfg.Settings.Runtime
	}
	kind, err := runtime.Choose(pref)
	if err != nil {
		return err
	}
	argv := a.Opts.Trailing
	if _, err := runtime.Which(root, argv[0]); err != nil {
		return err
	}
	code, err := runtime.Run(kind, runtime.Spec{Root: root, Argv: argv, Termux: a.Cfg.Paths.Termux, Exec: true})
	if err != nil {
		return err
	}
	if code != 0 {
		return &ExitError{Code: code}
	}
	return nil
}

func cmdBundle(a *App) error {
	if len(a.Opts.Pos) != 1 {
		return errors.New("usage: lpm bundle <source:package> [-o FILE.tar.gz]")
	}
	sp, err := a.spec(a.Opts.Pos[0])
	if err != nil {
		return err
	}
	src := a.Cfg.Source(sp.Source)
	if sp.Source == "" {
		srcs, err := a.syncedSources()
		if err != nil {
			return err
		}
		src, _ = a.locate(sp, srcs)
		if src == nil {
			return fmt.Errorf("no source has %s", sp.Name)
		}
	}
	if src == nil {
		return fmt.Errorf("unknown source %q", sp.Source)
	}
	out := a.Opts.Value("o", "output")
	if out == "" {
		out = sp.Name + ".tar.gz"
	}
	var st *store.Store
	if a.Opts.Bool("from-store") {
		if !store.Exists(a.Cfg.Paths, src.Name) {
			return fmt.Errorf("no %s store", src.Name)
		}
		if st, err = store.OpenFull(a.Env, src); err != nil {
			return err
		}
		if st.State.Packages[sp.Name] == nil {
			return fmt.Errorf("%s is not installed in the %s store", sp.Name, src.Name)
		}
	} else {
		// a throw-away store sharing the index and download caches
		tmp, err := os.MkdirTemp(a.Cfg.Paths.Cache, "bundle-")
		if err != nil {
			return err
		}
		env := *a.Env
		env.Paths.Data = tmp
		if st, err = store.Open(&env, src); err != nil {
			os.RemoveAll(tmp)
			return err
		}
		defer func() { st.Destroy(); os.RemoveAll(tmp) }()
		ix, err := a.Index(src.Name)
		if err != nil {
			return err
		}
		plan, err := st.PlanInstall(ix, []version.Constraint{sp.Constraint()}, false)
		if err != nil {
			return err
		}
		ui.Info("building a %s root with %d packages for %s", src.Name, len(plan.Install), sp.Name)
		if err := st.Apply(a.Ctx, plan, store.ApplyOpts{Parallel: a.Cfg.Settings.Parallel, Progress: !ui.Quiet}); err != nil {
			return err
		}
		if err := st.LoadDetails(); err != nil {
			return err
		}
	}
	inst := st.State.Packages[sp.Name]
	cmd := a.Opts.Value("cmd")
	if cmd == "" {
		cmds := export.Commands(commandFiles(st, inst))
		for _, c := range cmds {
			if c == sp.Name {
				cmd = c
			}
		}
		if cmd == "" && len(cmds) > 0 {
			cmd = cmds[0]
		}
		if cmd == "" {
			return fmt.Errorf("%s installs no commands; pass --cmd", sp.Name)
		}
	}
	top := sp.Name + "-" + strings.NewReplacer(":", "_", "/", "_").Replace(inst.Pkg.Version)
	n, err := writeBundle(out, top, st.Root, bundleLauncher(src.Name, sp.Name, inst.Pkg.Version, cmd))
	if err != nil {
		os.Remove(out)
		return err
	}
	fi, _ := os.Stat(out)
	size := int64(0)
	if fi != nil {
		size = fi.Size()
	}
	ui.Info("wrote %s (%d files, %.1f MiB): unpack and run ./%s/run.sh", out, n, float64(size)/(1<<20), top)
	return nil
}

func bundleLauncher(source, pkgName, ver, cmd string) string {
	return fmt.Sprintf(`#!/bin/sh
# portable bundle of %s:%s %s, made by lpm %s
here=$(cd "$(dirname "$0")" && pwd -P)
# keep lpm's own state inside the bundle (or in a temporary directory)
LPM_ROOT="$here/.lpm"
[ -w "$here" ] || LPM_ROOT="${TMPDIR:-/tmp}/lpm-bundle-$(id -u)"
export LPM_ROOT
exec "$here/lpm" __exec-root "$here/root" "${LPM_BUNDLE_CMD:-%s}" "$@"
`, source, pkgName, ver, Version, cmd)
}

// writeBundle writes top/{lpm,run.sh,root/...} to a gzip-compressed tarball
// and returns the number of entries.
func writeBundle(out, top, root, launcher string) (int, error) {
	f, err := os.Create(out)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	zw := gzip.NewWriter(f)
	tw := tar.NewWriter(zw)
	n := 0
	add := func(name string, mode int64, data []byte) error {
		n++
		if err := tw.WriteHeader(&tar.Header{Name: top + "/" + name, Mode: mode, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Name: top + "/", Mode: 0o755, Typeflag: tar.TypeDir}); err != nil {
		return 0, err
	}
	if err := add("run.sh", 0o755, []byte(launcher)); err != nil {
		return 0, err
	}
	self, err := os.ReadFile(export.Exe())
	if err != nil {
		return 0, err
	}
	if err := add("lpm", 0o755, self); err != nil {
		return 0, err
	}
	links := map[[2]uint64]string{} // hard links: (dev, inode) -> first name
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		name := top + "/root"
		if rel != "." {
			name += "/" + filepath.ToSlash(rel)
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		target := ""
		if fi.Mode()&os.ModeSymlink != 0 {
			if target, err = os.Readlink(p); err != nil {
				return err
			}
		} else if !fi.Mode().IsRegular() && !fi.IsDir() {
			return nil // sockets, fifos, devices: not part of a root we can ship
		}
		h, err := tar.FileInfoHeader(fi, target)
		if err != nil {
			return err
		}
		h.Name, h.Uid, h.Gid, h.Uname, h.Gname = name, 0, 0, "", ""
		if fi.IsDir() {
			h.Name += "/"
		}
		if sys, ok := fi.Sys().(*syscall.Stat_t); ok && fi.Mode().IsRegular() && sys.Nlink > 1 {
			key := [2]uint64{uint64(sys.Dev), sys.Ino}
			if first, ok := links[key]; ok {
				h.Typeflag, h.Linkname, h.Size = tar.TypeLink, first, 0
			} else {
				links[key] = name
			}
		}
		n++
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if h.Typeflag != tar.TypeReg {
			return nil
		}
		return copyFileTo(tw, p, fi.Mode())
	})
	if err != nil {
		return 0, err
	}
	if err := tw.Close(); err != nil {
		return 0, err
	}
	if err := zw.Close(); err != nil {
		return 0, err
	}
	return n, f.Close()
}

// copyFileTo copies a file, briefly making it readable when packages ship
// it without read permission (e.g. /etc/shadow with mode 000).
func copyFileTo(w io.Writer, p string, mode fs.FileMode) error {
	src, err := os.Open(p)
	if errors.Is(err, fs.ErrPermission) {
		if os.Chmod(p, mode.Perm()|0o400) == nil {
			src, err = os.Open(p)
			os.Chmod(p, mode.Perm())
		}
	}
	if err != nil {
		return err
	}
	defer src.Close()
	_, err = io.Copy(w, src)
	return err
}
