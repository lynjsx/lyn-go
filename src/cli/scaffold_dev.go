package cli

// devScript is the ./dev file of a new app. It builds the lyn command from the app's own lyn-go
// dependency, so it needs only Go: no installed lyn, no PATH change, and always the matching version.
const devScript = `#!/bin/sh
# Start this app for development:   ./dev
# With options:                     ./dev --port=8090
# Any other lyn command:            ./dev test ./...
set -e
cd "$(dirname "$0")"

if ! command -v go >/dev/null 2>&1; then
	echo "Go is not installed, or not on your PATH. Get it from https://go.dev/dl/ and try again." >&2
	exit 1
fi

# The lyn command, in the version that go.mod asks for. Go rebuilds it only when that changes.
go build -o .lyn-cache/bin/lyn github.com/lynjsx/lyn-go/cmd/lyn

case "${1:-}" in
"" | -*) exec .lyn-cache/bin/lyn serve "$@" ;;
*) exec .lyn-cache/bin/lyn "$@" ;;
esac
`

// devScriptWindows is dev.cmd, the same for Windows.
const devScriptWindows = `@echo off
rem Start this app for development:   dev
rem With options:                     dev --port=8090
rem Any other lyn command:            dev test ./...
setlocal
cd /d "%~dp0"

where go >nul 2>nul
if errorlevel 1 (
	echo Go is not installed, or not on your PATH. Get it from https://go.dev/dl/ and try again. 1>&2
	exit /b 1
)

go build -o .lyn-cache\bin\lyn.exe github.com/lynjsx/lyn-go/cmd/lyn
if errorlevel 1 exit /b 1

set "first=%~1"
if not defined first goto serve
if "%first:~0,1%"=="-" goto serve
.lyn-cache\bin\lyn.exe %*
exit /b %errorlevel%

:serve
.lyn-cache\bin\lyn.exe serve %*
exit /b %errorlevel%
`
