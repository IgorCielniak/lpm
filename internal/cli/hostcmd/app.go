// Package hostcmd manages a host that has no distribution package manager
// (Linux From Scratch): software built from lpm's recipes, Gentoo's and the
// BLFS book's sources into /opt (lpm opt, lpm recipes, lpm blfs, lpm gentoo,
// lpm build --native). It also provides the recipe: and gentoo: build specs,
// which lpm's store builds use on any distribution.
package hostcmd

import (
	"github.com/IgorCielniak/lpm/internal/cli"
)

// app is the running lpm, with this package's methods.
type app struct{ *cli.App }

// state of this lpm run (one run per process)
var (
	// brokenByInstall: /opt packages whose programs lost a library they need,
	// as found after the last lpm build --native install (lpm upgrade rebuilds them)
	brokenByInstall []string
	// verifiedHow: how the sources of the current lpm build --native were
	// checked (written to its BUILD-INFO)
	verifiedHow string
)
