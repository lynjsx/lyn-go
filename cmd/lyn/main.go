package main

import (
	"os"

	"github.com/lyn-framework/lyn-go/src/cli"
)

var osExit = os.Exit

func main() {
	osExit(cli.Run(os.Args[1:], os.Stdout, os.Stderr))
}
