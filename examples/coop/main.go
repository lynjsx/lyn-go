package main

import (
	"github.com/lynjsx/lyn-go/src/dev"

	"coop/app"
)

func main() {
	a := app.Boot()
	if a.Hot {
		dev.NewStudio(".", a)
	}
	a.MustRun()
}
