package main

import (
	"net/http"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/dev"
	"github.com/lynjsx/lyn-go/src/live"

	"lyn-go-app/users"
)

func main() {
	_ = config.LoadEnv(".env")
	auth.Default.Provider = users.Default
	if _, err := users.Default.Create("ada@example.com", "Ada <script>alert(1)</script>", "correct-horse"); err != nil {
		panic(err)
	}
	app := lyn.FromConfig("lyn.json")
	app.Enforcer = auth.Default
	app.Use(auth.SecurityHeaders())
	app.Live = live.Default
	live.Channel("votes", func(r *http.Request, _ map[string]string) bool { return true }, false)
	live.Channel("room:{id}", func(r *http.Request, p map[string]string) bool { return p["id"] != "secret" }, false)
	if app.Hot {
		dev.NewStudio(".", app)
	}
	app.MustRun()
}
