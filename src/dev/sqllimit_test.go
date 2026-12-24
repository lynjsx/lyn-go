package dev

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/db"
)

// endless is a database whose statements only end when they are stopped.
type endless struct{}

func (e endless) Connect(context.Context) (driver.Conn, error) { return e, nil }
func (e endless) Driver() driver.Driver                        { return e }
func (e endless) Open(string) (driver.Conn, error)             { return e, nil }
func (e endless) Prepare(string) (driver.Stmt, error)          { return nil, errors.New("unused") }
func (e endless) Close() error                                 { return nil }
func (e endless) Begin() (driver.Tx, error)                    { return e, nil }
func (e endless) Commit() error                                { return nil }
func (e endless) Rollback() error                              { return nil }

func (e endless) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) { return e, nil }

func (e endless) QueryContext(ctx context.Context, _ string, _ []driver.NamedValue) (driver.Rows, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (e endless) ExecContext(ctx context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	if strings.HasPrefix(q, "PRAGMA") {
		return driver.RowsAffected(0), nil
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

// An endless statement in the SQL Runner is stopped, one that reads and one that writes.
func TestSQLRunnerStopsAnEndlessStatement(t *testing.T) {
	pool := sql.OpenDB(endless{})
	defer pool.Close()
	read, write := sqlReadLimit, sqlWriteLimit
	sqlReadLimit, sqlWriteLimit = 30*time.Millisecond, 30*time.Millisecond
	t.Cleanup(func() { sqlReadLimit, sqlWriteLimit = read, write })
	app := lyn.NewApp()
	app.Hot = true
	s := NewStudio(t.TempDir(), app)
	s.DB = db.RegisterDB("sqlite", pool, "endless")
	for _, body := range []string{`{"sql":"SELECT 1"}`, `{"sql":"UPDATE t SET a = 1","allowWrite":true}`} {
		r := httptest.NewRequest("POST", "/_lyn/studio/api/db/query", strings.NewReader(body))
		r.RemoteAddr, r.Host = "127.0.0.1:5000", "localhost:8080"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Lyn-Studio", "1")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "The statement was stopped: it took longer than 30ms") {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}
}
