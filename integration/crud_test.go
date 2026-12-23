package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/scaffold"
)

// crudPage is a page made by make:crud in a running app.
type crudPage struct {
	*server
	pkg    string
	answer func(what, body string) // looks at every answer
}

// makeCrud makes the page of a table that is there, as `lyn make:crud` and Studio do.
func makeCrud(t *testing.T, a *app, conn *db.Connection, model, table string) (pkg string, leftOut []string) {
	t.Helper()
	columns, err := conn.Columns(context.Background(), table)
	if err != nil {
		t.Fatal(err)
	}
	made, err := scaffold.Crud(a.dir, model, scaffold.CrudOptions{Table: table, Columns: columns, Public: true})
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSuffix(made.Component, ".Index"), made.LeftOut
}

func (p crudPage) list(t *testing.T, search, sort string) []map[string]any {
	t.Helper()
	status, body := p.call(t, p.pkg+".List", search, sort, "asc", 1)
	p.answer("the list", body)
	var answer struct {
		Result struct {
			Rows []map[string]any `json:"rows"`
		} `json:"result"`
	}
	d := json.NewDecoder(strings.NewReader(body))
	d.UseNumber()
	if err := d.Decode(&answer); err != nil || status != http.StatusOK {
		t.Fatalf("%d %v %s", status, err, body)
	}
	return answer.Result.Rows
}

func (p crudPage) save(t *testing.T, want int, row map[string]any) string {
	t.Helper()
	status, body := p.call(t, p.pkg+".Save", row)
	p.answer("saving", body)
	if status != want {
		t.Fatalf("%v: %d, want %d: %s", row, status, want, body)
	}
	return body
}

func (p crudPage) remove(t *testing.T, want int, id any) {
	t.Helper()
	status, body := p.call(t, p.pkg+".Delete", id)
	p.answer("deleting", body)
	if status != want {
		t.Fatalf("deleting %v: %d, want %d: %s", id, status, want, body)
	}
}

// The page of a users table: whatever its functions are asked for, no answer has a secret or a right, not even by the
// order of the rows or by what a search finds.
func TestCrudPageOfAUsersTable(t *testing.T) {
	a := newApp(t, nil)
	conn := a.database(t)
	secret := []string{"password", "password_hash", "remember_token", "api_token", "pin_hash", "auth_key", "stripe_key", "session_cookie", "two_factor_secret", "recovery_codes",
		"role", "is_admin", "permissions"}
	run(t, conn, "CREATE TABLE users (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, email TEXT, passwordHash TEXT, "+strings.Join(secret, " TEXT NOT NULL DEFAULT '', ")+" TEXT)")
	for i, name := range []string{"Ann", "Bob"} { // (in the order of the secrets Bob comes first)
		values := []string{"'" + name + "'", "'" + strings.ToLower(name) + "@shop.example'", "'S3CRET-" + name + "'"}
		for _, column := range secret {
			values = append(values, fmt.Sprintf("'S3CRET-%d-%s-%s'", 1-i, column, name))
		}
		run(t, conn, "INSERT INTO users (name, email, passwordHash, "+strings.Join(secret, ", ")+") VALUES ("+strings.Join(values, ", ")+")")
	}
	pkg, leftOut := makeCrud(t, a, conn, "User", "users")
	if len(leftOut) != len(secret)+1 {
		t.Errorf("left out: %v", leftOut)
	}
	a.build(t)
	for _, env := range []string{"development", "production"} {
		t.Run(env, func(t *testing.T) {
			p := crudPage{a.start(t, "LYN_ENV="+env, "APP_KEY="+strings.Repeat("k", 40)), pkg, nil}
			p.answer = func(what, body string) {
				t.Helper()
				for _, column := range append([]string{"S3CRET", "passwordHash"}, secret...) {
					if column == "role" && strings.HasPrefix(what, "/") {
						continue // (an attribute of HTML too)
					}
					if i := strings.Index(body, column); i >= 0 {
						t.Errorf("%s has %s: ...%s", what, column, body[max(0, i-100):min(len(body), i+100)])
					}
				}
			}
			for _, path := range []string{"/users", "/users?sort=password_hash&search=S3CRET", "/users.json", "/users/"} {
				_, header, body := p.ask(t, "GET", path, "", "Accept", "text/html, application/json")
				p.answer(path, body+fmt.Sprint(header))
			}
			for _, sort := range append([]string{"name", "id", "passwordHash", "id; DROP TABLE users", ""}, secret...) {
				rows := p.list(t, "", sort)
				if len(rows) != 2 || rows[0]["name"] != "Ann" {
					t.Errorf("sorted by %q: %v", sort, rows)
				}
				for _, row := range rows {
					if len(row) != 3 {
						t.Errorf("a row has %v", row)
					}
				}
			}
			for _, search := range []string{"S3CRET", "S3CRET-1", "%_%' OR 1=1 --"} {
				if rows := p.list(t, search, "id"); len(rows) != 0 {
					t.Errorf("searching for %q finds %v", search, rows)
				}
			}
			more := map[string]any{"id": 2, "name": "Bob", "email": "bob@shop.example"}
			for _, column := range append([]string{"passwordHash"}, secret...) {
				more[column] = "mine"
			}
			p.save(t, http.StatusOK, more)
			p.save(t, http.StatusOK, map[string]any{"id": 2, "name": "", "email": "nobody"})
			p.save(t, http.StatusConflict, map[string]any{"id": 99, "name": "Nobody"})
			p.remove(t, http.StatusConflict, 99)
			rows, err := conn.QueryRows(context.Background(), "SELECT * FROM users ORDER BY id")
			if err != nil || len(rows) != 2 {
				t.Fatal(rows, err)
			}
			for _, column := range append([]string{"passwordHash"}, secret...) {
				if !strings.HasPrefix(fmt.Sprint(rows[1][column]), "S3CRET") {
					t.Errorf("%s was changed to %v", column, rows[1][column])
				}
			}
		})
	}
}

