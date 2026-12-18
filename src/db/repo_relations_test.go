package db_test

import (
	"context"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/src/db"
)

type relItem struct {
	ID      int64 `json:"id"`
	OrderID int64 `json:"order_id"`
}
type relOrder struct {
	ID    int64      `json:"id"`
	Title string     `json:"title"`
	Paid  bool       `json:"paid"`
	Total float64    `json:"total"`
	Due   *time.Time `json:"due"`
	Items []relItem  `json:"items"`
	First *relItem   `json:"first"`
}

func TestRelationsAreCheckedWhenDeclared(t *testing.T) {
	items := db.NewRepo[relItem](nil, "items")
	for want, declare := range map[string]func(){
		"has no such field":                    func() { db.NewRepo[relOrder](nil, "orders").HasMany("Itemz", items, "order_id") },
		"must be a field of type []db_test":    func() { db.NewRepo[relOrder](nil, "orders").HasMany("First", items, "order_id") },
		"must be a field of type *db_test.rel": func() { db.NewRepo[relOrder](nil, "orders").HasOne("Items", items, "order_id") },
		"not string":                           func() { db.NewRepo[relOrder](nil, "orders").BelongsTo("Title", items, "item_id") },
	} {
		func() {
			defer func() {
				if msg, _ := recover().(string); !strings.Contains(msg, want) {
					t.Errorf("want %q, got %q", want, msg)
				}
			}()
			declare()
		}()
	}
}

// Rows as drivers without booleans, decimals and times return them.
func TestRepoDecodesDriverValuesAndTracksChanges(t *testing.T) {
	conn, mock := newMockConn(t, "lynmock_mysql")
	title := "One"
	var writes []string
	mock.onQuery = func(q string, args []any) (driver.Rows, error) {
		if strings.Contains(q, "`items`") {
			return &mockRows{cols: []string{"id", "order_id"}, data: [][]driver.Value{{int64(5), []byte("1")}, {int64(6), []byte("1")}}}, nil
		}
		return &mockRows{cols: []string{"id", "title", "paid", "total", "due"},
			data: [][]driver.Value{{int64(1), []byte(title), int64(1), []byte("12.50"), []byte("2026-12-18 09:30:00")}}}, nil
	}
	mock.onExec = func(q string, args []any) (driver.Result, error) {
		writes = append(writes, q)
		title = "Two"
		return mockResult{}, nil
	}
	orders := db.NewRepo[relOrder](conn, "orders")
	orders.HasMany("Items", db.NewRepo[relItem](conn, "items"), "order_id").HasOne("First", db.NewRepo[relItem](conn, "items"), "order_id")
	orders.Fillable, orders.Timestamps = []string{"title"}, false
	ctx := context.Background()

	o, ok, err := orders.With("Items", "First").First(ctx)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if !o.Paid || o.Total != 12.5 || o.Due == nil || o.Due.Hour() != 9 || len(o.Items) != 2 || o.First == nil || o.First.ID != 5 {
		t.Errorf("%+v", o)
	}

	e, err := orders.Edit(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	e.Value.Items = []relItem{{ID: 9}} // not a column
	if e.IsDirty() {
		t.Errorf("a relation is tracked: %v", e.Dirty())
	}
	e.Value.Total = 1
	if err := e.Save(ctx); !errors.Is(err, db.ErrMassAssignment) || len(writes) != 0 {
		t.Errorf("a column outside Fillable: %v %v", err, writes)
	}
	e.Value.Total = 12.5
	e.Value.Title = "Two"
	if err := e.Save(ctx); err != nil || len(writes) != 1 || strings.Contains(writes[0], "total") || e.IsDirty() {
		t.Errorf("%v %v %v", err, writes, e.Dirty())
	}
}
