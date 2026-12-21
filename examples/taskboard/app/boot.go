// Package app starts the task board: .env and lyn.json. main.go calls Boot (lyn.json's "bootstrap").
package app

import (
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/db"
)

// Boot loads .env and lyn.json.
func Boot() *lyn.App {
	_ = config.LoadEnv(".env")
	app := lyn.FromConfig("lyn.json")
	db.UseProject(app)
	return app
}
