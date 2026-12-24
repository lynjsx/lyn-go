// Package owntable makes the tables that Lyn keeps things in for the app: the cache, notifications, workflow runs.
package owntable

import (
	"context"
	"slices"
	"sync"

	"github.com/lynjsx/lyn-go/src/db"
)

// Table remembers that a table is there. The zero value is ready for use.
type Table struct {
	mu    sync.Mutex
	ready bool
}

// Use runs do, which reads or writes the table name of c. Before the first time, prepare makes the table when it is
// missing (and may bring an older one up to date); it is asked again until it succeeds. When do fails because the table
// is gone, the database is another one now (its file was replaced): the table is made there, and do runs again.
//
// It looks before it makes: making what is there already is refused to a database user without that right, and
// PostgreSQL's CREATE INDEX IF NOT EXISTS waits for every transaction that is writing to the table.
func (t *Table) Use(ctx context.Context, c *db.Connection, name string, prepare func(missing bool) error, do func() error) error {
	t.mu.Lock()
	ready := t.ready
	t.mu.Unlock()
	if !ready {
		if err := t.prepare(ctx, c, name, prepare); err != nil {
			return err
		}
	}
	err := do()
	if err == nil || !ready || c.InTransaction(ctx) {
		return err
	}
	tables, lerr := c.Tables(ctx)
	if lerr != nil {
		return err
	}
	if slices.Contains(tables, name) {
		if db.IsMissingTable(err, name) { // another process made it between do and the look: only do has to run again
			return do()
		}
		return err
	}
	if perr := t.prepare(ctx, c, name, prepare); perr != nil {
		return err
	}
	return do()
}

func (t *Table) prepare(ctx context.Context, c *db.Connection, name string, prepare func(missing bool) error) error {
	tables, err := c.Tables(ctx)
	if err == nil {
		err = prepare(!slices.Contains(tables, name))
	}
	if err != nil {
		return err
	}
	t.mu.Lock()
	t.ready = !c.InTransaction(ctx) // (in a transaction, making it can still be rolled back)
	t.mu.Unlock()
	return nil
}
