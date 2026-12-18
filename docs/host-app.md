# Lyn inside a chi, Gin or Echo app

A Lyn app is an `http.Handler`, so any Go router can serve it. Either Lyn answers every address your router doesn't
have, or Lyn lives in a folder of the site, such as `/shop`.

**Contents:** [Next to your routes](#next-to-your-routes) · [In a folder](#in-a-folder) · [Links](#links) ·
[The router's signed-in user](#the-routers-signed-in-user) · [Commands](#commands) · [Common mistakes](#common-mistakes) ·
[Reference](#reference)

## Next to your routes

**chi**

```go
package main

import (
	"log"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/lynjsx/lyn-go/lyn"
)

func main() {
	app := lyn.FromConfig("lyn.json")
	lyn.RunConsole()

	r := chi.NewRouter()
	r.Get("/api/health", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	r.NotFound(app.ServeHTTP)
	r.MethodNotAllowed(app.ServeHTTP)

	log.Fatal(lyn.HardenServer(&http.Server{Addr: lyn.Addr(), Handler: r}).ListenAndServe())
}
```

**Gin**

```go
package main

import (
	"log"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/lynjsx/lyn-go/lyn"
)

func main() {
	app := lyn.FromConfig("lyn.json")
	lyn.RunConsole()

	r := gin.New()
	r.Use(gin.Logger(), gin.Recovery())
	r.RedirectTrailingSlash = false
	r.GET("/api/health", func(c *gin.Context) { c.String(http.StatusOK, "ok") })
	r.NoRoute(gin.WrapH(app))

	log.Fatal(lyn.HardenServer(&http.Server{Addr: lyn.Addr(), Handler: r}).ListenAndServe())
}
```

**Echo**

```go
package main

import (
	"log"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/lynjsx/lyn-go/lyn"
)

func main() {
	app := lyn.FromConfig("lyn.json")
	lyn.RunConsole()

	e := echo.New()
	e.GET("/api/health", func(c echo.Context) error { return c.String(http.StatusOK, "ok") })
	e.Any("/*", echo.WrapHandler(app))

	log.Fatal(lyn.HardenServer(&http.Server{Addr: lyn.Addr(), Handler: e}).ListenAndServe())
}
```

The router's own routes win; pages, server functions, `public/` files and 404 pages come from Lyn. Nothing in your
`.lyng` files changes.

## In a folder

```go
app := lyn.FromConfig("lyn.json").Mount("/shop")
```

```go
r.Mount("/shop", app) // chi
```

```go
r.Any("/shop", gin.WrapH(app)) // Gin
r.Any("/shop/*path", gin.WrapH(app))
```

```go
e.Any("/shop", echo.WrapHandler(app)) // Echo
e.Any("/shop/*", echo.WrapHandler(app))
```

```go
mux.Handle("/shop", app) // net/http
mux.Handle("/shop/", app)
```

`ui/pages/cart.lyng` is now at `/shop/cart`, and server functions are at `/shop/_lyn/rpc`. Don't use
`http.StripPrefix`: `app` takes the folder off by itself.

The same setting in `lyn.json`:

```json
{ "basePath": "/shop" }
```

## Links

```go
<a href={lyn.URL("/cart")}>Cart</a>                   // /shop/cart
<a href={lyn.PageURL("pages.Cart")}>Cart</a>          // /shop/cart
<a href="/about">About</a>                            // /about: a page of the site around the app
<button onClick={() => lyn.Navigate(lyn.URL("/cart"))}>Go</button>
```

`lyn.URL` adds the folder, on the server and in the browser; a plain path is left as you wrote it. Use it for
`public/` files and `lyn.PageRedirect` too.

```go
//lyn:auth redirect=/login
func Account() lyn.Node {
	return <p>You are at {lyn.PagePath()}</p> // "/account", without the folder
}
```

A `redirect=` gets the folder when the app has a page there, and is left alone when it hasn't (a sign-in page of the
site). Middleware added with `app.Use` sees paths without the folder.

## The router's signed-in user

```go
type userKey struct{}

func init() {
	auth.SetIdentitySource(func(r *http.Request) (*auth.User, bool) {
		u, ok := r.Context().Value(userKey{}).(*auth.User)
		return u, ok && u != nil
	})
}

// Around the router: your own session check, which also runs before Lyn.
func withUser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id := yourSessionUserID(r); id != "" {
			r = r.WithContext(context.WithValue(r.Context(), userKey{}, &auth.User{ID: id}))
		}
		next.ServeHTTP(w, r)
	})
}
```

`//lyn:auth`, gates and `auth.Default.User(r)` now use your router's sign-in. Take the user from something only your
server can write (the request's context), never from a header.

## Commands

```bash
lyn serve          # hot reload, with your router in front
lyn queue:work     # needs the lyn.RunConsole() line
lyn build
```

`lyn serve` starts your `main.go` on the address in `LYN_ADDR`, which `lyn.Addr()` reads. `lyn.RunConsole()` lets
`lyn queue:work`, `lyn migrate` and the others run with your app's settings; call it after you set those up.

## Common mistakes

- **Every Lyn page is 404 in the folder.** The router strips the folder before Lyn sees it (`http.StripPrefix`,
  `r.Route` with a rewritten path). Pass the request on as it came.
- **A link leaves the folder.** Write `lyn.URL("/cart")`, not `"/cart"`.
- **Buttons answer 403.** A proxy in front changes `Host`. Pass the original `Host` on: Lyn refuses server function
  calls whose `Origin` is another site.
- **Live data doesn't arrive.** A compression or timeout middleware of the router holds the stream back. Leave
  `/_lyn/` out of it.

## Reference

| Go | What it does |
|---|---|
| `app.Mount("/shop")` | Serves the app in a folder. One folder per process; `""` is the root. Panics on a path that isn't a plain folder |
| `lyn.URL(path)` | The path with the folder in front. `https://…`, `#top`, `?page=2` and a path that has it already stay as they are |
| `lyn.BasePath()` | The folder, or `""` |
| `lyn.Addr()` | The address to listen on: `LYN_ADDR`, else `127.0.0.1:8080` |
| `lyn.HardenServer(srv)` | Sets the time and size limits that `app.MustRun()` uses |
| `lyn.RunConsole()` | Runs the `lyn` command this process was started for, if any, and exits |
| `"basePath"` in `lyn.json` | The same as `app.Mount` |
