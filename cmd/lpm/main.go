// Command lpm is a universal Linux package manager.
package main

import (
	"os"

	"github.com/IgorCielniak/lpm/internal/cli"
)

func main() { os.Exit(cli.Main(os.Args[1:])) }
