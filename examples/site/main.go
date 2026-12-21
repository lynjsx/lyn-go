package main

import (
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/dev"

	"site/app"
)

func main() {
	a := app.Boot()
	if a.Hot {
		dev.NewStudio(".", a)
		dev.MustNewAdmin(".", a, dev.AdminOptions{
			Title:            "Tea Shop Admin",
			Ability:          "admin.access",
			AllowLoopbackDev: lyn.BoolPtr(true),
			StudioURL:        "/_lyn/studio",
		})
	}
	a.MustRun()
}
