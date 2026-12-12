package cli

import (
	"fmt"
	"sort"
)

func init() {
	register(&command{name: "__dry", dry: readOnly,
		help: "internal: what -n/--dry-run means for each command (tests check every command against it)",
		run: func(a *App) error {
			for _, c := range commands {
				switch {
				case c.dryFor != nil:
					fmt.Printf("%s\t*\tdepends on options\n", c.name)
				default:
					fmt.Printf("%s\t*\t%s\n", c.name, c.dry)
				}
				subs := make([]string, 0, len(c.drySub))
				for s := range c.drySub {
					subs = append(subs, s)
				}
				sort.Strings(subs)
				for _, s := range subs {
					fmt.Printf("%s\t%s\t%s\n", c.name, s, c.drySub[s])
				}
			}
			return nil
		}})
}
