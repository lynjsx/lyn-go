package dev

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lynjsx/lyn-go/internal/mask"
	"github.com/lynjsx/lyn-go/internal/source"
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/ui"
)

// The demo of a remote component is somebody else's code. Studio writes a tiny app (the component, its demo and a
// page that shows the demo) in a temporary folder and has other processes translate, build and run it: nothing of it
// runs in the app or in `lyn serve`. Its code may only use what computes, no files, connections or programs
// (demo_rules.go). The demo gets none of the app's environment (.env's secrets are in there), its own temporary
// folder, limits on time, memory and output, and the system keeps it from files, connections and programs, or it isn't
// run. It renders its page once, whose HTML Studio keeps. It still runs as the developer's user, and this is not a
// container: only Studio's own page may ask for a demo (the frame guard), and
// that asks the developer first for a repository that isn't the default one. The page is shown in a sandboxed frame,
// as an origin of its own.

const (
	demoBuildTimeout = 3 * time.Minute  // the first build compiles lyn-go
	demoRunTimeout   = 10 * time.Second // the page renders once
	demoMaxOutput    = 4 << 20
	demoMaxError     = 2000
)

// demoMu lets one demo build at a time.
var demoMu sync.Mutex

// goEnvNames are the environment variables the go command reads: where it keeps things and how it reaches the
// module proxy. No remote code runs during the build; without cgo, no C compiler reads its #cgo lines either.
var goEnvNames = strings.Fields(`PATH HOME USER LOGNAME TMPDIR TMP TEMP LANG LC_ALL
	GOPATH GOROOT GOBIN GOCACHE GOMODCACHE GOTMPDIR GOENV GOFLAGS GOTOOLCHAIN GOPROXY GOPRIVATE GONOPROXY GONOSUMDB
	GOSUMDB GOINSECURE GOVCS GOAUTH GOEXPERIMENT GOTELEMETRY GOARM GOARM64 GOAMD64
	XDG_CACHE_HOME XDG_CONFIG_HOME SSH_AUTH_SOCK SSL_CERT_FILE SSL_CERT_DIR NETRC
	HTTP_PROXY HTTPS_PROXY ALL_PROXY NO_PROXY http_proxy https_proxy all_proxy no_proxy
	SYSTEMROOT SYSTEMDRIVE WINDIR COMSPEC PATHEXT USERPROFILE USERNAME HOMEDRIVE HOMEPATH APPDATA LOCALAPPDATA
	PROGRAMDATA PROGRAMFILES`)

// demoEnvNames are the ones the demo itself gets, next to a temporary folder of its own.
var demoEnvNames = strings.Fields("LANG LC_ALL TZ SYSTEMROOT WINDIR")

// pickEnv is this process's environment reduced to names, with extra added.
func pickEnv(names []string, extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if slices.Contains(names, name) || (runtime.GOOS == "windows" && slices.Contains(names, strings.ToUpper(name))) {
			env = append(env, kv)
		}
	}
	return append(env, extra...)
}

// cappedBuffer keeps the first max bytes written to it. With strict, writing more is an error, which closes the
// pipe of the command that writes them.
type cappedBuffer struct {
	kept   bytes.Buffer // not embedded: its ReadFrom would take everything
	max    int
	strict bool
	over   bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	room := b.max - b.kept.Len()
	b.kept.Write(p[:min(room, len(p))])
	if len(p) > room {
		if b.over = true; b.strict {
			return room, io.ErrShortWrite
		}
	}
	return len(p), nil
}

// runDemoStep runs one command of a demo in dir and returns its output. It ends within timeout, and then nothing
// that the command started is left (on Unix: nothing in its process group).
func runDemoStep(ctx context.Context, timeout time.Duration, dir string, env []string, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stdout, stderr := &cappedBuffer{max: demoMaxOutput, strict: true}, &cappedBuffer{max: demoMaxError}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	// PWD: the go command matches the overlay's paths with the folder's name as it is written here
	cmd.Env = append(env, "PWD="+dir)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.WaitDelay = 2 * time.Second // for what it left behind holding its output open
	ownProcessGroup(cmd)
	err := cmd.Run()
	killProcessGroup(cmd)
	switch {
	case stdout.over:
		return "", fmt.Errorf("its page is larger than %d MB", demoMaxOutput>>20)
	case ctx.Err() != nil:
		return "", fmt.Errorf("it took longer than %s", timeout)
	case err != nil:
		return "", fmt.Errorf("%w\n%s", err, strings.TrimSpace(stderr.kept.String()))
	}
	return stdout.kept.String(), nil
}

