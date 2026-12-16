# `src/lsp` — Language Server (`lyn lsp`)

```go
import "github.com/lyn-framework/lyn-go/src/lsp"
```

Zero-dependency **LSP 3.17** Language Server over JSON-RPC 2.0 stdio (`Content-Length` framing) providing full `.lyng` IDE intelligence in **Neovim, Zed, Helix, VS Code**, and any other LSP-capable editor — with no Node.js runtime required.

Robustness: message bodies are capped at `lsp.MaxContentLength` (64 MiB; larger frames are skipped and answered with `Request too large`), every message is handled under its own `recover()` (a handler panic answers `-32603 Internal error` and the server keeps running), and compiler panics on malformed buffers are reported as an `internal compiler error` diagnostic.

## Starting the Server

```bash
lyn lsp
```

The server communicates over `stdin`/`stdout` (reporting `serverInfo: { "name": "lyn-lsp", "version": "0.8.0" }`) and exits cleanly on `shutdown` + `exit` (exit code `0`) or EOF.

## Capabilities (LSP 3.17)

- **Document Sync (`textDocumentSync`)**: `openClose: true`, full-text `didChange` (`change: 1`), and `didSave` (`includeText: true`).
- **Live Diagnostics (`textDocument/publishDiagnostics`)**: runs the Lyn-Go project compiler against unsaved editor buffers on `didOpen`, `didChange`, and `didSave`, clearing diagnostics on `didClose`.
- **Context-Aware Completions (`textDocument/completion`)** — trigger characters `"<"`, `":"`, `"."`, `" "`:
  - `lyn.*` builtins (`State`, `Context`, `Call`, `CallMethod`, `CallLazy`, `CallBody`, `CallHeaders`, `CallCredentials`, `Live`, `LiveChannel`, `Navigate`, `WithShallow`, `WithTitle`, `PageTitle`, `PageHead`, `PagePath`, `UploadedFile`, `ZIndex*`, etc.)
  - `//lyn:` directives (`route`, `service`, `auth`, `ratelimit`, `middleware`)
  - Project `<Component />` tags and typed component props across `.lyng` files
  - HTML tags, JSX attributes/events (`onClick`, `onInput`, `onChange`, `onSubmit`, ...), and browser-compiled Go stdlib helpers
- **Rich Markdown Hover (`textDocument/hover`)**: typed Go signatures, `//lyn:*` directive badges, `lyn.*` builtin docs, and file:line declarations.
- **Cross-File Go to Definition (`textDocument/definition`)**: jump from `<Component />` tags and function calls directly to their declarations in other `.lyng` files.
- **Document Outline (`textDocument/documentSymbol`)**: components, server functions, and `//lyn:route` endpoints in the editor symbol tree.

## Go Package API (`src/lsp`)

```go
const Version = "0.8.0"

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
func FindProjectRoot(filePath string) string
```

## Editor Configuration

### Neovim (`vim.lsp.config` — Neovim 0.11+)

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

### Zed (`~/.config/zed/settings.json`)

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

### Helix (`~/.config/helix/languages.toml`)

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

### VS Code

Install the packaged `lyn-go-vscode-0.2.0.vsix` extension (`editors/vscode/`):

```bash
code --install-extension editors/vscode/lyn-go-vscode-0.2.0.vsix --force
```

By default the VS Code extension runs in built-in CLI tool mode (`lyn tool check|lookup|symbols`). To switch VS Code to the stdio `lyn lsp` server instead, add to `.vscode/settings.json` or User Settings:

```json
{
  "lyn.lsp.enable": true
}
```
