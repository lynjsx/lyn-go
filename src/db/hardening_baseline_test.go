package db_test

// Regression tests for the cross-port hardening baseline (reports/hardening-baseline.md).

import (
	"context"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/src/db"
)

// H-21: Guarded/Fillable compare column names trimmed and case-folded, so "IS_ADMIN" or
// " is_admin" cannot slip past Guarded: ["is_admin"] (SQL identifiers are case-insensitive).
func TestBaselineMassAssignmentNormalizesColumnNames(t *testing.T) {
	conn, mock := newMockConn(t, "lynmock_sqlite", "repo_guard_norm")
	ctx := context.Background()
	type U struct {
		ID int64 `json:"id"`
	}
	last := func() string {
		rec := mock.recorded()
		if len(rec) == 0 {
			return ""
		}
		return rec[len(rec)-1].Query
	}
	r := db.NewRepo[U](conn, "users")
	r.Timestamps = false
	r.Guarded = []string{"is_admin"}
	mock.reset()
	_, _ = r.Create(ctx, map[string]any{"name": "x", "IS_ADMIN": true, "Is_Admin": true, "ID": 7})
	if q := strings.ToLower(last()); strings.Contains(q, "is_admin") || strings.Contains(q, `"id"`) || !strings.Contains(q, `"name"`) {
		t.Fatalf("case variants bypassed Guarded: %s", last())
	}

	r.Guarded = nil
	r.Fillable = []string{"name"}
	mock.reset()
	_, _ = r.Create(ctx, map[string]any{"NAME": "y", "role": "admin"})
	if q := last(); !strings.Contains(q, `"name"`) || strings.Contains(q, "NAME") || strings.Contains(q, "role") {
		t.Fatalf("Fillable must accept case variants under the declared name only: %s", q)
	}
}
