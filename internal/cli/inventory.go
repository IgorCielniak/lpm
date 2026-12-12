package cli

import (
	"fmt"

	"github.com/IgorCielniak/lpm/internal/ui"
)

func init() {
	Register(&Command{Name: "inventory", Dry: ReadOnly, Args: "[-v]",
		Help: "Everything installed on this host, and what of it lpm manages\n\n" +
			"Each part of the system (the command packages register theirs: /opt, /usr, kernels …) lists\n" +
			"what lpm manages and what it does not yet, with how to bring that under lpm. -v lists every\n" +
			"package. Exits 1 when something is not managed.",
		Run: cmdInventory})
}

func cmdInventory(a *App) error {
	managed, unmanaged := 0, 0
	for _, s := range inventorySections {
		fmt.Printf("\n%s\n", ui.Bold(s.Name))
		m, u, err := s.Run(a)
		if err != nil {
			fmt.Printf("  %v\n", err)
			continue
		}
		managed, unmanaged = managed+m, unmanaged+u
	}
	fmt.Printf("\n%s managed by lpm: %d; not yet: %d\n", ui.Bold("total"), managed, unmanaged)
	if unmanaged > 0 {
		return &ExitError{Code: 1}
	}
	return nil
}
