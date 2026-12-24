# `src/ui`

```go
import "github.com/lynjsx/lyn-go/src/ui"
```

This package does two jobs. The **z-index manager** gives names to stacking layers ("dropdown", "modal", "toast", ...), so a menu, a dialog and a notification always overlap in the right order without anyone guessing numbers like `z-index: 99999`. The **UI Kit** copies ready-made `.lyng` components (`DataTable`, `Pagination`, `Modal`, `CrudPanel`, ...) into your project, and lets you package your own components to share between projects.

Use the z-index helpers whenever something floats over the page: menus, overlays (dimmed backdrops), dialogs, toasts, tooltips. Use the UI Kit to start from a working component that you then own and edit. You don't need either for normal page layout.

This page is the API reference with short examples. For how to use each kit component (props, styling, examples), see [ui-kit.md](ui-kit.md). For components, state and props in general, see [components.md](components.md).

**Contents:** [Quick start](#quick-start) · [Use cases](#use-cases) · [Common mistakes](#common-mistakes) · [FAQ](#faq) · [Reference](#reference)

## Quick start

Copy a component from the kit into your app, then use it on a page. From your app folder:

```bash
lyn ui:list            # shows the built-in components
lyn ui:add DataTable   # writes ui/components/data_table.lyng
```

`ui/pages/customers.lyng` (`app` is the module name from your `go.mod`):

```go
package pages

import (
	"github.com/lynjsx/lyn-go/lyn"

	"app/ui/components"
)

func Customers() lyn.Node {
	// Each column's Key picks the matching entry from every row map.
	columns := []components.TableColumn{
		{Key: "name", Label: "Name"},
		{Key: "email", Label: "Email"},
		{Key: "plan", Label: "Plan"},
	}
	// In a real app, load these from your database and convert each row to strings.
	rows := []map[string]string{
		{"name": "Ana Cruz", "email": "ana@example.com", "plan": "Pro"},
		{"name": "Ben Ito", "email": "ben@example.com", "plan": "Free"},
		{"name": "Chloe Ng", "email": "chloe@example.com", "plan": "Team"},
	}

	return (
		<main>
			<h1>Customers</h1>
			<DataTable columns={columns} rows={rows} pageSize={5} />
		</main>
	)
}
```

```bash
lyn serve              # open http://127.0.0.1:8080/customers
```

The table can be searched and paged in the browser. `ui/components/data_table.lyng` is now your file: change it as you like.

## Use cases

### Keep a dropdown and a toast above a sticky header

Use `lyn.ZIndex(layer)` in a `style` attribute. It works on the server and in the browser, so the numbers always match.

`ui/pages/menu.lyng`:

```go
package pages

import "github.com/lynjsx/lyn-go/lyn"

func Menu() lyn.Node {
	open := lyn.State(false)
	toast := lyn.State("")

	return (
		<main>
			<header style={"position:sticky; top:0; background:#fff; z-index:" + lyn.Str(lyn.ZIndex("sticky"))}>
				<div style="position:relative; display:inline-block;">
					<button onClick={() => open = !open}>Account ▾</button>
					<ul hidden={!open} style={"position:absolute; top:100%; left:0; background:#fff; border:1px solid #ddd; z-index:" + lyn.Str(lyn.ZIndex("dropdown"))}>
						<li><a href="/settings">Settings</a></li>
						<li><button onClick={() => { open = false; toast = "Signed out" }}>Sign out</button></li>
					</ul>
				</div>
			</header>
			{toast != "" ? (
				<div role="status" style={"position:fixed; right:16px; bottom:16px; background:#111; color:#fff; padding:8px 12px; z-index:" + lyn.Str(lyn.ZIndex("toast"))}>
					{toast} <button onClick={() => toast = ""}>×</button>
				</div>
			) : nil}
		</main>
	)
}
```

`sticky` is 100, `dropdown` 200 and `toast` 700, so the menu opens over the header and the toast covers both.

### Open a dialog on top of another dialog

Use `lyn.ZIndexNext("modal")` when the dialog opens and `lyn.ZIndexRelease` when it closes. Each call returns a number above every dialog that is still open.

`ui/pages/stack.lyng`:

```go
package pages

import "github.com/lynjsx/lyn-go/lyn"

func Stack() lyn.Node {
	first := lyn.State(0) // 0 means closed
	second := lyn.State(0)

	return (
		<main>
			<button onClick={() => first = lyn.ZIndexNext("modal")}>Open settings</button>

			<div hidden={first == 0} style={"position:fixed; inset:10%; background:#fff; z-index:" + lyn.Str(first)}>
				<h2>Settings</h2>
				<button onClick={() => second = lyn.ZIndexNext("modal")}>Delete account…</button>
				<button onClick={() => {
					lyn.ZIndexRelease("modal", first) // give the number back
					first = 0
				}}>Close</button>
			</div>

			<div hidden={second == 0} style={"position:fixed; inset:25%; background:#fee; z-index:" + lyn.Str(second)}>
				<p>Really delete? (this dialog is above Settings: z-index {second})</p>
				<button onClick={() => {
					lyn.ZIndexRelease("modal", second)
					second = 0
				}}>Cancel</button>
			</div>
		</main>
	)
}
```

Call `ZIndexNext` in handlers, as here, so it runs in the browser. Each browser tab keeps its own stack.

### Add your own layer and use it from CSS

Use `lyn.ZIndexConfigure` when you need a layer the defaults don't have, and `lyn.ZIndexCSSVars` to use the layers from plain CSS.

In `main.go`, before the app starts:

```go
package main

import (
	"log"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/dev"
)

func main() {
	_ = config.LoadEnv(".env")

	// Add a "banner" layer between popover (600) and toast (700).
	// Do this before the app serves pages, so server and browser agree.
	if err := lyn.ZIndexConfigure(map[string]int{"banner": 650}); err != nil {
		log.Fatal(err)
	}

	app := lyn.FromConfig("lyn.json")
	if app.Hot {
		dev.NewStudio(".", app)
	}
	app.MustRun()
}
```

`ui/pages/layout.lyng`:

```go
package pages

import "github.com/lynjsx/lyn-go/lyn"

func Layout(children lyn.Node) lyn.Node {
	// Emits :root{--z-base:0;...;--z-banner:650;...} so plain CSS files can use the same layers.
	lyn.PageHead("<style>" + lyn.ZIndexCSSVars() + "</style>")
	return (
		<div>
			<div class="promo" style="position:sticky; top:0; z-index:var(--z-banner);">Spring sale!</div>
			{children}
		</div>
	)
}
```

Pages whose browser code calls `lyn.ZIndex*` also receive the custom layers, so `lyn.ZIndex("banner")` works in handlers too.

### Update a kit component you already installed

`ui:add` never replaces a file you may have edited. To take the kit's newest version, say so explicitly:

```bash
lyn ui:add Modal            # Error: ui: ui/components/modal.lyng already exists (use --force to overwrite it)
git diff ui/components/     # commit or save your changes first
lyn ui:add Modal --force    # replaces the file with the kit's version
```

### Share one of your components with another project

Use a bundle (`.lyn-ui.json`) to copy a component between projects without copying folders by hand.

```bash
# In the project that has ui/components/panel.lyng:
lyn ui:export ui/components/panel.lyng ../panel.lyn-ui.json

# In the other project:
lyn ui:install ../panel.lyn-ui.json     # writes ui/components/panel.lyng
```

Both commands compile the component first and refuse a file that doesn't compile. Keep `package components` in the file, because `ui:install` writes it to `ui/components/`.

### Install a component from a GitHub registry

There is no CLI command for remote registries; call the Go API, for example from a small tool in `cmd/fetchui/main.go`:

```go
// Command fetchui lists the components in a GitHub registry and installs one.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/lynjsx/lyn-go/src/ui"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// "" means the defaults: repo lynjsx/go-components, branch main.
	items, err := ui.ListRemote(ctx, "", "")
	if err != nil {
		log.Fatal(err)
	}
	for _, it := range items {
		fmt.Printf("%-16s %s\n", it.Name, it.Description)
	}

	if len(os.Args) > 1 {
		// Downloads the file, checks that it compiles, then writes ui/components/<name>.lyng.
		path, err := ui.InstallRemote(ctx, "", "", os.Args[1], ".")
		if err != nil {
			log.Fatal(err) // e.g. "already exists (use --force to overwrite it)"
		}
		fmt.Println("installed", path)
	}
}
```

Run it from your app folder with `go run ./cmd/fetchui DataTable`. Remote code becomes part of your app: read it before you deploy it.

### Let callers leave out some props

Use `//lyn:optional` for props that most callers don't need. ([components.md](components.md) explains props in general.)

`ui/components/panel.lyng`:

```go
package components

import "github.com/lynjsx/lyn-go/lyn"

// Callers may leave out note and count; they get "" and 0.
//
//lyn:optional note, count
func Panel(title string, note string, count int, children lyn.Node) lyn.Node {
	return (
		<section class="panel">
			<h2>{title} {count > 0 ? <span class="badge">{count}</span> : nil}</h2>
			{note != "" ? <p class="muted">{note}</p> : nil}
			{children}
		</section>
	)
}
```

`ui/pages/dashboard.lyng`:

```go
package pages

import (
	"github.com/lynjsx/lyn-go/lyn"

)

func Dashboard() lyn.Node {
	return (
		<main>
			<Panel title="Inbox" count={3}>
				<p>3 unread messages</p>
			</Panel>
			<Panel title="Billing" note="Next invoice on the 1st">
				<p>Plan: Pro</p>
			</Panel>
		</main>
	)
}
```

## Common mistakes

**The page fails with `unknown z-index layer "..."`, or the browser console shows `Unknown z-index layer '...'`.**
Cause: the layer name doesn't exist. The server panics with `unknown z-index layer "..." (known layers: ...)`, and the browser throws. Names are trimmed and lower-cased, so `"Modal "` works but `"modals"` does not.
Fix: use one of the [default layers](#z-index-manager), or add yours with `lyn.ZIndexConfigure` at startup.

**Dialog z-indexes differ from one page view to the next (501, 502, ... 599, then 501 again).**
Cause: `lyn.ZIndexNext` was called in the component body. The body runs on the server, where the stack is shared by every request and is never released. After 99 numbers it begins again.
Fix: call `ZIndexNext` and `ZIndexRelease` only in event handlers, which run in the browser. In the body, use `lyn.ZIndex(layer)`, which only reads.

**After `ZIndexConfigure(..., true)` the kit's `Modal` crashes.**
Cause: `replace = true` removes every layer you didn't pass, including `overlay` and `modal`, which the kit uses.
Fix: leave `replace` off to add layers, or pass every layer you still need.

**`lyn.ZIndex("banner")` works on the server but throws in the browser.**
Cause: the custom layer was configured after pages started rendering, or the page that throws doesn't call any `lyn.ZIndex*` helper in browser code (only those pages receive the custom layers).
Fix: call `lyn.ZIndexConfigure` in `main.go` before `app.MustRun()`; use `var(--z-banner)` from `ZIndexCSSVars` for CSS-only cases.

**`lyn ui:add` fails with "already exists".**
Cause: the component is already in `ui/components/`, maybe with your edits.
Fix: keep your version, or add `--force` after saving your changes (see [above](#update-a-kit-component-you-already-installed)).

**`import "app/ui/components"` fails after `ui:add`.**
Cause: the import path must start with your module name from `go.mod` (`module my-shop` means `"my-shop/ui/components"`).
Fix: use your module name.

## FAQ

**Do I have to use the layer names?**
No. They are numbers in the end, and you can still write `z-index: 10` for things inside one component. Use the layers for anything that floats over other components.

**Is `lyn.ZIndex` the same as `ui.ZIndex`?**
Yes. Every `ui.ZIndex*` function calls the matching `lyn.ZIndex*` function. `.lyng` files usually use `lyn.*`, because they already import it.

**Will `lyn ui:add` update my component when Lyn releases a new version?**
No. The file is yours once it is copied. Re-run `ui:add --force` to take the new version, then re-apply your changes.

**Which components are in the kit?**
Run `lyn ui:list`. Usage for each one is in [ui-kit.md](ui-kit.md).

## Reference

### Z-Index Manager

Semantic z-index stacking (the `ui.ZIndex*` functions are aliases of `lyn.ZIndex*`, mirroring PHP Lyn's `Lyn\Ui\ZIndex`).

Default layers: `base: 0`, `sticky: 100`, `dropdown: 200`, `overlay: 300`, `drawer: 400`, `modal: 500`, `popover: 600`, `toast: 700`, `tooltip: 800`.

```go
func ZIndex(layer string, offset ...int) int
func ZIndexNext(layer ...string) int             // default layer: "modal"
func ZIndexCurrent(layer ...string) int          // default layer: "modal"
func ZIndexRelease(layer string, value int) bool
func ZIndexStack(layer string) []int
func ZIndexLayers() map[string]int
func ZIndexConfigure(layers map[string]int, replace ...bool) error
func ZIndexCSSVars(selector ...string) string    // default selector: ":root"
func ZIndexReset()
```

- `ZIndex(layer, offset)` returns the layer's base value plus the optional offset. `""` means `base`. An unknown layer panics on the server and throws in the browser.
- `ZIndexNext(layer)` returns one more than the highest number still open in that layer (or the base + 1) and records it. `ZIndexRelease(layer, value)` removes it again and reports whether it was there. `ZIndexCurrent` returns the highest open number, or the base when none is open. `ZIndexStack` returns a copy of the open numbers.
- `ZIndex`, `ZIndexNext`, `ZIndexCurrent` and `ZIndexRelease` also compile to browser code. In the browser each tab has its own stacks; on the server the stacks are global to the process, and after 99 open numbers a layer begins again with its first one.
- `ZIndexConfigure(layers)` merges layers into the current set; with `replace = true` it replaces the whole set. Names are trimmed, lower-cased and must match `^[a-z][a-z0-9_-]*$`, otherwise it returns an error. Once layers are configured, pages whose browser code uses a `lyn.ZIndex*` helper receive them.
- `ZIndexCSSVars(selector)` returns one CSS rule such as `:root{--z-base:0;--z-sticky:100;...}`, sorted by value.
- `ZIndexReset()` restores the default layers and clears every stack (useful in tests).

### Shareable UI Kit & Remote Registry

How to use each of the five kit components (DataTable, Pagination, Modal, VirtualList, CrudPanel), with props tables and customization recipes: [ui-kit.md](ui-kit.md).

```go
const BundleSchema = "lyn-ui/v1"
const DefaultRemoteRepo = "lynjsx/go-components"

func Catalog() []CatalogEntry
func Source(name string) (CatalogEntry, string, error)
type InstallOptions struct{ Force bool }

func Add(name, projectDir string, opts ...InstallOptions) (string, error)
func Export(componentPath, outPath string) error
func Install(bundlePath, projectDir string, opts ...InstallOptions) (string, error)
func ListRemote(ctx context.Context, repo, branch string) ([]RemoteItem, error)
func InstallRemote(ctx context.Context, repo, branch, name, projectDir string, opts ...InstallOptions) (string, error)

var HTTPClient = &http.Client{Timeout: 10 * time.Second} // replace in tests to mock GitHub
```

CLI commands: `lyn ui:list`, `lyn ui:add <Name> [dir] [--force]`, `lyn ui:export <file.lyng> <out.lyn-ui.json>`, `lyn ui:install <bundle.lyn-ui.json> [dir] [--force]`. Remote registries have no CLI command; use `ListRemote` / `InstallRemote`.

`Add`, `Install` and `InstallRemote` never overwrite an existing `ui/components/<name>.lyng` (it may
hold local edits): they fail with "already exists (use --force to overwrite it)" unless
`InstallOptions{Force: true}` is passed.

- **File names:** the component name becomes a snake_case file name: `DataTable` → `ui/components/data_table.lyng`.
- **Compile check:** `Add`, `Export`, `Install` and `InstallRemote` compile the source first and refuse it on errors, so a broken file never reaches `ui/components/`.
- **Bundles:** `Export` writes `{"schema":"lyn-ui/v1","name":...,"version":"1.0.0","source":...}`; the name is the file name without `.lyng`. `Install` refuses other schemas and empty sources.
- **Remote:** `repo` (default `lynjsx/go-components`) and `branch` (default `main`) are checked against safe patterns. The registry is `https://raw.githubusercontent.com/<repo>/<branch>/registry.json` with an `items` list; each item's `file` must be a relative path inside the repository. Downloads are limited to 2 MiB.

### Component notes (v1.1.0)

Full usage for each component is in [ui-kit.md](ui-kit.md).

- **DataTable** — the per-page selector offers 10, 25, 50 *and* the `pageSize` you pass, so
  `<DataTable pageSize={5} ...>` shows "5 / page" instead of a blank select.
- **Modal** — accepts children: `<Modal triggerLabel="Edit" title="Edit item"><form>...</form></Modal>`.
  `bodyText` is optional (`//lyn:optional bodyText`). The dialog is rendered once on the server and
  shown with `hidden`/`display`, so interactive children keep the handlers of the component that
  passed them.

### Optional props: `//lyn:optional`

A component can declare props that callers may omit; omitted ones get Go's zero value on the server
and the same zero value in the browser:

```go
//lyn:optional note, count
func Panel(title string, note string, count int, children lyn.Node) lyn.Node { ... }
```

Optional props must have predeclared or `lyn.*` types (or slices/maps of them), so the zero value can
be written at any call site. `children lyn.Node` and `lyn.Handler` props are always optional.
