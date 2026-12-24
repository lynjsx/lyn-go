package owntable

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/src/db"
)

// store is a database that knows which tables it has.
type store struct {
	tables map[string]bool
	down   bool
}

func (s *store) Open(string) (driver.Conn, error)             { return s, nil }
func (s *store) Connect(context.Context) (driver.Conn, error) { return s, nil }
func (s *store) Driver() driver.Driver                        { return s }
func (s *store) Prepare(string) (driver.Stmt, error)          { return nil, errors.New("unused") }
func (s *store) Close() error                                 { return nil }
func (s *store) Begin() (driver.Tx, error)                    { return s, nil }
func (s *store) Commit() error                                { return nil }
func (s *store) Rollback() error                              { clear(s.tables); return nil }

func (s *store) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	if s.down {
		return nil, errors.New("down")
	}
	r := &rows{}
	if strings.Contains(q, "sqlite_master") {
		for name := range s.tables {
			r.names = append(r.names, name)
		}
	}
	return r, nil
}

type rows struct{ names []string }

func (r *rows) Columns() []string { return []string{"name"} }
func (r *rows) Close() error      { return nil }
func (r *rows) Next(dest []driver.Value) error {
	if len(r.names) == 0 {
		return io.EOF
	}
	dest[0], r.names = r.names[0], r.names[1:]
	return nil
}

func TestUse(t *testing.T) {
	ctx := context.Background()
	s := &store{tables: map[string]bool{}}
	conn := db.RegisterDB("sqlite", sql.OpenDB(s), t.Name())
	var asked []bool
	var fail error
	prepare := func(missing bool) error {
		asked = append(asked, missing)
		if fail == nil {
			s.tables["own"] = true
		}
		return fail
	}
	runs := 0
	read := func() error {
		runs++
		if !s.tables["own"] {
			return errors.New("no such table")
		}
		return nil
	}
	var table Table
	use := func(ctx context.Context) error { return table.Use(ctx, conn, "own", prepare, read) }
	step := func(what string, err error, ok bool, wantRuns int, wantAsked ...bool) {
		t.Helper()
		if (err == nil) != ok || runs != wantRuns || len(asked) != len(wantAsked) {
			t.Fatalf("%s: %v, %d runs, prepared %v", what, err, runs, asked)
		}
		for i := range asked {
			if asked[i] != wantAsked[i] {
				t.Fatalf("%s: prepared %v, want %v", what, asked, wantAsked)
			}
		}
		runs, asked = 0, nil
	}

	s.down = true
	step("a database that is down", use(ctx), false, 0)
	s.down, fail = false, errors.New("no right")
	step("a table that can't be made", use(ctx), false, 0, true)
	fail = nil
	_ = conn.Transaction(ctx, func(tx context.Context) error {
		step("in a transaction", use(tx), true, 1, true)
		return errors.New("roll back")
	})
	step("after its rollback", use(ctx), true, 1, true)
	step("the next time", use(ctx), true, 1)
	clear(s.tables)
	_ = conn.Transaction(ctx, func(tx context.Context) error {
		step("gone, in a transaction", use(tx), false, 1)
		return nil
	})
	step("another database", use(ctx), true, 2, true)
	clear(s.tables)
	fail = errors.New("no right")
	step("another database, without the right", use(ctx), false, 1, true)
	s.tables["own"], fail = true, nil
	step("there again", use(ctx), true, 1)
	step("another error", table.Use(ctx, conn, "own", prepare, func() error { runs++; return errors.New("busy") }), false, 1)
	raced := func() error {
		if runs++; runs == 1 {
			return errors.New("no such table: own") // another process makes it before the look
		}
		return nil
	}
	step("made by another process meanwhile", table.Use(ctx, conn, "own", prepare, raced), true, 2)
	table = Table{}
	step("a table that is there", use(ctx), true, 1, false)
}
