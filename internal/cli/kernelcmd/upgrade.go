package kernelcmd

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/IgorCielniak/lpm/internal/kernel"
	"github.com/IgorCielniak/lpm/internal/ui"
)

type kernelUpgrade struct {
	from kernel.Record
	to   kernel.Release
}

// kernelUpgrades pairs lpm's newest kernel of each local version with the
// release it would move to.
func (k *kernelCtx) kernelUpgrades(rels []kernel.Release, st *kernel.State, only []string) []kernelUpgrade {
	var out []kernelUpgrade
	for _, r := range st.Newest() {
		if len(only) > 0 && !slices.Contains(only, r.Release) && !slices.Contains(only, r.LocalVersion) {
			continue
		}
		if t, ok := kernel.UpgradeTarget(rels, r.Version, cmp.Or(r.Track, k.s.Track)); ok {
			out = append(out, kernelUpgrade{r, t})
		}
	}
	return out
}

func (k *kernelCtx) cmdUpgrade(only []string) error {
	st, err := k.loadState()
	if err != nil {
		return err
	}
	if len(st.Kernels) == 0 {
		ui.Info("no kernels installed by lpm kernel yet (lpm kernel install builds one; --config RELEASE starts from an installed kernel's configuration)")
		return nil
	}
	rels, err := k.releases()
	if err != nil {
		return err
	}
	ups := k.kernelUpgrades(rels, st, only)
	if len(ups) == 0 {
		ui.Info("lpm's kernels are up to date")
		return nil
	}
	for _, u := range ups {
		r, t := u.from, u.to
		ui.Info("%s: %s → %s", r.Release, r.Version, t.Version)
		base := filepath.Join(k.p.Boot, "config-"+r.Release)
		if !fileExists(base) {
			base = r.ConfigSource
		}
		if c := k.a.Opts.Value("config"); c != "" {
			base = c
		}
		lv := r.LocalVersion
		llvm := map[bool]string{true: "yes", false: "no"}[r.LLVM]
		req := installReq{spec: t.Version, config: base, fragments: r.Fragments, local: &lv, llvm: llvm, makeArgs: r.MakeArgs, track: r.Track}
		if err := k.install(req); err != nil {
			return fmt.Errorf("%s: %w", r.Release, err)
		}
	}
	return nil
}

// reportKernelUpdates is lpm upgrade's note about newer releases for lpm's
// kernels (nothing is built).
func (a app) reportKernelUpdates() {
	k, err := a.kernelCtx()
	if err != nil {
		return
	}
	st, err := k.loadState()
	if err != nil || len(st.Kernels) == 0 {
		return
	}
	rels, err := k.releases()
	if err != nil {
		a.Env.Logf("kernel releases: %v", err)
		return
	}
	for _, u := range k.kernelUpgrades(rels, st, nil) {
		r, t := u.from, u.to
		ui.Info("kernel %s: %s available (sudo lpm kernel upgrade)", r.Release, t.Version)
	}
}
