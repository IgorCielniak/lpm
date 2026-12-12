package cli

import ()

import ()

// buildSourceName returns the store used for source builds: the configured
// one, else Fedora (exact pkg-config dependency metadata, recent
// toolchains), else Alpine, else the highest-priority usable source.
func (a *App) buildSourceName() string {
	if b := a.Cfg.Settings.BuildSource; b != "" {
		return b
	}
	for _, n := range []string{"fedora", "alpine", "arch", "archarm", "debian", "void"} {
		if s := a.Cfg.Source(n); s != nil && s.Enabled && s.Installable(a.Cfg.Paths.Termux) {
			return n
		}
	}
	for _, s := range a.Cfg.EnabledSources() {
		if s.Installable(a.Cfg.Paths.Termux) {
			return s.Name
		}
	}
	return ""
}
