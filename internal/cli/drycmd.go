package cli

import (
	"fmt"
	"sort"
)

func init() {
	register(&command{Name: "__dry", Dry: readOnly,
		Help: "internal: what -n/--dry-run means for each command (tests check every command against it)",
		Run: func(a *App) error {
			for _, c := range commands {
				switch {
				case c.DryFor != nil:
					fmt.Printf("%s\t*\tdepends on options\n", c.Name)
				default:
					fmt.Printf("%s\t*\t%s\n", c.Name, c.Dry)
				}
				subs := make([]string, 0, len(c.DrySub))
				for s := range c.DrySub {
					subs = append(subs, s)
				}
				sort.Strings(subs)
				for _, s := range subs {
					fmt.Printf("%s\t%s\t%s\n", c.Name, s, c.DrySub[s])
				}
			}
			return nil
		}})
}
