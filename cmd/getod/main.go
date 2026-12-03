// Command getod is a universal Linux package manager.
package main

import (
	"os"

	"github.com/IgorCielniak/getod/internal/cli"
)

func main() { os.Exit(cli.MainArgv(os.Args)) }
