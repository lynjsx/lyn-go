package dev

import (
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
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/scaffold"
	"github.com/lynjsx/lyn-go/src/ui"
)

// Studio's UI & Generator tab: the built-in UI kit, the Online Explorer (components on GitHub), the CRUD
// generator and component bundles.

// componentsTarget is the folder components are installed into (lyn.json's "components") and its package.
func (s *Studio) componentsTarget() (dir, pkg string) {
	if s.App != nil && s.App.BaseDir != "" {
		dir = s.App.ComponentsDir()
	} else {
		dir = ui.ComponentsDir(s.RootDir)
	}
	return dir, ui.PackageOf(dir)
}

func (s *Studio) cacheDir() string {
	cfg, _ := lyn.ReadProjectConfig(filepath.Join(s.RootDir, "lyn.json"))
	c := cfg.Cache
	if c == "" {
		c = ".lyn-cache"
	}
	if filepath.IsAbs(c) {
		return c
	}
	return filepath.Join(s.RootDir, c)
}

func (s *Studio) apiUiCatalog(ctx context.Context) (any, error) {
	dir, pkg := s.componentsTarget()
	catalog := []map[string]any{}
	for _, e := range ui.Catalog() {
		catalog = append(catalog, map[string]any{
			"name": e.Name, "version": e.Version, "category": e.Category, "description": e.Description,
			"tags": e.Tags, "installed": fileExists(filepath.Join(dir, ui.ComponentFile(e.Name))),
		})
	}
	tables := []string{}
	if conn := s.activeDB(); conn != nil {
		if names, err := conn.Tables(ctx); err == nil {
			for _, t := range names {
				if !strings.HasPrefix(t, "_lyn_") {
					tables = append(tables, t)
				}
			}
		}
	}
	files := []string{}
	if res, _ := s.project(); res != nil {
		for _, u := range res.Units {
			files = append(files, s.relPath(u.File))
		}
	}
	sort.Strings(files)
	return map[string]any{
		"catalog": catalog, "componentsDir": s.relPath(dir), "componentsNamespace": pkg, "tables": tables, "files": files,
	}, nil
}

func remoteCoords(get func(string) string) (repo, branch string) {
	return defaultCoords(get("repo"), get("branch"))
}

func defaultCoords(repo, branch string) (string, string) {
	repo, branch = strings.TrimSpace(repo), strings.TrimSpace(branch)
	if repo == "" {
		repo = ui.DefaultRemoteRepo
	}
	if branch == "" {
		branch = "main"
	}
	return repo, branch
}

func (s *Studio) apiUiRemote(r *http.Request) (any, error) {
	q := r.URL.Query()
	repo, branch := remoteCoords(q.Get)
	list, err := ui.ListRemoteRegistry(r.Context(), repo, branch, s.cacheDir(), q.Get("refresh") == "1")
	if err != nil {
		return nil, errStatus(http.StatusBadGateway, err.Error())
	}
	dir, pkg := s.componentsTarget()
	for i := range list.Items {
		list.Items[i].Installed = fileExists(filepath.Join(dir, ui.ComponentFile(list.Items[i].Name)))
	}
	return map[string]any{
		"repo": list.Repo, "branch": list.Branch, "commit": list.Commit, "source": list.Source, "empty": list.Empty,
		"cached": list.Cached, "categories": list.Categories, "tags": list.Tags, "items": list.Items,
		"componentsDir": s.relPath(dir), "componentsNamespace": pkg,
	}, nil
}

func (s *Studio) apiUiRemotePreview(r *http.Request) (any, error) {
	q := r.URL.Query()
	file := strings.TrimSpace(q.Get("file"))
	if file == "" {
		return nil, errStatus(http.StatusBadRequest, "File parameter is required")
	}
	repo, branch := remoteCoords(q.Get)
	p, err := ui.PreviewRemote(r.Context(), file, repo, branch)
	if err != nil {
		return nil, errStatus(http.StatusBadGateway, err.Error())
	}
	return p, nil
}

var reCommit = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

func (s *Studio) apiUiRemoteInstall(r *http.Request) (any, error) {
	var req struct {
		File   string `json:"file"`
		Repo   string `json:"repo"`
		Branch string `json:"branch"`
		Commit any    `json:"commit"`
		Force  bool   `json:"force"`
	}
	if err := readJSON(r, &req, 64<<10); err != nil {
		return nil, err
	}
	file := strings.TrimSpace(req.File)
	if file == "" {
		return nil, errStatus(http.StatusBadRequest, "Component file is required")
	}
	repo, branch := defaultCoords(req.Repo, req.Branch)
	// Install the commit the user looked at, not whatever the branch points to by now
	commit, _ := req.Commit.(string)
	if !reCommit.MatchString(commit) {
		commit = ""
	}
	dir, pkg := s.componentsTarget()
	inst, err := ui.InstallRemotePinned(r.Context(), file, dir, repo, branch, commit, req.Force)
	if err != nil {
		return nil, errStatus(http.StatusUnprocessableEntity, err.Error())
	}
	return map[string]any{"ok": true, "path": s.relPath(inst.Path), "namespace": pkg, "commit": inst.Commit, "sha256": inst.SHA256}, nil
}

