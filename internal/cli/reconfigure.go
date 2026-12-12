package cli

import (
	"fmt"

	"github.com/IgorCielniak/lpm/internal/ui"
)

func init() {
	register(&command{Name: "reconfigure", Lock: true, Args: "<package...>",
		Help: `Run a package's configuration step

For Gentoo packages this is the ebuild's pkg_config (what 'emerge --config' runs),
e.g. setting up the database of dev-db/mariadb. It runs as root in the store's
sandbox with the terminal attached, since it may ask questions.`,
		Run: cmdReconfigure})
}

func cmdReconfigure(a *App) error {
	if len(a.Opts.Pos) == 0 {
		return fmt.Errorf("usage: lpm reconfigure <package...>")
	}
	for _, arg := range a.Opts.Pos {
		pk, err := a.packageTarget(arg)
		if err != nil {
			return err
		}
		ui.Info("configuring %s:%s", pk.st.Src.Name, pk.name)
		ran, code, err := pk.st.RunScript(pk.name, "config")
		if err != nil {
			return fmt.Errorf("%s: %w", pk.name, err)
		}
		if !ran {
			return fmt.Errorf("%s has no configuration step", pk.name)
		}
		if code != 0 {
			return &ExitError{Code: code}
		}
	}
	return nil
}
