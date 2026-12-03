package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/IgorCielniak/getod/internal/config"
	"github.com/IgorCielniak/getod/internal/runtime"
	"github.com/IgorCielniak/getod/internal/store"
	"github.com/IgorCielniak/getod/internal/ui"
	"github.com/IgorCielniak/getod/internal/version"
)

// ensureProot installs proot from Alpine into a private tools store and
// writes a wrapper at data/tools/proot that runs it through musl's loader,
// so hosts without bubblewrap still get an isolating runtime.
func (a *App) ensureProot() error {
	wrapper := filepath.Join(a.Cfg.Paths.Data, "tools", "proot")
	if _, err := os.Stat(wrapper); err == nil {
		return nil
	}
	alpine := a.Cfg.Source("alpine")
	if alpine == nil || alpine.ArchName() == "" {
		return fmt.Errorf("the alpine source is needed to fetch proot")
	}
	ix, err := a.Index("alpine")
	if err != nil {
		if err := a.syncSources([]*config.Source{alpine}); err != nil {
			return err
		}
		if ix, err = a.Index("alpine"); err != nil {
			return err
		}
	}
	tools := *alpine
	tools.Name = "getod-tools"
	st, err := store.Open(a.Env, &tools)
	if err != nil {
		return err
	}
	plan, err := st.PlanInstall(ix, []version.Constraint{{Name: "proot"}}, false)
	if err != nil {
		return err
	}
	ui.Info("Installing proot from Alpine (%d packages)", len(plan.Install))
	if err := st.Apply(a.Ctx, plan, store.ApplyOpts{NoScripts: true, Parallel: a.Cfg.Settings.Parallel, Progress: !ui.Quiet}); err != nil {
		return err
	}
	bin, err := runtime.Which(st.Root, "proot")
	if err != nil {
		return err
	}
	interp, err := runtime.ElfInterp(bin)
	if err != nil || interp == "" {
		return fmt.Errorf("unexpected proot binary: %v", err)
	}
	ld := filepath.Join(st.Root, strings.TrimPrefix(interp, "/"))
	libs := strings.Join(runtime.LibDirs(st.Root), ":")
	script := fmt.Sprintf("#!/bin/sh\n# proot from Alpine, installed by getod\nexport PROOT_TMP_DIR=\"${TMPDIR:-/tmp}\"\nexec %s --library-path %s %s \"$@\"\n",
		shq(ld), shq(libs), shq(bin))
	if err := os.MkdirAll(filepath.Dir(wrapper), 0o755); err != nil {
		return err
	}
	return os.WriteFile(wrapper, []byte(script), 0o755)
}

func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
