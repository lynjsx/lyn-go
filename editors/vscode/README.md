# Lyn-Go for VS Code

First-class editor support for **Lyn-Go (`.lyng`)** components (Go + JSX).

## Features

- **Crisp `.lyng` File Icons** — custom light and dark Go+Lyn SVG language icons (`icons/lyng-light.svg`, `icons/lyng-dark.svg`).
- **Go + JSX + `//lyn:*` Syntax Highlighting** — full TextMate grammar for Go code, JSX fragments/components/HTML tags, event attributes, embedded `{...}` expressions, all `lyn.*` hooks (`Call`, `CallMethod`, `CallLazy`, `CallBody`, `CallHeaders`, `CallCredentials`, `Live`, `LiveChannel`, `WithShallow`, `WithTitle`, `PagePath`, `UploadedFile`, `UploadedFileFromContext`, `ZIndex*`), and `//lyn:route` / `//lyn:service` / `//lyn:auth` / `//lyn:ratelimit` / `//lyn:middleware` directives.
- **Live Unsaved-Buffer Diagnostics** — runs `lyn tool check` as you type and highlights JSX, reactivity, prop, and route errors with exact `line:col` ranges and one-click *"Did you mean ...?"* quick fixes.
- **Optional `lyn lsp` (LSP 3.17 stdio) Mode** — set `"lyn.lsp.enable": true` in VS Code settings to connect directly to the built-in `lyn lsp` language server over stdio (default `false` uses built-in CLI tool mode).
- **Go to Definition (`F12`) & Hover** — jump straight to `<Component>` tags and Go functions across files, with Go signatures, route patterns, and Server RPC indicators.
- **Smart Autocomplete & Snippets** — completions for `lyn.*` hooks, `//lyn:` directives (including `//lyn:service`), project `<Component>` tags, and typed component props, plus snippets (`lcomp`, `lscomp`, `lpage`, `llayout`, `lstate`, `lctx`, `lcall`, `llive`, `llivech`, `lservice`, `lupload`, `lshallow`, `llocal`, `lmap`, `lfilter`, `lmodal`, `lroute`, `lapi`, `lauth`, `lserver`).
- **Auto-Closing JSX Tags** — typing `>` automatically inserts the matching closing tag (skipping void HTML elements).
- **One-Click Commands** — `Lyn-Go: Compile & Preview Go + JS`, `Lyn-Go: Start Dev Server`, `Lyn-Go: Build Single Binary`, `Lyn-Go: Check Project`, `Lyn-Go: List Routes & RPCs`, and `Lyn-Go: Open Lyn Studio`.

## Local Install in VS Code

Install the packaged `.vsix` directly:

```bash
code --install-extension editors/vscode/lyn-go-vscode-0.2.0.vsix --force
```

Reload VS Code (`Developer: Reload Window`) and open any `.lyng` file.
