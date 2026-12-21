package dev

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/compiler"
)

// The Components tab: the page carries the tab and the shared graph view, and the endpoint draws the project.
func TestStudioComponentGraph(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, content string) {
		p := filepath.Join(dir, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module pg\n\ngo 1.24\n")
	write("lyn.json", `{"sources":{"ui":""}}`)
	write("ui/pages/index.lyng", "package pages\n\nimport \"github.com/lynjsx/lyn-go/lyn\"\n\nfunc Index() lyn.Node {\n\tn := lyn.Context(\"n\", 0)\n\treturn <div><Badge label=\"x\" /><button onClick={func() { n++ }}>{n}</button></div>\n}\n")
	write("ui/components/badge.lyng", "package components\n\nimport \"github.com/lynjsx/lyn-go/lyn\"\n\nfunc Badge(label string) lyn.Node { return <b>{label}</b> }\n")

	app := lyn.NewApp()
	app.SetHot(true)
	s := NewStudio(dir, app)

	w := httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/", "", false))
	if w.Code != http.StatusOK {
		t.Fatalf("studio page: %d", w.Code)
	}
	page := w.Body.String()
	if !strings.Contains(page, `data-tab="graph"`) || !strings.Contains(page, "window.LynGraph = { mount, layout };") {
		t.Fatal("Studio page lacks the Components tab or the shared graph view")
	}
	if strings.Count(page, "</body>") != 1 || strings.Index(page, "window.LynGraph") > strings.Index(page, "</body>") {
		t.Fatal("the graph view must be inside the body")
	}

	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/graph", "", false))
	if w.Code != http.StatusOK {
		t.Fatalf("graph: %d %s", w.Code, w.Body.String())
	}
	var g compiler.Graph
	if err := json.Unmarshal(w.Body.Bytes(), &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Components) != 2 || len(g.Problems) != 0 || len(g.Contexts) != 1 || g.Contexts[0].ID != "client:n" {
		t.Fatalf("graph = %+v", g)
	}
	for _, c := range g.Components {
		if c.Name == "Index" && (c.Kind != "page" || len(c.Renders) != 1 || c.Renders[0].Component == nil || *c.Renders[0].Component != "pg/ui/components.Badge" || c.Contexts[0].Access != "write") {
			t.Fatalf("index = %+v", c)
		}
	}

	// The same guards as every other API action
	req := studioReq("GET", "/_lyn/studio/api/graph", "", false)
	req.Header.Del("X-Lyn-Studio")
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("graph without X-Lyn-Studio: %d", w.Code)
	}
	req = studioReq("GET", "/_lyn/studio/api/graph", "", false)
	req.RemoteAddr = "203.0.113.9:1234"
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("graph from a remote address: %d", w.Code)
	}

	// No project folder: an empty graph; a compiler crash: an error the tab shows
	w = httptest.NewRecorder()
	NewStudio("", app).ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/graph", "", false))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"components":[]`) {
		t.Fatalf("graph without a root: %d %s", w.Code, w.Body.String())
	}
	prev := compileProjectFn
	compileProjectFn = func(string, bool) (*compiler.ProjectResult, error) { panic("boom") }
	defer func() { compileProjectFn = prev }()
	w = httptest.NewRecorder()
	s.ServeHTTP(w, studioReq("GET", "/_lyn/studio/api/graph", "", false))
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), `"error"`) {
		t.Fatalf("graph on a compiler panic: %d %s", w.Code, w.Body.String())
	}
}
