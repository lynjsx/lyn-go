# Editor support: the language server (`lyn lsp`, `src/lsp`)

```go
import "github.com/lynjsx/lyn-go/src/lsp"
```

A language server is a program your editor starts in the background. The editor sends it the text of the file you are editing, and it answers with errors to underline, completions to suggest, and the place where a name is defined. `lyn lsp` is the language server for `.lyng` files: it shows Lyn errors while you type, completes `lyn.*` functions, components and props, shows signatures on hover, and jumps to definitions across files. Set it up once in Neovim, Helix, Zed or any editor that supports the Language Server Protocol (LSP); VS Code users can install the Lyn extension instead.

**Words used on this page**

- **LSP (Language Server Protocol)**: the common language editors and language servers use to talk to each other, so one server works in many editors. `lyn lsp` speaks LSP 3.17.
- **stdio**: standard input and output. The editor starts `lyn lsp` and talks to it through its input and output, with no network port.
- **Diagnostics**: the errors and warnings an editor underlines in red or yellow.
- **Completion**: the list of suggestions that pops up while you type.
- **Hover**: the small box that appears when you rest the mouse on a name.
- **Go to Definition**: jump from a name to the line where it is declared.
- **Document symbols (outline)**: the list of functions and components in the current file.
- **Root marker**: a file that tells the editor where a project starts. For Lyn, `lyn.json` or `go.mod`.
- **gopls**: the official Go language server. It handles your `.go` files; `lyn lsp` handles `.lyng` files.

## Quick start: set up your editor in 2 minutes

**Step 1. Put `lyn` on your PATH.** The editor starts `lyn lsp` by name, so your shell must find `lyn`. In the `lyn-go` repository:

```bash
go build -o ./bin/lyn ./cmd/lyn
cp ./bin/lyn /usr/local/bin/lyn     # or any folder on your PATH
which lyn                           # prints the path if it worked
```

**Step 2. Check that the server answers.** This sends one `initialize` message by hand (`Content-Length` is the byte length of the JSON that follows):

```bash
printf 'Content-Length: 58\r\n\r\n{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}' | lyn lsp
```

```text
Content-Length: 323

{"id":1,"jsonrpc":"2.0","result":{"capabilities":{"completionProvider":{"triggerCharacters":["\u003c",":","."," "]},"definitionProvider":true,"documentSymbolProvider":true,"hoverProvider":true,"textDocumentSync":{"change":1,"openClose":true,"save":{"includeText":true}}},"serverInfo":{"name":"lyn-lsp","version":"0.10.0"}}}
```

If you see `"name":"lyn-lsp"`, the server works. The `version` is the Lyn-Go release; `lyn version` prints the same number. The command ends by itself because its input ends.

**Step 3. Tell your editor about it.** Pick your editor:

