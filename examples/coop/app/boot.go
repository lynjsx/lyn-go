// Package app starts BayaniCoop: .env, lyn.json, the seed data and the accounts Studio can impersonate.
// main.go calls Boot (lyn.json's "bootstrap").
package app

import (
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/db"

	"coop/data"
)

// Boot loads .env and lyn.json, the cooperative's data and its members as the auth provider.
func Boot() *lyn.App {
	_ = config.LoadEnv(".env")
	// Ensure BayaniCoop seed data is ready on boot
	_ = data.LoadSummary()
	// Wire auth provider so Lyn Studio Impersonation lists all BayaniCoop members
	auth.Default.Provider = data.NewAuthProvider()

	app := lyn.FromConfig("lyn.json")
	db.UseProject(app)
	return app
}