// The page of a table that wasn't made for it: named like a word of SQL, with numbers a browser can't count to, blanks around
// a text, columns that must have a value and get one from the table, and rules that leave a row out.
func TestCrudPageOfAnUnusualTable(t *testing.T) {
	a := newApp(t, nil)
	conn := a.database(t)
	run(t, conn, `CREATE TABLE "order" (id INTEGER PRIMARY KEY, "group" TEXT, amount BIGINT, price DECIMAL(30,4), status TEXT NOT NULL DEFAULT 'draft',
		visits INTEGER NOT NULL DEFAULT 3, note TEXT NOT NULL DEFAULT '', due_on DATE NOT NULL DEFAULT '2026-01-02')`)
	const big = "9007199254740993" // 2^53 + 1
	run(t, conn, `INSERT INTO "order" (id, "group", amount, price) VALUES (`+big+`, '  a  ', `+big+`, 0.1)`)
	run(t, conn, `INSERT INTO "order" (id, "group") VALUES (9007199254740992, 'its neighbour')`)
	run(t, conn, `CREATE TRIGGER no_new BEFORE INSERT ON "order" WHEN NEW."group" = 'refuse' BEGIN SELECT RAISE(IGNORE); END`)
	run(t, conn, `CREATE TRIGGER no_change BEFORE UPDATE ON "order" WHEN NEW."group" = 'refuse' BEGIN SELECT RAISE(IGNORE); END`)
	run(t, conn, `CREATE TRIGGER no_delete BEFORE DELETE ON "order" WHEN OLD."group" = 'keep' BEGIN SELECT RAISE(IGNORE); END`)
	pkg, _ := makeCrud(t, a, conn, "Order", "order")
	a.build(t)
	p := crudPage{a.start(t), pkg, func(string, string) {}}
	if status, _, page := p.ask(t, "GET", "/order", ""); status != http.StatusOK || !strings.Contains(page, big) {
		t.Fatalf("%d %s", status, page)
	}
	stored := func(id any) string {
		t.Helper()
		rows, err := conn.QueryRows(context.Background(), `SELECT "group", amount, price, status, visits, note, due_on FROM "order" WHERE id = ?`, id)
		if err != nil || len(rows) != 1 {
			t.Fatal(rows, err)
		}
		r := rows[0]
		return fmt.Sprintf("%q %v %v %v %v %q %.10v", r["group"], r["amount"], r["price"], r["status"], r["visits"], r["note"], r["due_on"])
	}
	// A row that is saved as it came stays as it was
	rows := p.list(t, "", "id")
	if len(rows) != 2 {
		t.Fatal(rows)
	}
	before := stored(big)
	rows[1]["id"] = big // (as the browser sends it: an integer beyond 2^53 is a string there)
	p.save(t, http.StatusOK, rows[1])
	if after := stored(big); after != before || !strings.Contains(before, `"  a  " `+big) {
		t.Errorf("saved without a change: %s, before %s", after, before)
	}
	// What the table fills in itself may stay empty in a new row, and can't be emptied later
	p.save(t, http.StatusOK, map[string]any{"id": 0, "group": "new"})
	id := fmt.Sprint(9007199254740994)
	if got := stored(id); got != `"new" <nil> <nil> draft 3 "" 2026-01-02` {
		t.Errorf("a new row: %s", got)
	}
	if body := p.save(t, http.StatusOK, map[string]any{"id": id, "group": "new", "status": "", "visits": "", "due_on": "2026-02-03"}); !strings.Contains(body, `"visits"`) {
		t.Errorf("emptied: %s", body)
	}
	p.save(t, http.StatusOK, map[string]any{"id": id, "group": "new", "status": "", "visits": "4", "due_on": "2026-02-03", "price": "12.5"})
	if got := stored(id); got != `"new" <nil> 12.5  4 "" 2026-02-03` {
		t.Errorf("changed: %s", got)
	}
	// A number too large for the table is named; nothing the database left out is told as saved
	if body := p.save(t, http.StatusOK, map[string]any{"id": id, "amount": "9223372036854775808", "visits": "1", "due_on": "2026-02-03"}); !strings.Contains(body, `"amount"`) {
		t.Errorf("a number too large: %s", body)
	}
	p.save(t, http.StatusConflict, map[string]any{"id": 0, "group": "refuse"})
	p.save(t, http.StatusConflict, map[string]any{"id": id, "group": "refuse", "visits": "5", "due_on": "2026-02-03"})
	p.save(t, http.StatusOK, map[string]any{"id": id, "group": "keep", "visits": "5", "due_on": "2026-02-03"})
	p.remove(t, http.StatusConflict, id)
	p.remove(t, http.StatusOK, big)
	p.remove(t, http.StatusConflict, big)
	if rows := p.list(t, "", "id"); len(rows) != 2 || rows[0]["group"] != "its neighbour" || rows[1]["visits"] != "5" {
		t.Errorf("left: %v", rows)
	}
}

