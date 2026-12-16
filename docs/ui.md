# `src/ui`

```go
import "github.com/lyn-framework/lyn-go/src/ui"
```

Semantic Z-Index stacking manager (aliases of `lyn.ZIndex*`, mirroring `Lyn\Ui\ZIndex`) plus the shareable UI Component Kit (`DataTable`, `Pagination`, `Modal`, `CrudPanel`) and `.lyn-ui.json` bundle / GitHub registry installer.

## Z-Index Manager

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

## Shareable UI Kit & Remote Registry

```go
const BundleSchema = "lyn-ui/v1"
const DefaultRemoteRepo = "lyn-framework/components"

func Catalog() []CatalogEntry
func Source(name string) (CatalogEntry, string, error)
type InstallOptions struct{ Force bool }

func Add(name, projectDir string, opts ...InstallOptions) (string, error)
func Export(componentPath, outPath string) error
func Install(bundlePath, projectDir string, opts ...InstallOptions) (string, error)
func ListRemote(ctx context.Context, repo, branch string) ([]RemoteItem, error)
func InstallRemote(ctx context.Context, repo, branch, name, projectDir string, opts ...InstallOptions) (string, error)
```

CLI commands: `lyn ui:list`, `lyn ui:add <Name> [dir] [--force]`, `lyn ui:export <file.lyng> <out.lyn-ui.json>`, `lyn ui:install <bundle.lyn-ui.json> [dir] [--force]`.

`Add`, `Install` and `InstallRemote` never overwrite an existing `ui/components/<name>.lyng` (it may
hold local edits): they fail with "already exists (use --force to overwrite it)" unless
`InstallOptions{Force: true}` is passed.

### Component notes (v1.1.0)

- **DataTable** — the per-page selector offers 10, 25, 50 *and* the `pageSize` you pass, so
  `<DataTable pageSize={5} ...>` shows "5 / page" instead of a blank select.
- **Modal** — accepts children: `<Modal triggerLabel="Edit" title="Edit item"><form>...</form></Modal>`.
  `bodyText` is optional (`//lyn:optional bodyText`). The dialog is rendered once on the server and
  shown with `hidden`/`display`, so interactive children keep the handlers of the component that
  passed them.

## Optional props: `//lyn:optional`

A component can declare props that callers may omit; omitted ones get Go's zero value on the server
and the same zero value in the browser:

```go
//lyn:optional note, count
func Panel(title string, note string, count int, children lyn.Node) lyn.Node { ... }
```

Optional props must have predeclared or `lyn.*` types (or slices/maps of them), so the zero value can
be written at any call site. `children lyn.Node` and `lyn.Handler` props are always optional.
