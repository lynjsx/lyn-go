package workflow_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/src/workflow"
)

type listErrStore struct {
	*wrapJournalStore
	err error
}

func (l listErrStore) ListRuns(context.Context) ([]workflow.RunState, error) { return nil, l.err }

func TestRecentRunsAndFindRun(t *testing.T) {
	ctx := context.Background()
	conn, stub := openWFStubConn(t, "read_runs")
	memory := workflow.NewMemoryJournal()
	for name, store := range map[string]workflow.JournalStore{
		"memory": memory, "database": workflow.NewDatabaseJournal(conn), "the app's own": &wrapJournalStore{base: workflow.NewMemoryJournal()},
	} {
		e := workflow.NewEngine(store)
		if runs, err := e.RecentRuns(ctx, 5); err != nil || len(runs) != 0 {
			t.Errorf("%s without runs: %v %v", name, runs, err)
		}
		at := time.Unix(1700000000, 0)
		for i, id := range []string{"b", "a", "c", "d"} {
			run := workflow.RunState{ID: id, Name: "order", Status: workflow.StatusCompleted, UpdatedAt: at.Add(time.Duration(i/2) * time.Hour), Input: json.RawMessage(`{"n":1}`)}
			if err := store.SaveRun(ctx, run); err != nil {
				t.Fatal(err)
			}
		}
		runs, err := e.RecentRuns(ctx, 3)
		if err != nil || len(runs) != 3 || runs[0].ID+runs[1].ID+runs[2].ID != "cda" {
			t.Errorf("%s: %v %v", name, runs, err)
		}
		if run, err := e.FindRun(ctx, "b"); err != nil || run == nil || string(run.Input) != `{"n":1}` {
			t.Errorf("%s: %+v %v", name, run, err)
		}
		if run, err := e.FindRun(ctx, "x"); err != nil || run != nil {
			t.Errorf("%s, one that isn't there: %+v %v", name, run, err)
		}
	}
	// A run whose JSON can't be read is there with what its columns say
	stub.mu.Lock()
	stub.rows["broken"] = wfStubRow{id: "broken", name: "old", status: "failed", stateJSON: "{", updatedAt: 1700009999}
	stub.mu.Unlock()
	e := workflow.NewEngine(workflow.NewDatabaseJournal(conn))
	if run, err := e.FindRun(ctx, "broken"); err != nil || run.Name != "old" || run.Status != workflow.StatusFailed || run.UpdatedAt.Unix() != 1700009999 {
		t.Errorf("%+v %v", run, err)
	}
	stub.queryErr = errors.New("down")
	if _, err := e.RecentRuns(ctx, 3); err == nil {
		t.Error("a database that is down says nothing")
	}
	if _, err := e.FindRun(ctx, "a"); err == nil {
		t.Error("a database that is down has no such run")
	}
	e = workflow.NewEngine(listErrStore{&wrapJournalStore{base: memory}, errors.New("down")})
	if _, err := e.FindRun(ctx, "a"); err == nil {
		t.Error("a store that is down has no such run")
	}
	if _, err := e.RecentRuns(ctx, 3); err == nil {
		t.Error("a store that is down has no runs")
	}
}

// SQL Server has no LIMIT; and no database gets a table made only because somebody looks.
func TestRecentRunsOnEveryDatabase(t *testing.T) {
	for _, driver := range []string{"wfstub", "wfstub_postgres", "wfstub_mysql", "wfstub_sqlsrv"} {
		conn, stub := openWFStubConnDriver(t, driver, "read_"+driver)
		stub.createErr = fmt.Errorf("%s: a table was made", driver)
		j := workflow.NewDatabaseJournal(conn)
		if _, err := j.RecentRuns(context.Background(), 5); err != nil {
			t.Error(err)
		}
		if _, err := j.FindRun(context.Background(), "x"); err != nil {
			t.Error(err)
		}
	}
}
