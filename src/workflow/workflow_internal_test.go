package workflow

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/lyn-framework/lyn-go/src/db"
)

// A stale executor whose lease was taken over cannot overwrite the run (MemoryJournal fencing).
func TestMemoryJournalSaveRunFencing(t *testing.T) {
	ctx := context.Background()
	m := NewMemoryJournal()
	e := NewEngine(m)
	RegisterOn(e, "fenced", func(wf *Run, _ struct{}) error {
		_, err := Step(wf, "s", func(context.Context) (int, error) {
			m.mu.Lock()
			m.leases[wf.ID] = memLease{owner: "thief", until: time.Now().Add(time.Hour)}
			m.mu.Unlock()
			return 1, nil
		})
		return err
	})
	_, err := e.Start(ctx, "fenced", struct{}{})
	if !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("expected ErrLeaseLost, got %v", err)
	}
	if LeaseOwner(context.WithValue(ctx, leaseOwnerKey{}, "x")) != "x" {
		t.Fatal("LeaseOwner")
	}
}

func TestDialectSQLAndToInt64(t *testing.T) {
	q := `UPDATE "t" SET "a" = ? WHERE "id" = ?`
	cases := map[db.Dialect]string{
		db.DialectSQLite:    `UPDATE "t" SET "a" = ? WHERE "id" = ?`,
		db.DialectPostgres:  `UPDATE "t" SET "a" = $1 WHERE "id" = $2`,
		db.DialectMySQL:     "UPDATE `t` SET `a` = ? WHERE `id` = ?",
		db.DialectSQLServer: `UPDATE [t] SET [a] = @p1 WHERE [id] = @p2`,
	}
	for d, want := range cases {
		j := &DatabaseJournal{Conn: &db.Connection{Dialect: d}}
		if got := j.dialectSQL(q); got != want {
			t.Errorf("%s: got %q want %q", d, got, want)
		}
	}
	for v, want := range map[any]int64{int64(5): 5, 6: 6, float64(7): 7, "8": 8, nil: 0} {
		if got := toInt64(v); got != want {
			t.Errorf("toInt64(%v)=%d", v, got)
		}
	}
}
