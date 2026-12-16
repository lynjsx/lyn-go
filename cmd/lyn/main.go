package main

import (
	"os"

	"github.com/lynjsx/lyn-go/src/cli"
)

var osExit = os.Exit

func main() {
	osExit(cli.Run(os.Args[1:], os.Stdout, os.Stderr))
}
