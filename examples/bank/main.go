package main

import (
	"log"
	"net/http"
	"os"

	"github.com/lynjsx/lyn-go/lyn"

	"bank/app"
	"bank/core"
)

// BuildApp is app.Boot: the App and the outer HTTP handler (see app/boot.go).
func BuildApp(dataDir string) (*lyn.App, http.Handler, error) { return app.Boot(dataDir) }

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
	srv := lyn.HardenServer(&http.Server{Addr: addr, Handler: handler})
	if err := srv.ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}