// demoCSP makes the demo's page an origin of its own that may run scripts and nothing else, wherever it is opened:
// it can't read Studio, the app's pages, cookies or storage, nor call them as the developer.
const demoCSP = "sandbox allow-scripts; frame-ancestors 'self'; form-action 'none'; base-uri 'none'"

func (s *Studio) apiUiRemoteDemo(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Frame-Options", "SAMEORIGIN") // also what went wrong shows in the frame
	h.Set("Content-Security-Policy", demoCSP)
	text := func(status int, msg string) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, msg)
	}
	q := r.URL.Query()
	file, demo := strings.TrimSpace(q.Get("file")), strings.TrimSpace(q.Get("demo"))
	if file == "" || demo == "" {
		text(http.StatusBadRequest, "Both file and demo parameters are required")
		return
	}
	repo, branch := remoteCoords(q.Get)
	page, err := s.renderRemoteDemo(r.Context(), repo, branch, file, demo)
	if err != nil {
		text(http.StatusInternalServerError, mask.Secrets(err.Error()))
		return
	}
	h.Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, page)
}

func (s *Studio) renderRemoteDemo(ctx context.Context, repo, branch, file, demo string) (string, error) {
	if err := demoSandbox(demoOS, runtime.GOARCH, macSandbox); err != nil {
		return "", err
	}
	comp, err := ui.PreviewRemote(ctx, file, repo, branch)
	if err != nil {
		return "", err
	}
	// the demo at the same commit as the component
	dem, err := ui.PreviewRemote(ctx, demo, repo, comp.Commit)
	if err != nil {
		return "", err
	}
	if comp.Kind == "markdown" || dem.Kind == "markdown" {
		return "", errors.New("a demo needs a component and a .lyng demo")
	}
	gomod, err := s.demoGoMod()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{lyn.Version, gomod, repo, comp.Commit, file, demo, comp.Source, dem.Source}, "\x00")))
	demos := filepath.Join(s.cacheDir(), "studio-demos")
	cached := filepath.Join(demos, hex.EncodeToString(sum[:8])+".html")
	demoMu.Lock()
	defer demoMu.Unlock()
	if b, err := os.ReadFile(cached); err == nil {
		return string(b), nil
	}
	dir, err := os.MkdirTemp("", "lyn-studio-demo-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return "", err
	}
	files := map[string]string{
		"go.mod":   gomod,
		"lyn.json": `{"sources": {"ui": ""}, "pages": "ui/pages", "components": "ui/components", "navigation": "mpa"}` + "\n",
		"main.go": `package main

import (
	"fmt"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"

	"lynstudiodemo/limits"
)

var runtimeTag = regexp.MustCompile("<script( data-lyn-runtime[^>]*) src=\"([^\"]+)\"></script>")

func main() {
	get := func(url string) string {
		rec := httptest.NewRecorder()
		limits.App.ServeHTTP(rec, httptest.NewRequest("GET", url, nil))
		if rec.Code != 200 {
			fmt.Fprintf(os.Stderr, "the demo's %s answers %d: %s", url, rec.Code, rec.Body)
			os.Exit(1)
		}
		return rec.Body.String()
	}
	// With the runtime in it, the page needs nothing from the app it is shown next to
	page := runtimeTag.ReplaceAllStringFunc(get("/"), func(tag string) string {
		m := runtimeTag.FindStringSubmatch(tag)
		js := get(strings.ReplaceAll(m[2], "&amp;", "&"))
		return "<script" + m[1] + ">" + strings.ReplaceAll(js, "</script", "<\\/script") + "</script>"
	})
	_, _ = limits.Page.WriteString(page)
}
`,
		"ui/components/component.lyng": withPackage(comp.Source, "components"),
		"ui/components/demo.lyng":      withPackage(dem.Source, "components"),
		"ui/pages/index.lyng": `package pages

import "github.com/lynjsx/lyn-go/lyn"

func Index() lyn.Node {
	lyn.PageTitle("` + strings.NewReplacer(`"`, "", `\`, "").Replace(componentName(file)) + ` Demo")
	return (<Demo />)
}
`,
	}
	if err := addDemoLimits(files); err != nil {
		return "", err
	}
	if sumFile, err := os.ReadFile(filepath.Join(s.moduleRoot(), "go.sum")); err == nil {
		files["go.sum"] = string(sumFile)
	}
	for rel, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			return "", err
		}
	}
	tmp := filepath.Join(dir, "tmp")
	if err := os.Mkdir(tmp, 0o755); err != nil {
		return "", err
	}
	ctx = context.WithoutCancel(ctx) // a demo that took a minute to build is worth keeping
	bin := filepath.Join(dir, "lyn-studio-demo")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	// `lyn build`, from the lyn-go version that the project uses. GOWORK=off: the demo is a module of its own, which a
	// go.work above the project doesn't list
	if _, err := runDemoStep(ctx, demoBuildTimeout, dir, pickEnv(goEnvNames, "GOWORK=off", "CGO_ENABLED=0"),
		"go", "run", "github.com/lynjsx/lyn-go/cmd/lyn", "build", ".", "--out", bin); err != nil {
		return "", fmt.Errorf("the demo doesn't build: %w", err)
	}
	if err := checkDemo(dir, filepath.Join(dir, "ui", "components")); err != nil {
		return "", fmt.Errorf("the demo wasn't run: %w", err)
	}
	command := demoCommand(runtime.GOOS, macSandbox, dir, bin)
	out, err := runDemoStep(ctx, demoRunTimeout, dir, pickEnv(demoEnvNames, "APP_ENV=local", "LYN_STUDIO=0", "HOME="+dir, "TMPDIR="+tmp, "TMP="+tmp, "TEMP="+tmp),
		command[0], command[1:]...)
	if err != nil {
		return "", fmt.Errorf("the demo didn't run: %w", err)
	}
	page := strings.Replace(out, "<body>", `<body style="margin:0;padding:16px;background:#f8fafc;font-family:ui-sans-serif,system-ui,sans-serif">`, 1)
	if os.MkdirAll(demos, 0o755) == nil { // (a read-only project shows the demo too, built again each time)
		_ = os.WriteFile(cached, []byte(page), 0o644)
	}
	return page, nil
}

func componentName(file string) string {
	base := filepath.Base(file)
	base = source.Trim(strings.TrimSuffix(base, ".lyn-ui.json"))
	return base
}

var rePackageClause = regexp.MustCompile(`(?m)^package\s+[A-Za-z_][A-Za-z0-9_]*`)

func withPackage(src, pkg string) string {
	if rePackageClause.MatchString(src) {
		return rePackageClause.ReplaceAllLiteralString(src, "package "+pkg)
	}
	return "package " + pkg + "\n\n" + src
}

// moduleRoot is the folder of the project's go.mod (at or above RootDir).
func (s *Studio) moduleRoot() string {
	abs, err := filepath.Abs(s.RootDir)
	if err != nil {
		return s.RootDir
	}
	for cur := abs; ; cur = filepath.Dir(cur) {
		if fileExists(filepath.Join(cur, "go.mod")) {
			return cur
		}
		if filepath.Dir(cur) == cur {
			return abs
		}
	}
}

// demoGoMod is the project's go.mod for the demo app: another module name, and local replace paths made
// absolute so they still point at the same folders.
func (s *Studio) demoGoMod() (string, error) {
	root := s.moduleRoot()
	b, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return "", errors.New("the project has no go.mod: a demo is built with the project's lyn-go version")
	}
	var out []string
	inReplace := false
	for _, line := range strings.Split(string(b), "\n") {
		t := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(t, "module "):
			line = "module lynstudiodemo"
		case t == "replace (":
			inReplace = true
		case inReplace && t == ")":
			inReplace = false
		case strings.HasPrefix(t, "replace ") || (inReplace && !strings.HasPrefix(t, "//")):
			if left, target, ok := strings.Cut(line, "=>"); ok {
				if path, rest := firstModWord(target); path == "." || path == ".." || strings.HasPrefix(path, "./") || strings.HasPrefix(path, "../") {
					line = left + "=> " + modWord(filepath.Join(root, filepath.FromSlash(path))) + rest
				}
			}
		}
		out = append(out, line)
	}
	if !strings.Contains(string(b), "github.com/lynjsx/lyn-go") {
		return "", errors.New("the project's go.mod doesn't require github.com/lynjsx/lyn-go")
	}
	return strings.Join(out, "\n"), nil
}

// firstModWord is the first word of the end of a go.mod line, without its quotes, and what follows it.
func firstModWord(s string) (word, rest string) {
	s = strings.TrimLeft(s, " \t")
	if q, err := strconv.QuotedPrefix(s); err == nil {
		word, _ = strconv.Unquote(q)
		return word, s[len(q):]
	}
	if i := strings.IndexAny(s, " \t\r"); i >= 0 {
		return s[:i], s[i:]
	}
	return s, ""
}

// modWord writes a path in go.mod: quoted when it has a character that would end the word.
func modWord(path string) string {
	if strings.ContainsAny(path, " \"'`,()[]{}") || strings.Contains(path, "//") {
		return strconv.Quote(path)
	}
	return path
}
