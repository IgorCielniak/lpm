// Command lpm is a universal Linux package manager.
package main

import (
	"os"

	"github.com/IgorCielniak/lpm/internal/cli"
	// command packages register their commands and hooks with cli
	_ "github.com/IgorCielniak/lpm/internal/cli/hostcmd"
	_ "github.com/IgorCielniak/lpm/internal/cli/kernelcmd"
)

func main() { os.Exit(cli.MainArgv(os.Args)) }