// What a generated page sends for a number is text, so that it keeps its digits: each database takes it.
func TestNumbersSentAsText(t *testing.T) {
	forEachEngine(t, func(t *testing.T, e engine) {
		ctx := context.Background()
		conn := e.open(t)
		reset(t, conn, "it_prices")
		t.Cleanup(func() { reset(t, conn, "it_prices") })
		if err := conn.CreateTable(ctx, "it_prices", func(t *db.TableBlueprint) { t.ID(); t.Decimal("price", 30, 4); t.Float("weight") }); err != nil {
			t.Fatal(err)
		}
		const price = "12345678901234567890.1200"
		if _, err := conn.Table("it_prices").Insert(ctx, map[string]any{"price": price, "weight": "1.5"}); err != nil {
			t.Fatal(err)
		}
		res, err := conn.Table("it_prices").WhereEq("id", 1).Update(ctx, map[string]any{"price": price, "weight": "2.5e0"})
		if err != nil {
			t.Fatal(err)
		}
		if n, err := res.RowsAffected(); n != 1 || err != nil {
			t.Errorf("changed %d rows (%v)", n, err)
		}
		row, err := conn.Table("it_prices").First(ctx)
		if err != nil || fmt.Sprint(row["price"]) != price || fmt.Sprint(row["weight"]) != "2.5" {
			t.Errorf("%v %v", row, err)
		}
	})
}
