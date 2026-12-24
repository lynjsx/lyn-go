package dev

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/db"
)

// The CRUD generator (ui/crud) writes the page of `lyn make:crud`: behind sign-in when asked, and never over a
// page that exists.
func TestStudioWritesACrudPage(t *testing.T) {
	origDefaultDB := defaultDB
	defaultDB = func() *db.Connection { return nil }
	t.Cleanup(func() { defaultDB = origDefaultDB })
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module crudapp\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	app := lyn.NewApp()
	app.SetHot(true)
	s := NewStudio(dir, app)
	send := func(method, body string, header bool) (int, map[string]any) {
		t.Helper()
		r := studioReq(method, "/_lyn/studio/api/ui/crud", body, true)
		if !header {
			r.Header.Del("X-Lyn-Studio")
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		var got map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &got)
		return w.Code, got
	}
	const task = `{"model":"Task","fields":"title:string,done:boolean","auth":true}`
	if code, _ := send("GET", "", true); code != 405 {
		t.Errorf("GET: %d", code)
	}
	if code, _ := send("POST", task, false); code != 403 {
		t.Errorf("without Studio's header: %d", code)
	}
	for body, want := range map[string]struct {
		code int
		msg  string
	}{
		`nope`:                              {400, "Send a JSON object"},
		`{"fields":"a"}`:                    {400, "required"},
		`{"model":"../Evil","fields":"a"}`:  {422, "CamelCase"},
		`{"model":"Task","fields":"a:zzz"}`: {422, "unknown type"},
		`{"model":"Task"}`:                  {422, "no database is connected"},
	} {
		if code, got := send("POST", body, true); code != want.code || !strings.Contains(got["error"].(string), want.msg) {
			t.Errorf("%s: %d %v, want %d %q", body, code, got, want.code, want.msg)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "ui")); err == nil {
		t.Error("a refused form wrote files")
	}

	code, got := send("POST", task, true)
	if code != 200 || got["ok"] != true || got["path"] != "ui/pages/tasks/index.lyng" || got["route"] != "/tasks" ||
		got["component"] != "crudapp/ui/pages/tasks.Index" || got["table"] != "tasks" || got["mode"] == nil {
		t.Fatalf("%d %v", code, got)
	}
	page, err := os.ReadFile(filepath.Join(dir, "ui", "pages", "tasks", "index.lyng"))
	if err != nil || !strings.Contains(string(page), "\n//lyn:auth") {
		t.Errorf("the page doesn't ask for sign-in: %v", err)
	}
	if mig, _ := got["migration"].(string); !strings.HasPrefix(mig, "database/migrations/") {
		t.Errorf("migration: %v", got)
	} else if _, err := os.Stat(filepath.Join(dir, mig)); err != nil {
		t.Error(err)
	}
	if code, got := send("POST", task, true); code != 422 || !strings.Contains(got["error"].(string), "already exists") {
		t.Errorf("a second time: %d %v", code, got)
	}
	if code, got := send("POST", `{"model":"notes_items","fields":"a"}`, true); code != 200 {
		t.Errorf("public: %d %v", code, got)
	} else if page, _ := os.ReadFile(filepath.Join(dir, "ui", "pages", "notesitems", "index.lyng")); strings.Contains(string(page), "\n//lyn:auth") {
		t.Error("the public page asks for sign-in")
	}
}

// The box "for signed-in users" left empty opens a page to everybody, but not the one over the accounts.
func TestStudioKeepsTheAccountsForAdmins(t *testing.T) {
	origDefaultDB := defaultDB
	defaultDB = func() *db.Connection { return nil }
	t.Cleanup(func() { defaultDB = origDefaultDB })
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module crudapp\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	app := lyn.NewApp()
	app.SetHot(true)
	s := NewStudio(dir, app)
	for model, guard := range map[string]string{"User": "//lyn:auth admin", "Book": ""} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, studioReq("POST", "/_lyn/studio/api/ui/crud", `{"model":"`+model+`","fields":"name:string"}`, true))
		page, err := os.ReadFile(filepath.Join(dir, "ui", "pages", strings.ToLower(model)+"s", "index.lyng"))
		if w.Code != 200 || err != nil {
			t.Fatalf("%s: %d %s %v", model, w.Code, w.Body, err)
		}
		if guard != "" && !strings.Contains(string(page), guard) || guard == "" && strings.Contains(string(page), "\n//lyn:auth") {
			t.Errorf("%s: guards\n%s", model, page)
		}
	}
}
