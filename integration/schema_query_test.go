package integration

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/src/db"
)

// TestSchemaKindsColumnsAndAggregates creates the column kinds added for make:crud, reads them back with
// Columns, and runs grouped and aggregate queries.
func TestSchemaKindsColumnsAndAggregates(t *testing.T) {
	forEachEngine(t, func(t *testing.T, e engine) {
		conn := e.open(t)
		ctx := ctxT(t, time.Minute)
		drop := func() {
			for _, tbl := range []string{"it_orders", "it_people"} {
				if err := conn.DropTableIfExists(ctx, tbl); err != nil {
					t.Fatal(err)
				}
			}
		}
		drop()
		t.Cleanup(drop)
		if err := conn.CreateTable(ctx, "it_people", func(t *db.TableBlueprint) {
			t.ID()
			t.String("name")
		}); err != nil {
			t.Fatal(err)
		}
		if err := conn.CreateTable(ctx, "it_orders", func(t *db.TableBlueprint) {
			t.ID()
			t.ForeignID("person_id", "it_people").OnDelete("cascade")
			t.Decimal("total", 10, 2)
			t.Date("due_on").SetNullable()
			t.JSON("extra").SetNullable()
			t.Enum("status", "open", "it's done")
			t.Boolean("paid").SetDefault("'0'")
			t.Timestamps()
		}); err != nil {
			t.Fatal(err)
		}

		cols, err := conn.Columns(ctx, "it_orders")
		if err != nil || len(cols) != 9 {
			t.Fatalf("columns: %v %v", cols, err)
		}
		required := map[string]bool{"person_id": true, "total": true, "due_on": false, "status": true, "paid": false}
		for _, c := range cols {
			if want, ok := required[c.Name]; ok && c.Required != want {
				t.Errorf("%s: required %v, want %v (%s)", c.Name, c.Required, want, c.Type)
			}
		}
		if cols, err := conn.Columns(ctx, "it_nothing"); err != nil || len(cols) != 0 {
			t.Errorf("a table that isn't there: %v %v", cols, err)
		}

		for _, name := range []string{"Ann", "Bo"} {
			if _, err := conn.Table("it_people").Insert(ctx, map[string]any{"name": name}); err != nil {
				t.Fatal(err)
			}
		}
		for _, o := range []map[string]any{
			{"person_id": 1, "total": 10.50, "status": "open", "due_on": "2026-12-01", "extra": `{"a":1}`, "created_at": conn.TimeValue(time.Now())},
			{"person_id": 1, "total": 4.50, "status": "it's done", "paid": true},
			{"person_id": 2, "total": 7, "status": "open"},
		} {
			if _, err := conn.Table("it_orders").Insert(ctx, o); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := conn.Table("it_orders").Insert(ctx, map[string]any{"person_id": 1, "total": 1, "status": "lost"}); err == nil {
			t.Error("an enum took a value that isn't in its list")
		}

		rows, err := conn.Table("it_orders").Join("it_people", "it_orders.person_id", "it_people.id").
			Select("it_people.name", "COUNT(*) AS n", "SUM(it_orders.total) AS spent").
			GroupBy("it_people.name").Having("n", ">", 1).OrderBy("it_people.name", "asc").Get(ctx)
		if err != nil || len(rows) != 1 || fmt.Sprint(rows[0]["name"]) != "Ann" || !strings.HasPrefix(fmt.Sprint(rows[0]["spent"]), "15") {
			t.Fatalf("grouped: %v %v", rows, err)
		}
		if n, err := conn.Table("it_orders").GroupBy("person_id").Select("person_id").Count(ctx); err != nil || n != 2 {
			t.Errorf("count of groups: %d %v", n, err)
		}
		if sum, err := conn.Table("it_orders").WhereEq("status", "open").Sum(ctx, "total"); err != nil || sum != 17.5 {
			t.Errorf("sum: %v %v", sum, err)
		}
		if avg, err := conn.Table("it_orders").WhereEq("status", "none").Avg(ctx, "total"); err != nil || avg != 0 {
			t.Errorf("avg of nothing: %v %v", avg, err)
		}
		ids, err := db.PluckAs[int64](ctx, conn.Table("it_orders").WhereGroup(func(q *db.Query) *db.Query {
			return q.WhereEq("person_id", 2).OrWhere("total", "<", 5)
		}).WhereNotNull("status").OrderBy("id", "asc"), "id")
		if err != nil || fmt.Sprint(ids) != "[2 3]" {
			t.Errorf("pluck: %v %v", ids, err)
		}
		if _, err := conn.Table("it_people").WhereEq("id", 1).Delete(ctx); err != nil {
			t.Fatal(err)
		}
		if n := countRows(t, conn, "it_orders"); e.name != "sqlite" && n != 1 { // SQLite only checks foreign keys when asked to
			t.Errorf("cascade left %d orders", n)
		}
	})
}
