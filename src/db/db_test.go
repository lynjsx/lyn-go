package db_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/lyn-framework/lyn-go/lyn"
	"github.com/lyn-framework/lyn-go/src/db"
)

func TestQueryBuilderDialectsAndSQLInjectionHardening(t *testing.T) {
	pg := db.RegisterDB("postgres", &sql.DB{}, "pg_test")
	sqlStr, args, err := pg.Table("users").
		Select("users.id", "users.name").
		LeftJoin("orders", "orders.user_id", "users.id").
		Where("users.active", "=", true).
		WhereIn("users.role", []any{"admin", "editor"}).
		WhereNull("users.deleted_at").
		OrderBy("users.id", "desc").
		Limit(20).Offset(10).
		ToSelectSQL()
	if err != nil {
		t.Fatal(err)
	}
	want := `SELECT "users"."id", "users"."name" FROM "users" LEFT JOIN "orders" ON "orders"."user_id" = "users"."id" WHERE "users"."active" = $1 AND "users"."role" IN ($2, $3) AND "users"."deleted_at" IS NULL ORDER BY "users"."id" DESC LIMIT 20 OFFSET 10`
	if sqlStr != want || len(args) != 3 {
		t.Fatalf("unexpected postgres SQL:\n got: %s\nwant: %s\nargs: %v", sqlStr, want, args)
	}

	// Reject SQL injection in identifier or operator
	if _, _, err := pg.Table("users; DROP TABLE users").ToSelectSQL(); err == nil {
		t.Fatal("expected invalid identifier error")
	}
	if _, _, err := pg.Table("users").Where("id", "1=1 OR", 1).ToSelectSQL(); err == nil {
		t.Fatal("expected disallowed operator error")
	}

	// MySQL quoting
	my := db.RegisterDB("mysql", &sql.DB{}, "my_test")
	msql, _, err := my.Table("posts").WhereEq("id", 5).ToSelectSQL()
	if err != nil || !strings.Contains(msql, "FROM `posts` WHERE `id` = ?") {
		t.Fatalf("unexpected mysql SQL: %v %s", err, msql)
	}
}

// Minimal pure-Go stub database/sql/driver to verify Transaction SAVEPOINTs, QueryLog, and Repo FindOrFail
type stubDriver struct {
	mu      sync.Mutex
	queries []string
}

var sharedStub = &stubDriver{}

func init() { sql.Register("lynstub", sharedStub) }

func (d *stubDriver) Open(string) (driver.Conn, error) { return &stubConn{d: d}, nil }

type stubConn struct{ d *stubDriver }

func (c *stubConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *stubConn) Close() error                        { return nil }
func (c *stubConn) Begin() (driver.Tx, error)           { return &stubTx{d: c.d}, nil }

func (c *stubConn) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	c.d.mu.Lock()
	c.d.queries = append(c.d.queries, q)
	c.d.mu.Unlock()
	return driver.RowsAffected(1), nil
}

func (c *stubConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	c.d.mu.Lock()
	c.d.queries = append(c.d.queries, q)
	c.d.mu.Unlock()
	return &emptyRows{}, nil
}

type stubTx struct{ d *stubDriver }

func (t *stubTx) Commit() error   { return nil }
func (t *stubTx) Rollback() error { return nil }

type emptyRows struct{}

func (e *emptyRows) Columns() []string           { return []string{"id"} }
func (e *emptyRows) Close() error                { return nil }
func (e *emptyRows) Next(_ []driver.Value) error { return io.EOF }

func TestNestedSavepointsSchemaAndRepoFindOrFail(t *testing.T) {
	sharedStub.mu.Lock()
	sharedStub.queries = nil
	sharedStub.mu.Unlock()

	conn, err := db.Connect("lynstub", "mem", "stub_test")
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	err = conn.Transaction(ctx, func(txCtx context.Context) error {
		if err := conn.CreateTable(txCtx, "posts", func(tb *db.TableBlueprint) {
			tb.ID()
			tb.String("title")
			tb.Timestamps()
			tb.SoftDeletes()
		}); err != nil {
			return err
		}
		// Nested savepoint that rolls back cleanly without aborting outer tx
		_ = conn.Transaction(txCtx, func(inner context.Context) error {
			return errors.New("inner fail")
		})
		return nil
	})
	if err != nil {
		t.Fatalf("outer tx failed: %v", err)
	}

	joined := strings.Join(sharedStub.queries, "\n")
	if !strings.Contains(joined, "SAVEPOINT lyn_sp_1") || !strings.Contains(joined, "ROLLBACK TO SAVEPOINT lyn_sp_1") {
		t.Fatalf("expected nested SAVEPOINT SQL, got:\n%s", joined)
	}

	// Repo FindOrFail -> 404 RpcError
	type Post struct {
		ID    int64  `json:"id"`
		Title string `json:"title"`
	}
	repo := db.NewRepo[Post](conn, "posts")
	_, err = repo.FindOrFail(ctx, 999)
	var rpcErr *lyn.RpcError
	if !errors.As(err, &rpcErr) || rpcErr.Status != http.StatusNotFound {
		t.Fatalf("expected 404 RpcError from FindOrFail, got %v", err)
	}
}
