// This program made database.sql, with Lyn Go v0.10.1: the tables of an app that ran with that release, with accounts,
// roles, a session, jobs, live events and the rest in them. TestDatabaseOfV0101 (integration/upgrade_test.go) goes on
// with it. To make another one, run it in a module that requires that release and modernc.org/sqlite:
//
//	go run . app.sqlite > database.sql
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/cache"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/live"
	"github.com/lynjsx/lyn-go/src/notify"
	"github.com/lynjsx/lyn-go/src/queue"
	"github.com/lynjsx/lyn-go/src/workflow"
)

type job struct {
	N int `json:"n"`
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func main() {
	ctx := context.Background()
	file := os.Args[1]
	conn, err := db.Connect("sqlite", file)
	must(err)
	_, err = conn.Exec(ctx, `CREATE TABLE users (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, email TEXT NOT NULL UNIQUE, password_hash TEXT NOT NULL, role TEXT NOT NULL DEFAULT 'user')`)
	must(err)
	users := auth.NewMemoryUserProvider()
	for i, n := range []string{"ann", "bob", "cid"} {
		h, err := auth.HashPassword(n + "-password")
		must(err)
		role := "user"
		if i == 0 {
			role = "admin"
		}
		_, err = conn.Exec(ctx, "INSERT INTO users (name, email, password_hash, role) VALUES (?, ?, ?, ?)", n, n+"@shop.example", h, role)
		must(err)
		users.Add(&auth.User{ID: fmt.Sprint(i + 1), Name: n, Email: n + "@shop.example", PasswordHash: h, Role: role})
	}
	editor, err := auth.CreateRole(ctx, "Editor", "editor", "Writes", []string{"posts.write", "posts.read"})
	must(err)
	_, err = auth.CreateRole(ctx, "Reader", "reader", "", []string{"posts.read"}, true)
	must(err)
	_, err = auth.CreateUserGroup(ctx, "Press", "press", "", []int64{editor.ID}, []string{"2"})
	must(err)
	_, err = auth.SetUserRoles(ctx, "3", []int64{editor.ID + 1})
	must(err)
	must(auth.DefinePermission("posts.write", "Write posts", "Posts", ""))

	m := auth.NewManager(users)
	m.Sessions.Backend = cache.NewDatabaseStore(conn)
	r := httptest.NewRequest("POST", "http://shop.example/login", nil)
	w := httptest.NewRecorder()
	if _, err := m.Attempt(w, r, "bob@shop.example", "bob-password"); err != nil {
		must(err)
	}
	for _, c := range w.Result().Cookies() {
		if strings.Contains(c.Name, "session") {
			fmt.Println("-- cookie", c.Name, c.Value)
		}
	}
	must(cache.NewDatabaseStore(conn).Put(ctx, "greeting", []byte("hello"), 0))

	q := queue.NewManager(queue.NewDatabaseDriver(conn))
	queue.RegisterOn(q, "shop.pack", func(ctx context.Context, j job) error {
		if j.N == 1 {
			return errors.New("no box")
		}
		return nil
	})
	_, err = q.Dispatch(ctx, job{1}, queue.WithMaxTries(1))
	must(err)
	_, err = q.ProcessNext(ctx, "default")
	fmt.Println("-- failed", err)
	for i := 2; i <= 3; i++ {
		_, err = q.Dispatch(ctx, job{i}, queue.WithUniqueKey(fmt.Sprint("pack-", i)))
		must(err)
	}
	_, err = q.Dispatch(ctx, job{4}, queue.WithDelay(-time.Second), queue.OnQueue("mail"))
	must(err)

	tr := live.NewDatabaseTransport(conn)
	for i := 1; i <= 3; i++ {
		_, err = tr.Publish(ctx, "orders", "change", map[string]any{"n": i})
		must(err)
	}
	must((&notify.Dispatcher{DB: conn}).Send(ctx, notify.Recipient{UserID: "2"}, notify.Notification{Type: "note", Title: "Hi", Channels: []string{"database"}}))
	e := workflow.NewEngine(workflow.NewDatabaseJournal(conn))
	workflow.RegisterOn(e, "shop.order", func(wf *workflow.Run, n int) error {
		if _, err := workflow.Step(wf, "pay", func(context.Context) (string, error) { return "paid", nil }); err != nil {
			return err
		}
		return wf.Sleep("wait", 24*time.Hour)
	})
	st, err := e.Start(ctx, "shop.order", 7)
	fmt.Println("-- run", err)
	if st != nil {
		fmt.Println("-- run", st.ID, st.Status)
	}
	must(os.WriteFile("0001_notes.up.sql", []byte("CREATE TABLE notes (id INTEGER PRIMARY KEY AUTOINCREMENT, text TEXT);\n"), 0o644))
	_, err = db.NewMigrator(conn, ".").Migrate(ctx)
	must(err)

	rows, err := conn.QueryRows(ctx, "SELECT name, sql FROM sqlite_master WHERE sql IS NOT NULL ORDER BY rowid")
	must(err)
	for _, r := range rows {
		if n := fmt.Sprint(r["name"]); strings.HasPrefix(n, "sqlite_") {
			continue
		}
		fmt.Println(strings.Join(strings.Fields(fmt.Sprint(r["sql"])), " ") + ";")
	}
	tables, err := conn.Tables(ctx)
	must(err)
	for _, t := range tables {
		rows, err := conn.QueryRows(ctx, "SELECT * FROM "+t+" ORDER BY rowid")
		must(err)
		for _, r := range rows {
			var cols, vals []string
			for c := range r {
				cols = append(cols, c)
			}
			sort.Strings(cols)
			for _, c := range cols {
				switch v := r[c].(type) {
				case nil:
					vals = append(vals, "NULL")
				case string:
					vals = append(vals, "'"+strings.ReplaceAll(v, "'", "''")+"'")
				default:
					b, _ := json.Marshal(v)
					vals = append(vals, string(b))
				}
			}
			fmt.Printf("INSERT INTO %s (%s) VALUES (%s);\n", t, strings.Join(cols, ", "), strings.Join(vals, ", "))
		}
	}
}
