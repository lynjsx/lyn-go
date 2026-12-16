package main

import (
	"log"
	"net/http"
	"os"
	"time"

	"github.com/lyn-framework/lyn-go/lyn"
	"github.com/lyn-framework/lyn-go/src/auth"
	"github.com/lyn-framework/lyn-go/src/broadcast"
	"github.com/lyn-framework/lyn-go/src/config"
	"github.com/lyn-framework/lyn-go/src/dev"
	"github.com/lyn-framework/lyn-go/src/service"
	"github.com/lyn-framework/lyn-go/src/trace"

	"bank/core"
)

// BuildApp configures the Meridian Core Bank lyn.App and returns both the App
// and the outer HTTP handler (which mounts /_lyn/ws and /_lyn/events directly
// on broadcast.Default to preserve http.Flusher and http.Hijacker — see reports/feedback1.md F1-01).
func BuildApp(dataDir string) (*lyn.App, http.Handler, error) {
	_ = config.LoadEnv(".env")
	eng, err := core.Bootstrap(dataDir)
	if err != nil {
		return nil, nil, err
	}

	app := lyn.FromConfig("lyn.json")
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

func main() {
	_, handler, err := BuildApp("")
	if err != nil {
		log.Fatalf("Meridian Core Bank bootstrap failed: %v", err)
	}
	defer core.Shutdown()

	addr := os.Getenv("LYN_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}
	log.Printf("Meridian Core Bank listening on http://%s", addr)
	srv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	if err := srv.ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}
