package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/lynjsx/lyn-go/src/db"
)

// RunReader is an optional part of a JournalStore, for looking at runs without changing anything: no table is made, and
// not every run is read to show the last ones. MemoryJournal and DatabaseJournal have it.
type RunReader interface {
	// RecentRuns lists at most limit runs, the last changed first, those of the same time by id.
	RecentRuns(ctx context.Context, limit int) ([]RunState, error)
	// FindRun is the run with this id, or nil when there is none: an error says that the store failed.
	FindRun(ctx context.Context, id string) (*RunState, error)
}

// RecentRuns lists at most limit runs of the engine's store, the last changed first.
func (e *Engine) RecentRuns(ctx context.Context, limit int) ([]RunState, error) {
	if r, ok := e.Store.(RunReader); ok {
		return r.RecentRuns(ctx, limit)
	}
	runs, err := e.Store.ListRuns(ctx)
	return lastChanged(append([]RunState(nil), runs...), limit), err
}

// FindRun is the run with this id, or nil when the store has none.
func (e *Engine) FindRun(ctx context.Context, id string) (*RunState, error) {
	if r, ok := e.Store.(RunReader); ok {
		return r.FindRun(ctx, id)
	}
	runs, err := e.Store.ListRuns(ctx) // (an error of LoadRun may mean that there is none)
	if err != nil {
		return nil, err
	}
	for _, run := range runs {
		if run.ID == id {
			return &run, nil
		}
	}
	return nil, nil
}

func lastChanged(runs []RunState, limit int) []RunState {
	sort.Slice(runs, func(i, j int) bool {
		if !runs[i].UpdatedAt.Equal(runs[j].UpdatedAt) {
			return runs[i].UpdatedAt.After(runs[j].UpdatedAt)
		}
		return runs[i].ID < runs[j].ID
	})
	return runs[:min(len(runs), limit)]
}

// RecentRuns implements RunReader.
func (m *MemoryJournal) RecentRuns(ctx context.Context, limit int) ([]RunState, error) {
	runs, err := m.ListRuns(ctx)
	return lastChanged(runs, limit), err
}

// FindRun implements RunReader.
func (m *MemoryJournal) FindRun(ctx context.Context, id string) (*RunState, error) {
	run, err := m.LoadRun(ctx, id)
	if err != nil {
		return nil, nil // the only error it has
	}
	return run, nil
}

// RecentRuns implements RunReader.
func (d *DatabaseJournal) RecentRuns(ctx context.Context, limit int) ([]RunState, error) {
	page := fmt.Sprintf(" LIMIT %d", limit)
	if d.Conn.Dialect == db.DialectSQLServer {
		page = fmt.Sprintf(" OFFSET 0 ROWS FETCH NEXT %d ROWS ONLY", limit)
	}
	runs, err := d.readRuns(ctx, ` ORDER BY "updated_at" DESC, "id"`+page)
	return lastChanged(runs, limit), err
}

// FindRun implements RunReader.
func (d *DatabaseJournal) FindRun(ctx context.Context, id string) (*RunState, error) {
	runs, err := d.readRuns(ctx, ` WHERE "id" = ?`, id)
	if err != nil || len(runs) == 0 {
		return nil, err
	}
	return &runs[0], nil
}

func (d *DatabaseJournal) readRuns(ctx context.Context, which string, args ...any) ([]RunState, error) {
	runs := []RunState{}
	_, err := d.Conn.ReadTable(ctx, runsTable, func() error {
		rows, err := d.Conn.QueryRows(ctx, d.dialectSQL(`SELECT "id", "name", "status", "state_json", "updated_at" FROM "`+runsTable+`"`+which), args...)
		if err != nil {
			return err
		}
		for _, r := range rows {
			var run RunState
			if json.Unmarshal([]byte(fmt.Sprint(r["state_json"])), &run) != nil {
				// What the other columns say, rather than hide it
				run = RunState{ID: fmt.Sprint(r["id"]), Name: fmt.Sprint(r["name"]), Status: Status(fmt.Sprint(r["status"])), UpdatedAt: time.Unix(toInt64(r["updated_at"]), 0)}
			}
			runs = append(runs, run)
		}
		return nil
	})
	return runs, err
}
