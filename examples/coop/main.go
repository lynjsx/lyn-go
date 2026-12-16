package main

import (
	"github.com/lyn-framework/lyn-go/lyn"
	"github.com/lyn-framework/lyn-go/src/auth"
	"github.com/lyn-framework/lyn-go/src/config"
	"github.com/lyn-framework/lyn-go/src/dev"

	"coop/data"
)

func main() {
	_ = config.LoadEnv(".env")
	// Ensure BayaniCoop seed data is ready on boot
	_ = data.LoadSummary()
	// Wire auth provider so Lyn Studio Impersonation lists all BayaniCoop members
	auth.Default.Provider = data.NewAuthProvider()

	app := lyn.FromConfig("lyn.json")
	if app.Hot {
		dev.NewStudio(".", app)
	}
	app.MustRun()
}
