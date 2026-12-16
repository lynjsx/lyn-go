package main

import (
	"github.com/lyn-framework/lyn-go/src/config"
	"github.com/lyn-framework/lyn-go/src/dev"
	"github.com/lyn-framework/lyn-go/lyn"
)

func main() {
	_ = config.LoadEnv(".env")
	app := lyn.FromConfig("lyn.json")
	if app.Hot {
		dev.NewStudio(".", app)
	}
	app.MustRun()
}
