package kernelcmd

import (
	"fmt"

	"github.com/IgorCielniak/lpm/internal/cli"
	"github.com/IgorCielniak/lpm/internal/ui"
)

func init() {
	cli.RegisterInventory(cli.InventorySection{Name: "kernels (lpm kernel)", Order: 20, Run: func(c *cli.App) (int, int, error) {
		k, err := app{c}.kernelCtx()
		if err != nil {
			return 0, 0, err
		}
		inv, _, _, err := k.inventory()
		if err != nil {
			return 0, 0, err
		}
		var mine, others []string
		for _, i := range inv {
			if i.Managed {
				mine = append(mine, i.Release)
			} else if i.Image {
				others = append(others, i.Release)
			}
		}
		fmt.Printf("  %s %d installed by lpm %v\n", ui.Mark(true), len(mine), mine)
		if len(others) > 0 {
			fmt.Printf("  %s %d others in /boot %v (lpm kernel remove --entries REL retires one; lpm kernel install builds a successor)\n", ui.Mark(false), len(others), others)
		}
		return len(mine), len(others), nil
	}})
}