func (s *Studio) apiUiAdd(r *http.Request) (any, error) {
	var req struct {
		Name  string `json:"name"`
		Force bool   `json:"force"`
	}
	if err := readJSON(r, &req, 64<<10); err != nil {
		return nil, err
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return nil, errStatus(http.StatusBadRequest, "Component name is required")
	}
	dir, pkg := s.componentsTarget()
	path, err := ui.AddTo(name, dir, req.Force)
	if err != nil {
		return nil, errStatus(http.StatusUnprocessableEntity, err.Error())
	}
	return map[string]any{"ok": true, "path": s.relPath(path), "namespace": pkg}, nil
}

func (s *Studio) apiUiInstall(r *http.Request) (any, error) {
	var req struct {
		Bundle string `json:"bundle"`
		Force  bool   `json:"force"`
	}
	if err := readJSON(r, &req, 8<<20); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.Bundle) == "" {
		return nil, errStatus(http.StatusBadRequest, "Paste a .lyn-ui.json bundle to install")
	}
	dir, pkg := s.componentsTarget()
	path, err := ui.InstallBundleJSON([]byte(req.Bundle), dir, req.Force)
	if err != nil {
		return nil, errStatus(http.StatusUnprocessableEntity, err.Error())
	}
	return map[string]any{"ok": true, "path": s.relPath(path), "namespace": pkg}, nil
}

