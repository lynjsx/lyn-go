package main

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/dev"
)

//go:embed public/*
var embeddedPublic embed.FS

// embeddedStaticMiddleware serves embedded public/ assets when running as a
// standalone binary without a sibling public/ directory on disk. In hot dev
// mode it defers to app's disk static handler so CSS edits reload immediately.
func embeddedStaticMiddleware(hot bool) lyn.Middleware {
	sub, err := fs.Sub(embeddedPublic, "public")
	if err != nil {
		return func(next http.Handler) http.Handler { return next }
	}
	fileServer := http.FileServer(http.FS(sub))
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !hot && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
				clean := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
				if clean != "" && clean != "." {
					if info, statErr := fs.Stat(sub, clean); statErr == nil && !info.IsDir() {
						fileServer.ServeHTTP(w, r)
						return
					}
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

func main() {
	_ = config.LoadEnv(".env")

	app := lyn.FromConfig("lyn.json")
	app.Use(embeddedStaticMiddleware(app.Hot))
	if app.Hot {
		dev.NewStudio(".", app)
	}
	app.MustRun()
}