- **VS Code** (and Cursor, Windsurf, VSCodium): install the Lyn extension from [lynjsx/lyn-editors](https://github.com/lynjsx/lyn-editors); see [VS Code](#vs-code). It works without more setup.
- **Neovim 0.11+**: add the [Neovim snippet](#neovim-vimlspconfig-neovim-011) to your `init.lua`.
- **Helix**: add the [Helix snippet](#helix-confighelixlanguagestoml) to `~/.config/helix/languages.toml`.
- **Zed**: see the [Zed snippet](#zed-configzedsettingsjson) and its note.
- **Another editor**: configure a language server with the command `lyn lsp`, transport stdio, file extension `.lyng`, and root markers `lyn.json` and `go.mod`.

**Step 4. Try it.** Open a `.lyng` file inside your project (a folder with `lyn.json` or `go.mod` above it). Type `lyn.` and you get a list of Lyn functions such as `State`, `Context` and `Live`. Change a closing tag like `</h1>` to `</h2>`: the line is underlined with `mismatched closing tag </h2>; expected </h1>`.

## What it does

| Feature | How you trigger it | What you get |
|---|---|---|
| Diagnostics | Open, edit or save a `.lyng` file | Lyn compile errors for the unsaved text: JSX syntax, unknown or missing props, route problems. Then Go's own errors: names that are not declared, wrong types, unused variables. Cleared when you close the file. |
| Completion after `lyn.` | Type `lyn.` | Lyn functions (`State`, `Context`, `Call`, `Live`, `Navigate`, `PageTitle`, `Map`, ...) with signatures and short docs. |
| Completion after `<` | Type `<` | Your project's components (from every `.lyng` file) and HTML tags. |
| Completion inside a tag | Type a space after `<Hello` | The component's props first (`name`), then common attributes (`class`, `href`, ...) and events (`onClick`, `onInput`, ...). |
| Completion elsewhere | Type a name | `lyn`, your components and functions, and Go functions that also run in the browser. |
| Hover | Rest the mouse on a name | The Go signature, whether it is a component, server function or endpoint, its `//lyn:` directives, and `file:line`. |
| Go to Definition | Your editor's "Go to Definition" on a tag or function call | Jumps to the declaration, also in other `.lyng` files. |
| Document symbols | Your editor's outline or "symbols" view | Components, server functions and routed pages or endpoints in the current file. |

It does not offer rename, find references, formatting or quick fixes, and it does not complete `//lyn:` directives.

## Use cases

### 1. See an error while you type

Use this to catch mistakes before you save or run anything. Say `ui/pages/hello.lyng` has a typo in a closing tag:

```go
//lyn:route /hello/{name}
func Hello(name string) lyn.Node {
	lyn.PageTitle("Hello " + name)
	return <h1>{Greeting(name)}</h2>
}
```

As soon as the change reaches the server, the editor underlines `</h2>` with the message `mismatched closing tag </h2>; expected </h1>`. Errors in how you use another file's component show up too. Writing `<Hello nme="x" />` gives two errors:

```text
<Hello> has no prop "nme".
<Hello> is missing required prop "name".
```

When the file has no Lyn error, the server also asks Go. It type-checks the Go that Lyn generates for the file's package (with go/types, the checker the Go compiler uses) and underlines Go's errors on the `.lyng` lines they come from, in Go's words:

```go
func Hello(name string) lyn.Node {
	comment = "high"          // undefined: comment  (no `comment :=` before it)
	n := strings.Count(name)  // not enough arguments in call to strings.Count
	return <h1>{nosuchvar}</h1>  // undefined: nosuchvar
}
```

Event handlers run in the browser, so Go never compiles them; the server still checks the names they use. `onClick={() => { comment = "high" }}` with no `comment` in the component or the package gives `undefined: comment` on that line.

How it works and what it needs:

- Your project's own packages are checked from source: the open file as you have typed it, the other files as they are saved. The standard library, the `lyn` package and other modules come from Go's build cache through `go list -export`. So the `go` command must be on the editor's PATH and `go.mod` must require `github.com/lynjsx/lyn-go`. Without them the server reports Lyn errors only and writes one line to its log (stderr), for example `lyn lsp: Go check skipped for /home/me/app: ...`.
- The check runs in the background: Lyn's errors appear at once, Go's about 0.1 to 0.3 seconds after you stop typing (the first check in a project can take longer while Go builds its cache).
- Errors in code that Lyn generates, and Go errors in other files, are not shown on the page.

### 2. Autocomplete a component and its props

Use this when you use a component from another file and don't remember its props. With this `Hello` page in your project:

```go
//lyn:route /hello/{name}
func Hello(name string) lyn.Node { ... }
```

in another `.lyng` file type `<` and pick `Hello` from the list (your components come first, then HTML tags). Type a space after `<Hello`: the first suggestion is `name`, the prop, and choosing it inserts `name={}`. Event names such as `onClick` insert `onClick={() => {  }}`.

### 3. Jump to a definition and read its signature

Use this to find out what a function takes and where it lives. Rest the mouse on `Greeting` in `return <h1>{Greeting(name)}</h1>`. The hover box shows:

````text
```go
func Greeting(name string) string
```

**Server RPC** · `ui/pages/hello.lyng:6`
````

Run "Go to Definition" on the same word and the editor jumps to line 6 of `ui/pages/hello.lyng`. On a component tag such as `<Hello />` it jumps to the component.

The hover labels every plain function "Server RPC", even one that no button calls. Run `lyn list` to see which functions really are RPC endpoints.

### 4. Make gopls understand code from `.lyng` files

Use this when your `.go` files (tests, `main.go`) call functions from `.lyng` files and the editor underlines them with `undefined: Greeting`. gopls does not know about Lyn's generated code unless you hand it the overlay. Without it, `gopls check` on a test that calls `Greeting` says:

```text
ui/pages/use_test.go:5:34-42: undefined: Greeting
```

Pass the overlay through the `GOFLAGS` environment variable, with an absolute path. The simplest way: run `lyn compile .` once, then start your editor from a terminal like this:

```bash
lyn compile .
export GOFLAGS="-overlay=$PWD/.lyn-cache/overlay.json"
nvim .        # or: code .
```

With that variable set, `gopls` reports no error. In VS Code you can set the same thing in the workspace's `.vscode/settings.json` instead (replace the path with yours):

```json
{
  "gopls": {
    "build.env": { "GOFLAGS": "-overlay=/home/me/app/.lyn-cache/overlay.json" }
  }
}
```

`lyn serve`, `lyn test` and `lyn compile .` keep the overlay up to date. If gopls still shows `undefined` after you add a new `.lyng` file, run `lyn compile .` and restart gopls. Only set this variable for this one project: in another project the path is wrong.

### 5. Get the same errors in CI

Use this to stop a pull request that breaks a `.lyng` file. The language server and `lyn check` use the same compiler. In GitHub Actions, the `github` format turns each error into an annotation on the changed line:

```bash
lyn check --format=github
```

```text
::error file=ui/pages/hello.lyng,line=16,col=29::mismatched closing tag </h2>; expected </h1>
```

`lyn check` exits with status 1 when it finds a problem, which fails the CI step. With no problems, `--format=github` prints nothing. Use `--format=json` for scripts and `--format=text` (the default) for people.

### 6. Use the analyzer from your own Go tool

Use this if you write a custom tool, such as a pre-commit hook, that needs exactly the diagnostics the editor shows. The `lsp.Analyzer` type works without the stdio protocol:

```go
package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/lynjsx/lyn-go/src/lsp"
)

// lint prints the Lyn diagnostics of one .lyng file, the same ones your editor shows.
func main() {
	// The analyzer finds the project (lyn.json or go.mod) from the file's absolute path.
	path, err := filepath.Abs(os.Args[1])
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	src, err := os.ReadFile(path)
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	a := lsp.NewAnalyzer()
	diags := a.Diagnostics(lsp.PathToURI(path), string(src))
	for _, d := range diags {
		// LSP lines and characters start at 0; add 1 for editor-style numbers.
		fmt.Printf("%s:%d:%d: %s\n", path, d.Range.Start.Line+1, d.Range.Start.Character+1, d.Message)
	}
	if len(diags) > 0 {
		os.Exit(1)
	}
}
```

```bash
go build -o lint . && ./lint ui/pages/hello.lyng
```

```text
/home/me/app/ui/pages/hello.lyng:16:29: mismatched closing tag </h2>; expected </h1>
```

Pass the file's absolute path: with a relative path the analyzer may not find the project, and then it misses errors that involve other files.

## Common mistakes

**The editor cannot start the server.**
- Symptom: the editor logs "command not found", "spawn lyn ENOENT" or "server exited", and nothing is underlined.
- Cause: the editor does not find `lyn`. Editors started from the Dock or a desktop menu (common on macOS) do not read your shell's PATH settings.
- Fix: use the full path in the editor config, such as `cmd = { '/usr/local/bin/lyn', 'lsp' }` in Neovim, `command = "/usr/local/bin/lyn"` in Helix, or `"lyn.go.binPath"` in VS Code.

**The server never starts for `.lyng` files.**
- Cause: the editor does not know that `.lyng` is a file type, so it never starts the server.
- Fix: add the file type mapping from the snippets below (`vim.filetype.add` in Neovim, `file-types = ["lyng"]` in Helix).

**Go type errors are not underlined.**
- Cause: on purpose: the server runs the Lyn compiler, not the Go type checker.
- Fix: run `lyn test`, keep `lyn serve` running, or run `lyn compile . && go vet -overlay=.lyn-cache/overlay.json ./...`.

**A misspelled component name is not underlined.**
- Symptom: `<Helo />` (instead of `<Hello />`) shows no error in the editor or in `lyn check`.
- Cause: the Lyn checks do not report unknown component names today; Go reports them when it builds (`undefined: Helo`).
- Fix: use completion after `<` to pick component names, and watch the `lyn serve` output.

**Components from other files are missing from completion.**
- Cause: the file is not inside a project, so the server checks it alone. It looks upward from the file for `lyn.json` or `go.mod`.
- Fix: open the file from inside your project and make sure `lyn.json` sits in the project root.

**Expecting `//lyn:` completions.**
- Symptom: typing `//lyn:` suggests nothing useful.
- Cause: the language server does not complete directives.
- Fix: in VS Code use the snippets `lroute`, `lapi`, `lauth` and `lservice`. Elsewhere, see the directive list in [USERGUIDE.md](../USERGUIDE.md).

**`undefined` errors in `.go` files that use `.lyng` code.**
- Cause: these come from gopls, not from `lyn lsp`; gopls does not see the generated code.
- Fix: see [use case 4](#4-make-gopls-understand-code-from-lyng-files).

## FAQ

**Do I need `lyn lsp` if I use the VS Code extension?**
The extension starts it for you, for the errors as you type. Hover, Go to Definition and completion across packages also work without it (`"lyn.lsp.enable": false`).

**Does the server change or save my files?**
No. It only reads the text the editor sends (including unsaved changes) and the other `.lyng` files of the project on disk.

**Does it need Node.js or a network connection?**
No. It is part of the `lyn` binary and talks to the editor through stdio.

**Why does the hover say "Server RPC" for a helper function?**
The hover labels every function that does not return `lyn.Node` as "Server RPC", and every function with `//lyn:route` as "Endpoint". Only functions that a browser event handler calls really become RPC endpoints; `lyn list` shows them.

**Is it safe if a file is broken or huge?**
Yes. Each message is handled on its own, so an internal error answers that one request and the server keeps running. See [Robustness](#robustness).

## Reference

### Starting the server

```bash
lyn lsp
```

The server communicates over `stdin`/`stdout` with JSON-RPC 2.0 messages and `Content-Length` framing (reporting `serverInfo: { "name": "lyn-lsp", "version": "0.10.0" }`, the Lyn-Go release, which `lyn version` also prints). It exits cleanly on `shutdown` + `exit` (exit code `0`) or EOF; `exit` without `shutdown` exits with code `1`. Unknown requests get a `-32601 Method not found` error; unknown notifications are ignored.

### Robustness

Message bodies are capped at `lsp.MaxContentLength` (64 MiB; larger frames are skipped and answered with `Request too large`). Every message is handled under its own `recover()` (a handler panic answers `-32603 Internal error` and the server keeps running), and compiler panics on malformed buffers are reported as an `internal compiler error` diagnostic.

### Capabilities (LSP 3.17)

- **Document Sync (`textDocumentSync`)**: `openClose: true`, full-text `didChange` (`change: 1`), and `didSave` (`includeText: true`).
- **Live Diagnostics (`textDocument/publishDiagnostics`)**: runs the Lyn-Go project compiler against unsaved editor buffers on `didOpen`, `didChange` and `didSave`, clearing diagnostics on `didClose`. Diagnostics have `source: "lyn"` and severity error. Go type errors are not included.
- **Context-Aware Completions (`textDocument/completion`)**, trigger characters `"<"`, `":"`, `"."`, `" "`:
  - after `lyn.`: `lyn.*` builtins (`State`, `Context`, `Live`, `LiveChannel`, `Call`, `CallMethod`, `CallLazy`, `CallBody`, `CallHeaders`, `CallCredentials`, `Navigate`, `WithShallow`, `WithReplace`, `WithReload`, `WithTitle`, `PageTitle`, `PageHead`, `PagePath`, `PageRedirect`, `PageStatus`, `PageContext`, `PageCookie`, `Query`, `QueryInt`, `QueryBool`, `ZIndex*`, `Map`, `MapIndexed`, `Filter`, `If`, `SumBy`, `FormatNumber`, `UploadedFile`, `UploadedFileFromContext`, `NewRpcError`) with snippets;
  - after `<`: project `<Component />` tags across `.lyng` files, then HTML tags;
  - inside a tag: the component's typed props, then JSX attributes and events (`onClick`, `onInput`, `onChange`, `onSubmit`, ...);
  - elsewhere: `lyn`, project components and functions, and browser-compiled Go stdlib helpers; in a file with `import . "github.com/lynjsx/lyn-go/lyn"` also lyn's builtins by their bare names.
  - `//lyn:` directives are not completed (VS Code has snippets for them).
- **Rich Markdown Hover (`textDocument/hover`)**: typed Go signatures, kind (Component, Server RPC, Endpoint, Lyn Builtin), `//lyn:*` directives, `lyn.*` builtin docs (bare names too in a file that imports lyn with a dot), and file:line declarations.
- **Cross-File Go to Definition (`textDocument/definition`)**: jump from `<Component />` tags and function calls directly to their declarations in other `.lyng` files.
- **Document Outline (`textDocument/documentSymbol`)**: components, server functions, and `//lyn:route` pages and endpoints (with the route as detail) in the editor symbol tree.

### Go package API (`src/lsp`)

```go
const Version = lyn.Version // the Lyn-Go release, e.g. "0.10.0"
var MaxContentLength = 64 << 20

func NewServer(analyzer ...*Analyzer) *Server
func (s *Server) Serve(in io.Reader, out io.Writer) int
func (s *Server) HandleMessage(msg map[string]any) []map[string]any
func ReadMessage(r *bufio.Reader) (map[string]any, error)
func WriteMessage(w io.Writer, msg any) error

func NewAnalyzer() *Analyzer
func (a *Analyzer) Diagnostics(uri, text string) []Diagnostic
func (a *Analyzer) Complete(uri, text string, line, character int) []CompletionItem
func (a *Analyzer) Hover(uri, text string, line, character int) *Hover
func (a *Analyzer) Definition(uri, text string, line, character int) *Location
func (a *Analyzer) DocumentSymbols(uri, text string) []DocumentSymbol

func URIToPath(uri string) string
func PathToURI(path string) string
func FindProjectRoot(filePath string) string // nearest folder upward with lyn.json or go.mod
```

Lines and characters in `Position` start at 0, as in the LSP specification.

### Editor configuration

#### Neovim (`vim.lsp.config`, Neovim 0.11+)

Register the `.lyng` filetype and attach `lyn lsp`:

```lua
vim.filetype.add({
  extension = {
    lyng = 'lyng',
  },
})

vim.lsp.config('lyn', {
  cmd = { 'lyn', 'lsp' },
  filetypes = { 'lyng' },
  root_markers = { 'lyn.json', 'go.mod' },
})
vim.lsp.enable('lyn')
```

#### Zed (`~/.config/zed/settings.json`)

Note: we have not tested this setup, and there is no Lyn extension for Zed yet. Zed usually adds new languages and language servers through extensions, so these settings alone may not start `lyn lsp`.

```json
{
  "file_types": {
    "Lyn-Go": ["lyng"]
  },
  "lsp": {
    "lyn-lsp": {
      "binary": {
        "path": "lyn",
        "arguments": ["lsp"]
      }
    }
  },
  "languages": {
    "Lyn-Go": {
      "language_servers": ["lyn-lsp"]
    }
  }
}
```

#### Helix (`~/.config/helix/languages.toml`)

```toml
[language-server.lyn-lsp]
command = "lyn"
args = ["lsp"]

[[language]]
name = "lyng"
scope = "source.lyng"
file-types = ["lyng"]
roots = ["lyn.json", "go.mod"]
comment-token = "//"
language-servers = ["lyn-lsp"]
```

#### VS Code

Download the `.vsix` of the latest `vscode-v…` release of [lynjsx/lyn-editors](https://github.com/lynjsx/lyn-editors/releases?q=vscode-v&expanded=true) and run "Extensions: Install from VSIX" (or `code --install-extension lyn-vscode-<version>.vsix`).

It adds `.lyng` syntax highlighting, light and dark file icons, snippets (`lcomp`, `lpage`, `llayout`, `lstate`, `lroute`, `lapi`, `lauth`, `lservice`, `lcall`, `llive`, `lupload`, ...), auto-closing JSX tags, hover and go to definition across packages, and Lyn's commands (compile and preview, start the dev server, check the project, list routes, open Lyn Studio). It starts `lyn lsp` for `.lyng` files; to turn that off, add to `.vscode/settings.json` or User Settings:

```json
{
  "lyn.lsp.enable": false
}
```

Settings of the extension:

| Setting | Default | Meaning |
|---|---|---|
| `lyn.go.binPath` | `""` | Path to the `lyn` binary. Empty: look for `bin/lyn` in the file's folders and the workspace, then a `lyn-go` checkout (`go run ./cmd/lyn`), then `lyn` on PATH. |
| `lyn.lsp.enable` | `true` | Start `lyn lsp` for `.lyng` files. |
| `lyn.diagnostics.enable` | `true` | Live diagnostics. |
| `lyn.autoCloseTags` | `true` | Insert the closing JSX tag when you type `>`. |
| `lyn.serve.host` | `"127.0.0.1"` | Host for "Start Dev Server". |
| `lyn.serve.port` | `8080` | Port for "Start Dev Server" and "Open Lyn Studio". |

#### `lyn tool` (for editor plugins without a language server client)

`lyn tool <mode> <file.lyng> [name]` reads the file's current text from stdin (or from disk if stdin is empty) and prints one JSON object:

- `lyn tool check <file>`: diagnostics plus the project's components and server functions.
- `lyn tool lookup <file> <name>`: where a component or function is declared, for Go to Definition and hover.
- `lyn tool symbols <file>`: all project components (with typed props) and functions, for completion.

```bash
lyn tool check ui/pages/hello.lyng < ui/pages/hello.lyng
```

```text
{"components":["app/ui/pages.Account",...,"app/ui/pages.Hello",...],"diagnostics":null,"ok":true,"projectRoot":"/home/me/app","serverFunctions":["app/ui/pages.AddTodo"]}
```
