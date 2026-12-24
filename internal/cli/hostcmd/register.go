package hostcmd

import (
	"strings"

	"github.com/IgorCielniak/lpm/internal/cli"
	"github.com/IgorCielniak/lpm/internal/forge"
)

// The hooks this package adds to lpm's general commands (cli/extend.go).
func init() {
	// recipe:NAME and gentoo:CAT/PN build specs, for store builds on any
	// distribution and for /opt builds here
	cli.RegisterSourceHost("recipe", cli.SourceHost{
		Describe: func(c *cli.App, r *forge.Ref) (string, error) {
			rec, err := app{c}.loadRecipe(r)
			if err != nil {
				return "", err
			}
			return strings.TrimSpace(strings.SplitN(rec.Notes, "\n", 2)[0]), nil
		},
		Fetch: func(c *cli.App, r *forge.Ref, work, srcDir string) error {
			return app{c}.recipeSources(r, work, srcDir)
		},
		Prebuilt: func(c *cli.App, r *forge.Ref) (*cli.Prebuilt, error) {
			return app{c}.recipePrebuilt(r)
		},
	})
	cli.RegisterSourceHost("gentoo", cli.SourceHost{
		Describe: func(c *cli.App, r *forge.Ref) (string, error) {
			_, p, _, err := app{c}.gentooResolve(r)
			if err != nil {
				return "", err
			}
			return p.Desc, nil
		},
		Fetch: func(c *cli.App, r *forge.Ref, work, srcDir string) error {
			return app{c}.gentooSources(r, work, srcDir)
		},
	})
	// lpm build --native on Linux From Scratch: into /opt
	cli.RegisterNativeBuilder(func(c *cli.App, r *forge.Ref, info *forge.Repo, rel *forge.Release) (bool, error) {
		if !c.Native().LFS {
			return false, nil
		}
		return true, app{c}.buildOnLFS(r, info, rel)
	})
	// /opt packages in lpm remove, hold and upgrade NAME (opt:NAME, and bare
	// names on Linux From Scratch)
	cli.RegisterHostPackages(cli.HostPackages{
		Prefix: "opt",
		Lookup: func(c *cli.App, spec string) (string, bool) { return app{c}.optPackage(spec) },
		Remove: func(c *cli.App, names []string) error { return app{c}.removeOpt(names) },
		BuildRef: func(c *cli.App, name string) string {
			for _, b := range optBuilds(c.OptLayout()) {
				if b.Name == name {
					return b.Ref
				}
			}
			return ""
		},
	})
}
