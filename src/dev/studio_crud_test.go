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

// The Database tab's form writes the page of `lyn make:crud`: behind sign-in, and never over a page that exists.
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
		r := studioReq(method, "/_lyn/studio/api/db/crud", body, true)
		if !header {
			r.Header.Del("X-Lyn-Studio")
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		var got map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &got)
		return w.Code, got
	}
	const task = `{"model":"Task","fields":"title:string,done:boolean"}`
	if code, _ := send("GET", "", true); code != 405 {
		t.Errorf("GET: %d", code)
	}
	if code, _ := send("POST", task, false); code != 403 {
		t.Errorf("without Studio's header: %d", code)
	}
	for body, want := range map[string]string{
		`nope`:                              "as JSON",
		`{"model":"../Evil","fields":"a"}`:  "CamelCase",
		`{"model":"Task","fields":"a:zzz"}`: "unknown type",
		`{"model":"Task"}`:                  "no database is connected",
		`{"model":"Task","fields":"a","ability":"x\n//lyn:route /y"}`: "one word",
	} {
		if code, got := send("POST", body, true); code != 400 || !strings.Contains(got["error"].(string), want) {
			t.Errorf("%s: %d %v, want %q", body, code, got, want)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "ui")); err == nil {
		t.Error("a refused form wrote files")
	}

	code, got := send("POST", task, true)
	if code != 200 || got["page"] != "ui/pages/tasks/index.lyng" || got["route"] != "/tasks" {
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
	if code, got := send("POST", task, true); code != 400 || !strings.Contains(got["error"].(string), "already exists") {
		t.Errorf("a second time: %d %v", code, got)
	}
	if code, got := send("POST", `{"model":"Note","fields":"a","public":true}`, true); code != 200 {
		t.Errorf("public: %d %v", code, got)
	} else if page, _ := os.ReadFile(filepath.Join(dir, "ui", "pages", "notes", "index.lyng")); strings.Contains(string(page), "\n//lyn:auth") {
		t.Error("the public page asks for sign-in")
	}
}
