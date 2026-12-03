package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/IgorCielniak/lpm/internal/build"
	"github.com/IgorCielniak/lpm/internal/forge"
	"github.com/IgorCielniak/lpm/internal/ui"
)

const overrideTemplate = `# lpm build override for %s
# Every key is optional; uncomment what you need. See 'lpm help build'.
# This file wins over the project's own .lpm-build.toml, key by key.

# system = "cmake"        # force a build system: %s
# subdir = "src"          # build in this directory of the source tree
# deps = []               # extra packages of the build store (any distribution)
# tools = []              # extra tools: cc cmake ninja meson autotools pkgconf git cargo go python node zig perl
# pkgconfig = []          # extra pkg-config modules

# Shell steps run with set -e in the build directory. Install into
# $DESTDIR$PREFIX (PREFIX=/usr/local); $JOBS is the number of CPUs.
# pre = "./bootstrap.sh"
# steps = """
# make -j"$JOBS" PREFIX="$PREFIX"
# make install DESTDIR="$DESTDIR" PREFIX="$PREFIX"
# """
# post = 'install -Dm644 doc/tool.1 "$DESTDIR$PREFIX/share/man/man1/tool.1"'

# [distro-deps]           # extra packages by backend (deb rpm apk pacman xbps gentoo) or flavor
# deb = ["libfoo-dev"]
# rpm = ["foo-devel"]
# alpine = ["foo-dev"]

# [env]
# CFLAGS = "-O2"
`

// cmdBuildOverride creates (if needed) and opens the user's override file
// of a project.
func cmdBuildOverride(a *App) error {
	if len(a.Opts.Pos) != 1 {
		return errors.New("usage: lpm build <github:owner/repo | ./dir | …> --override")
	}
	r, ok := forge.Parse(a.Opts.Pos[0])
	if !ok {
		return fmt.Errorf("%q is not a repository or directory (try github:owner/repo)", a.Opts.Pos[0])
	}
	path := build.UserOverridePath(a.Cfg.Paths.Config, r.Key())
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		body := fmt.Sprintf(overrideTemplate, r.Key(), strings.Join(build.Systems, " "))
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			return err
		}
		ui.Info("created %s", path)
	}
	editor := os.Getenv("VISUAL")
	if editor == "" {
		editor = os.Getenv("EDITOR")
	}
	if editor == "" || !ui.Interactive() {
		fmt.Println(path)
		return nil
	}
	cmd := exec.Command("sh", "-c", editor+` "$1"`, "sh", path)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w", editor, err)
	}
	// check what was written, so a mistake shows now and not at build time
	if _, err := build.LoadOverride(path); err != nil {
		return err
	}
	return nil
}
