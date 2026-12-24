// Package app starts Meridian Core Bank: .env, lyn.json, the bank engine, auth, middleware and the streaming
// endpoints. main.go and the tests call Boot (lyn.json's "bootstrap").
package app

import (
	"net/http"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/broadcast"
	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/dev"
	"github.com/lynjsx/lyn-go/src/service"
	"github.com/lynjsx/lyn-go/src/trace"

	"bank/core"
)

// Boot configures the Meridian Core Bank lyn.App and returns both the App
// and the outer HTTP handler (which mounts /_lyn/ws and /_lyn/events directly
// on broadcast.Default to preserve http.Flusher and http.Hijacker — see reports/feedback1.md F1-01).
func Boot(dataDir string) (*lyn.App, http.Handler, error) {
	_ = config.LoadEnv(".env")
	eng, err := core.Bootstrap(dataDir)
	if err != nil {
		return nil, nil, err
	}

	app := lyn.FromConfig("lyn.json")
	db.MigrationsDir = app.MigrationsDir()
	app.Enforcer = auth.Default
	app.Broadcast = broadcast.Default
	service.Default.AttachForwarder(app.Server)

	app.Use(
		trace.Middleware(),
		auth.SecurityHeaders(),
		auth.CORS(auth.CORSOptions{
			AllowOrigins: []string{"*"},
			AllowMethods: []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"},
			AllowHeaders: []string{"Content-Type", "Authorization", "X-Lyn-Rpc", "X-Lyn-Navigate", "traceparent"},
		}),
	)

	studio := dev.NewStudio(".", app)
	studio.Migrator = eng.Migrator()

	// SSE and WebSocket endpoints are mounted on an outer mux so long-lived streams skip the
	// per-request trace span and app middleware. (F1-01 is fixed: lyn.App and trace.Middleware now
	// forward Flush/Hijack/Unwrap, so mounting them through app.Broadcast works too.)
	mux := http.NewServeMux()
	mux.Handle("/_lyn/events", broadcast.Default)
	mux.Handle("/_lyn/ws", broadcast.Default)
	mux.Handle("/", app)
	return app, mux, nil
}