func (s *Studio) apiUiExport(r *http.Request) (any, error) {
	var req struct {
		File        string `json:"file"`
		Name        string `json:"name"`
		Version     string `json:"version"`
		Author      string `json:"author"`
		Description string `json:"description"`
	}
	if err := readJSON(r, &req, 64<<10); err != nil {
		return nil, err
	}
	rel := strings.TrimLeft(strings.TrimSpace(req.File), `/\`)
	if rel == "" || strings.Contains(rel, "..") {
		return nil, errStatus(http.StatusBadRequest, "Valid project .lyng file is required")
	}
	// Only a .lyng file the project compiles: never any other file on the disk
	known := false
	var abs string
	if res, _ := s.project(); res != nil {
		for _, u := range res.Units {
			if s.relPath(u.File) == filepath.ToSlash(rel) {
				known, abs = true, u.File
				break
			}
		}
	}
	if known && !filepath.IsAbs(abs) {
		abs = filepath.Join(s.RootDir, abs)
	}
	if !known || !strings.HasSuffix(abs, ".lyng") {
		return nil, errStatus(http.StatusNotFound, "Only .lyng files inside the project's sources can be exported")
	}
	if fi, err := os.Lstat(abs); err != nil || !fi.Mode().IsRegular() {
		return nil, errStatus(http.StatusNotFound, "Only .lyng files inside the project's sources can be exported")
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = camelName(strings.TrimSuffix(filepath.Base(abs), ".lyng"))
	}
	b, err := ui.ExportBundle(abs, ui.Bundle{
		Name: name, Version: strings.TrimSpace(req.Version), Author: strings.TrimSpace(req.Author),
		Description: strings.TrimSpace(req.Description),
	})
	if err != nil {
		return nil, errStatus(http.StatusUnprocessableEntity, err.Error())
	}
	return map[string]any{"ok": true, "bundle": b}, nil
}

// camelName turns "data_table" or "blog-posts" into "DataTable" or "BlogPosts".
func camelName(s string) string {
	var b strings.Builder
	up := true
	for _, r := range s {
		if r == '_' || r == '-' || r == ' ' {
			up = true
			continue
		}
		if up {
			r = unicode.ToUpper(r)
			up = false
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (s *Studio) apiUiCrud(r *http.Request) (any, error) {
	var req struct {
		Model   string `json:"model"`
		Fields  string `json:"fields"`
		Virtual bool   `json:"virtual"`
		Auth    bool   `json:"auth"`
		Force   bool   `json:"force"`
	}
	if err := readJSON(r, &req, 64<<10); err != nil {
		return nil, err
	}
	model := strings.TrimSpace(req.Model)
	if model == "" {
		return nil, errStatus(http.StatusBadRequest, "Model or table name is required")
	}
	if scaffold.CheckModel(model) != nil {
		model = camelName(model) // a table name, e.g. blog_posts
	}
	if err := scaffold.CheckModel(model); err != nil {
		return nil, errStatus(http.StatusUnprocessableEntity, err.Error())
	}
	opt := scaffold.CrudOptions{Public: !req.Auth, Force: req.Force}
	var err error
	if opt.Fields, err = scaffold.ParseCrudFields(req.Fields); err != nil {
		return nil, errStatus(http.StatusUnprocessableEntity, err.Error())
	}
	if len(opt.Fields) == 0 {
		conn := s.activeDB()
		if conn == nil {
			return nil, errStatus(http.StatusUnprocessableEntity, "no database is connected: name the fields of a new table")
		}
		if opt.Columns, err = conn.Columns(r.Context(), scaffold.TableName(model)); err != nil {
			return nil, errStatus(http.StatusUnprocessableEntity, err.Error())
		}
	}
	res, err := scaffold.Crud(s.RootDir, model, opt)
	if err != nil {
		return nil, errStatus(http.StatusUnprocessableEntity, err.Error())
	}
	out := map[string]any{
		"ok": true, "path": s.relPath(res.Page), "component": model, "table": res.Table, "route": res.Route,
		// lyn-go's generator writes one kind of page: a searchable list with numbered pages
		"mode": "Paginated table", "leftOut": res.LeftOut,
	}
	if res.Migration != "" {
		out["migration"] = s.relPath(res.Migration)
	}
	return out, nil
}

// The demo of a remote component: Go can't run a .lyng file inside a running binary, so Studio writes a tiny
// app (the component, its demo and a page that shows the demo) next to the project's cache, builds it with the
// project's go.mod, renders its page once and keeps the HTML. Like the other Lyn ports, this runs the remote
// component's code on the developer's machine: the frame guard makes sure only Studio's own page asks for it.

const demoTimeout = 3 * time.Minute

func (s *Studio) apiUiRemoteDemo(w http.ResponseWriter, r *http.Request) {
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
		text(http.StatusBadGateway, err.Error())
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("Content-Security-Policy", "frame-ancestors 'self'")
	_, _ = io.WriteString(w, page)
}

func (s *Studio) renderRemoteDemo(ctx context.Context, repo, branch, file, demo string) (string, error) {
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
	sum := sha256.Sum256([]byte(repo + "@" + comp.Commit + ":" + file + ":" + demo + "\x00" + comp.Source + "\x00" + dem.Source))
	key := hex.EncodeToString(sum[:8])
	dir := filepath.Join(s.cacheDir(), "studio-demos", key)
	cached := filepath.Join(dir, "demo.html")
	if b, err := os.ReadFile(cached); err == nil {
		return string(b), nil
	}
	gomod, err := s.demoGoMod()
	if err != nil {
		return "", err
	}
	_ = os.RemoveAll(dir)
	files := map[string]string{
		"go.mod":   gomod,
		"lyn.json": `{"sources": {"ui": ""}, "pages": "ui/pages", "components": "ui/components", "navigation": "mpa"}` + "\n",
		"main.go": `package main

import (
	"net/http/httptest"
	"os"

	"github.com/lynjsx/lyn-go/lyn"
)

func main() {
	app := lyn.FromConfig("lyn.json")
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	_, _ = os.Stdout.Write(rec.Body.Bytes())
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
	res, err := safeCompileProject(dir, true)
	if res != nil && len(res.Errors) > 0 {
		return "", fmt.Errorf("the demo doesn't compile: %s", res.Errors[0].Error())
	}
	if err != nil {
		return "", err
	}
	runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), demoTimeout)
	defer cancel()
	args := []string{"run"}
	if res.OverlayPath != "" {
		args = append(args, "-overlay="+res.OverlayPath)
	}
	cmd := exec.CommandContext(runCtx, "go", append(args, ".")...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "APP_ENV=local", "LYN_STUDIO=0")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 2000 {
			msg = msg[:2000]
		}
		return "", fmt.Errorf("the demo didn't run: %v\n%s", err, msg)
	}
	page := strings.Replace(string(out), "<body>", `<body style="margin:0;padding:16px;background:#f8fafc;font-family:ui-sans-serif,system-ui,sans-serif">`, 1)
	_ = os.WriteFile(cached, []byte(page), 0o644)
	return page, nil
}

func componentName(file string) string {
	base := filepath.Base(file)
	base = strings.TrimSuffix(strings.TrimSuffix(base, ".lyn-ui.json"), ".lyng")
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
		case strings.HasPrefix(t, "replace ") || (inReplace && strings.Contains(t, "=>")):
			if left, target, ok := strings.Cut(line, "=>"); ok {
				fields := strings.Fields(target)
				if len(fields) == 1 && (strings.HasPrefix(fields[0], "./") || strings.HasPrefix(fields[0], "../") || fields[0] == "." || fields[0] == "..") {
					line = left + "=> " + filepath.Join(root, fields[0])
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
