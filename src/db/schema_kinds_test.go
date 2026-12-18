package db_test

import (
	"context"
	"database/sql/driver"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/src/db"
)

func TestNewColumnKindsPerDialect(t *testing.T) {
	for name, want := range map[string][]string{
		"lynmock_sqlite":   {`"price" NUMERIC`, `"due" TEXT`, `"extra" TEXT`, `"state" TEXT NOT NULL CHECK ("state" IN ('open', 'it''s'))`, `FOREIGN KEY ("user_id") REFERENCES "users" ("id") ON DELETE CASCADE`},
		"lynmock_postgres": {`"price" DECIMAL(10, 2)`, `"due" DATE`, `"extra" JSONB`, `ON DELETE CASCADE`},
		"lynmock_mysql":    {"`price` DECIMAL(10, 2)", "`due` DATE", "`extra` JSON", "FOREIGN KEY (`user_id`) REFERENCES `users` (`id`) ON DELETE CASCADE"},
		"lynmock_sqlsrv":   {`DECIMAL(10, 2)`, `DATE`, `NVARCHAR(MAX)`, `ON DELETE CASCADE`},
	} {
		conn, mock := newMockConn(t, name)
		var got string
		mock.onExec = func(q string, _ []any) (driver.Result, error) {
			got += q + "\n"
			return mockResult{}, nil
		}
		if err := conn.CreateTable(context.Background(), "orders", func(tb *db.TableBlueprint) {
			tb.ForeignID("user_id", "users").OnDelete("cascade")
			tb.Decimal("price", 10, 2)
			tb.Date("due")
			tb.JSON("extra")
			tb.Enum("state", "open", "it's")
		}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: want %s in\n%s", name, w, got)
			}
		}
	}
	conn, _ := newMockConn(t, "lynmock_sqlite")
	for want, build := range map[string]func(tb *db.TableBlueprint){
		"at least one value": func(tb *db.TableBlueprint) { tb.Enum("a") },
		"backslash":          func(tb *db.TableBlueprint) { tb.Enum("a", `x\`) },
		"unknown OnDelete":   func(tb *db.TableBlueprint) { tb.ForeignID("a", "b").OnDelete("drop everything") },
		"invalid":            func(tb *db.TableBlueprint) { tb.ForeignID("a", "b; DROP TABLE c") },
	} {
		if err := conn.CreateTable(context.Background(), "t", build); err == nil || !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(want)) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
}
