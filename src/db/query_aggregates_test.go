package db_test

import (
	"context"
	"database/sql/driver"
	"reflect"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/src/db"
)

func TestGroupByHavingAndGroupedConditionsSQL(t *testing.T) {
	pg, _ := newMockConn(t, "lynmock_postgres", "agg_pg")
	q := pg.Table("orders").
		Select("status", "COUNT(*) AS orders", "sum(orders.total) as revenue", "COUNT(DISTINCT user_id)").
		Join("users", "users.id", "orders.user_id").
		WhereEq("shop_id", 3).
		WhereGroup(func(q *db.Query) *db.Query {
			return q.Where("note", "LIKE", "%a%").OrWhere("status", "LIKE", "%a%")
		}).
		Where("total", ">", 5).
		GroupBy("status").
		Having("COUNT(*)", ">", 2).Having("revenue", ">=", 100).
		OrderBy("revenue", "DESC").Limit(3)
	got, args, err := q.ToSelectSQL()
	want := `SELECT "status", COUNT(*) AS "orders", SUM("orders"."total") AS "revenue", COUNT(DISTINCT "user_id") FROM "orders"` +
		` INNER JOIN "users" ON "users"."id" = "orders"."user_id" WHERE "shop_id" = $1 AND ("note" LIKE $2 OR "status" LIKE $3) AND "total" > $4` +
		` GROUP BY "status" HAVING COUNT(*) > $5 AND SUM("orders"."total") >= $6 ORDER BY "revenue" DESC LIMIT 3`
	if err != nil || got != want {
		t.Fatalf("%v\n got: %s\nwant: %s", err, got, want)
	}
	if !reflect.DeepEqual(args, []any{3, "%a%", "%a%", 5, 2, 100}) {
		t.Fatalf("args: %v", args)
	}

	// A group without conditions adds nothing
	if s, _, _ := pg.Table("t").WhereGroup(func(q *db.Query) *db.Query { return q }).ToSelectSQL(); s != `SELECT * FROM "t"` {
		t.Fatal(s)
	}
	sqlsrv, _ := newMockConn(t, "lynmock_sqlsrv", "agg_ms")
	if s, _, _ := sqlsrv.Table("t").Select("AVG(n) AS m").ToSelectSQL(); s != "SELECT AVG(CAST([n] AS FLOAT)) AS [m] FROM [t]" {
		t.Fatal(s)
	}
}

func TestSelectAndHavingTakeNoOtherSQL(t *testing.T) {
	pg, _ := newMockConn(t, "lynmock_postgres", "agg_bad")
	tbl := pg.Table("users")
	for _, col := range []string{
		"COUNT(*) AS n; DROP TABLE users", `COUNT("id")`, "SLEEP(5)", "COUNT(*) + 1", "SUM(*)", "COUNT(DISTINCT *)",
		"SUM(a, b)", "SUM((SELECT 1))", "id AS a b", `id AS "x"`, "1 AS n", "a.b.c AS n", "password FROM users --",
	} {
		if s, _, err := tbl.Select(col).ToSelectSQL(); err == nil {
			t.Errorf("Select(%q) compiled to %s", col, s)
		}
		if s, _, err := tbl.GroupBy("id").Having(col, ">", 1).ToSelectSQL(); err == nil {
			t.Errorf("Having(%q) compiled to %s", col, s)
		}
		if s, _, err := tbl.GroupBy(col).ToSelectSQL(); err == nil {
			t.Errorf("GroupBy(%q) compiled to %s", col, s)
		}
	}
	if _, _, err := tbl.GroupBy("id").Having("COUNT(*)", "> 1 OR", 1).ToSelectSQL(); err == nil {
		t.Error("Having took an unknown operator")
	}
}

func TestAggregatesAndPluckReadWhatDriversReturn(t *testing.T) {
	conn, mock := newMockConn(t, "lynmock_mysql", "agg_vals")
	ctx := context.Background()
	answer := func(vals ...driver.Value) {
		mock.reset()
		mock.onQuery = func(string, []any) (driver.Rows, error) {
			rows := make([][]driver.Value, len(vals))
			for i, v := range vals {
				rows[i] = []driver.Value{v}
			}
			return newMockRows([]string{"x"}, rows, nil), nil
		}
	}
	agg := func(v driver.Value) {
		mock.reset()
		mock.onQuery = func(string, []any) (driver.Rows, error) {
			return newMockRows([]string{"agg"}, [][]driver.Value{{v}}, nil), nil
		}
	}
	q := conn.Table("orders").WhereEq("paid", true)

	agg([]byte("12.50")) // DECIMAL on MySQL
	if v, err := q.Sum(ctx, "total"); err != nil || v != 12.5 {
		t.Fatalf("Sum: %v %v", v, err)
	}
	if s := mock.recorded()[0].Query; s != "SELECT SUM(`total`) AS agg FROM `orders` WHERE `paid` = ?" {
		t.Fatal(s)
	}
	agg(nil) // no rows
	if v, err := q.Avg(ctx, "total"); err != nil || v != 0 {
		t.Fatalf("Avg of nothing: %v %v", v, err)
	}
	if v, err := q.Max(ctx, "total"); err != nil || v != nil {
		t.Fatalf("Max of nothing: %v %v", v, err)
	}
	agg("2026-01-02")
	if v, err := q.Min(ctx, "created_at"); err != nil || v != "2026-01-02" {
		t.Fatalf("Min: %v %v", v, err)
	}
	if _, err := q.Sum(ctx, "created_at"); err == nil {
		t.Fatal("the sum of text is an error, not 0")
	}
	if _, err := q.Sum(ctx, "total) FROM users --"); err == nil {
		t.Fatal("Sum took SQL")
	}
	if _, err := q.GroupBy("status").Sum(ctx, "total"); err == nil || !strings.Contains(err.Error(), "GroupBy") {
		t.Fatalf("Sum after GroupBy: %v", err)
	}

	mock.onQuery = func(string, []any) (driver.Rows, error) {
		return newMockRows([]string{"cnt"}, [][]driver.Value{{int64(4)}}, nil), nil
	}
	mock.reset()
	if n, err := q.Join("users", "users.id", "orders.user_id").GroupBy("user_id").Count(ctx); err != nil || n != 4 {
		t.Fatalf("Count of groups: %v %v", n, err)
	}
	if s := mock.recorded()[0].Query; s != "SELECT COUNT(*) AS cnt FROM (SELECT 1 AS x FROM `orders` INNER JOIN `users` ON `users`.`id` = `orders`.`user_id` WHERE `paid` = ? GROUP BY `user_id`) lyn_groups" {
		t.Fatal(s)
	}

	answer("a", []byte("b"))
	if v, err := q.Pluck(ctx, "orders.title"); err != nil || !reflect.DeepEqual(v, []any{"a", "b"}) {
		t.Fatalf("Pluck: %v %v", v, err)
	}
	answer(int64(3), nil, int64(5))
	if v, err := db.PluckAs[int](ctx, q, "id"); err != nil || !reflect.DeepEqual(v, []int{3, 0, 5}) {
		t.Fatalf("PluckAs[int]: %v %v", v, err)
	}
	answer("x")
	if _, err := db.PluckAs[int](ctx, q, "title"); err == nil {
		t.Fatal("PluckAs[int] of text is an error")
	}
}
