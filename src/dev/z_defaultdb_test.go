package dev

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lyn-framework/lyn-go/lyn"
	"github.com/lyn-framework/lyn-go/src/db"
)

func TestDefaultDBIntegration(t *testing.T) {
	sharedStudioStub.reset()
	conn, err := db.Connect("devstudiostub", "mem", "studio_default_test")
	if err != nil {
		t.Fatal(err)
	}
	origDefaultDB := defaultDB
	defaultDB = func() *db.Connection { return conn }
	t.Cleanup(func() { defaultDB = origDefaultDB })

	app := lyn.NewApp()
	app.SetHot(true)
	s := NewStudio("", app)
	if s.DB != conn {
		t.Fatalf("expected NewStudio to attach defaultDB()")
	}

	// Execute a query so conn.OnQuery records into Studio.Profiler AND conn.QueryLog()
	if _, err := conn.QueryRows(context.Background(), "SELECT * FROM users"); err != nil {
		t.Fatalf("QueryRows failed: %v", err)
	}

	_, qs := s.Profiler.Snapshot()
	if len(qs) == 0 {
		t.Fatal("expected NewStudio OnQuery hook to record SQL query into Profiler")
	}

	// Test activeDB() fallback when s.DB == nil
	s.DB = nil
	if got := s.activeDB(); got != conn {
		t.Fatalf("expected activeDB() fallback to defaultDB(), got %v", got)
	}

	// RenderErrorPage includes SQL Queries card when defaultDB().QueryLog() is non-empty
	w := httptest.NewRecorder()
	RenderErrorPage(w, httptest.NewRequest("GET", "/err", nil), "Err", "msg", "", 0, "", "")
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "SQL Queries") || !strings.Contains(w.Body.String(), "SELECT * FROM users") {
		t.Fatalf("expected SQL Queries card in error page, got:\n%s", w.Body.String())
	}

	// Clear query log and verify empty SQL card branch
	conn.ClearQueryLog()
	w = httptest.NewRecorder()
	RenderErrorPage(w, httptest.NewRequest("GET", "/err", nil), "Err", "msg", "", 0, "", "")
	if strings.Contains(w.Body.String(), "SQL Queries") {
		t.Fatalf("did not expect SQL Queries card after ClearQueryLog")
	}
}

func TestStudioCloseRemovesQueryHook(t *testing.T) {
	sharedStudioStub.reset()
	conn, err := db.Connect("devstudiostub", "mem", "studio_close_test")
	if err != nil {
		t.Fatal(err)
	}
	origDefaultDB := defaultDB
	defaultDB = func() *db.Connection { return conn }
	t.Cleanup(func() { defaultDB = origDefaultDB })
	app := lyn.NewApp()
	app.SetHot(true)
	s := NewStudio("", app)
	s.Close()
	s.Close() // idempotent
	_, _ = conn.QueryRows(context.Background(), "SELECT 1")
	if _, qs := s.Profiler.Snapshot(); len(qs) != 0 {
		t.Fatalf("expected no profiled queries after Close, got %d", len(qs))
	}
}
