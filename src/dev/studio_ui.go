package dev

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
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
	commit, isText := req.Commit.(string)
	if (req.Commit != nil && !isText) || (commit != "" && !reCommit.MatchString(commit)) {
		return nil, errStatus(http.StatusUnprocessableEntity, `"commit" must be a full commit id (40 or 64 hexadecimal digits)`)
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
	s.changeMu.Lock()
	defer s.changeMu.Unlock()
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
	s.changeMu.Lock()
	defer s.changeMu.Unlock()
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

// crudModel is the model and the table that the CRUD form's name stands for. The name is a table when the
// database has one of that name (the form's list offers them) or when it is written as one ("store_products");
// else it is a model ("Product", "product"), whose table is its plural.
func (s *Studio) crudModel(ctx context.Context, name string) (model, table string) {
	if conn := s.activeDB(); conn != nil {
		if tables, err := conn.Tables(ctx); err == nil {
			for _, t := range tables {
				if t == name {
					return scaffold.ModelName(t), t
				}
			}
		}
	}
	model = name
	if scaffold.CheckModel(name) != nil {
		model = camelName(name)
		if m := scaffold.ModelName(name); scaffold.CheckModel(m) == nil && scaffold.TableName(m) == name {
			return m, name
		}
	}
	return model, scaffold.TableName(model)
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
	name := strings.TrimSpace(req.Model)
	if name == "" {
		return nil, errStatus(http.StatusBadRequest, "Model or table name is required")
	}
	s.changeMu.Lock() // (also while the table is looked at: a migration may be creating it)
	defer s.changeMu.Unlock()
	model, table := s.crudModel(r.Context(), name)
	if err := scaffold.CheckModel(model); err != nil {
		return nil, errStatus(http.StatusUnprocessableEntity, err.Error())
	}
	opt := scaffold.CrudOptions{Table: table, Public: !req.Auth, Force: req.Force}
	var err error
	if opt.Fields, err = scaffold.ParseCrudFields(req.Fields); err != nil {
		return nil, errStatus(http.StatusUnprocessableEntity, err.Error())
	}
	if conn := s.activeDB(); conn != nil {
		if opt.Columns, err = conn.Columns(r.Context(), table); err != nil && len(opt.Fields) == 0 {
			return nil, errStatus(http.StatusUnprocessableEntity, err.Error())
		}
	} else if len(opt.Fields) == 0 {
		return nil, errStatus(http.StatusUnprocessableEntity, "no database is connected: name the fields of a new table")
	}
	res, err := scaffold.Crud(s.RootDir, model, opt)
	if err != nil {
		return nil, errStatus(http.StatusUnprocessableEntity, err.Error())
	}
	mode := "Paginated table" // lyn-go's generator writes one kind of page: a searchable list with numbered pages
	if req.Virtual {
		mode += " (lyn-go has no VirtualList mode)"
	}
	if res.LeftOut == nil {
		res.LeftOut = []string{}
	}
	out := map[string]any{
		"ok": true, "path": s.relPath(res.Page), "component": res.Component, "table": res.Table, "route": res.Route,
		"mode": mode, "leftOut": res.LeftOut,
	}
	if res.Migration != "" {
		out["migration"] = s.relPath(res.Migration)
	}
	return out, nil
}
