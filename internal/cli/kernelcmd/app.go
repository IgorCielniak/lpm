// Package kernelcmd is lpm kernel: checking the running kernel's
// configuration, and building, installing and booting kernel.org releases.
package kernelcmd

import (
	"github.com/IgorCielniak/lpm/internal/cli"
)

// app is the running lpm, with this package's methods.
type app struct{ *cli.App }
