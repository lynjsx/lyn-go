package db_test

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/db"
)

type relAuthor struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}
type relTag struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}
type relPost struct {
	ID       int64      `json:"id"`
	AuthorID *int64     `json:"author_id"`
	Author   *relAuthor `json:"author"`
	Tags     []*relTag  `json:"tags"`
}
type relShelf struct {
	ID    int64     `json:"id"`
	Posts []relPost `json:"posts"`
}

// blog answers the queries of the relations between shelves, posts, authors and tags.
func blog(t *testing.T, fail string) (*db.Repo[relShelf], *db.Repo[relPost], *mockInstance) {
	t.Helper()
	conn, mock := newMockConn(t, "lynmock_mysql")
	mock.onQuery = func(q string, args []any) (driver.Rows, error) {
		if fail != "" && strings.Contains(q, fail) {
			return nil, errors.New("gone away")
		}
		switch {
		case strings.Contains(q, "FROM `shelves`"):
			return newMockRows([]string{"id"}, [][]driver.Value{{int64(1)}, {int64(2)}}, nil), nil
		case strings.Contains(q, "FROM `posts`"):
			// (post 3 has no author, post 4 one that was deleted)
			return newMockRows([]string{"id", "author_id", "shelf_id"}, [][]driver.Value{{int64(1), int64(7), int64(1)}, {int64(2), []byte("7"), int64(1)}, {int64(3), nil, int64(1)}, {int64(4), int64(99), int64(1)}}, nil), nil
		case strings.Contains(q, "FROM `authors`"):
			return newMockRows([]string{"id", "name"}, [][]driver.Value{{int64(7), []byte("Zoë 😀")}}, nil), nil
		case strings.Contains(q, "FROM `post_tag`"):
			return newMockRows([]string{"post_id", "tag_id"}, [][]driver.Value{{int64(1), []byte("b")}, {int64(1), []byte("a")}, {int64(1), []byte("a")}, {int64(2), []byte("a")}, {int64(4), []byte("gone")}}, nil), nil
		case strings.Contains(q, "FROM `tags`"):
			return newMockRows([]string{"id", "label"}, [][]driver.Value{{[]byte("a"), []byte("First")}, {[]byte("b"), []byte("Second")}}, nil), nil
		}
		return nil, fmt.Errorf("unexpected: %s", q)
	}
	authors, tags := db.NewRepo[relAuthor](conn, "authors"), db.NewRepo[relTag](conn, "tags")
	tags.PrimaryKey = "id"
	posts := db.NewRepo[relPost](conn, "posts")
	posts.BelongsTo("Author", authors, "author_id").BelongsToMany("Tags", tags, "post_tag", "post_id", "tag_id")
	shelves := db.NewRepo[relShelf](conn, "shelves").HasMany("Posts", posts, "shelf_id")
	return shelves, posts, mock
}

func TestRelationsThroughAPivotTableAndNested(t *testing.T) {
	ctx := context.Background()
	shelves, posts, mock := blog(t, "")
	list, err := posts.With("Author", "Tags").All(ctx)
	if err != nil || len(list) != 4 {
		t.Fatal(len(list), err)
	}
	if list[0].Author == nil || list[0].Author.Name != "Zoë 😀" || list[1].Author == nil || list[2].Author != nil || list[3].Author != nil {
		t.Errorf("authors: %+v", list)
	}
	// Each record has a copy of its own of what they share
	list[0].Author.Name = "changed"
	if list[1].Author.Name != "Zoë 😀" {
		t.Error("two posts share one author")
	}
	labels := func(p relPost) (s string) {
		for _, tag := range p.Tags {
			s += tag.Label + " "
		}
		return s
	}
	if labels(list[0]) != "First Second " || labels(list[1]) != "First " || labels(list[3]) != "" {
		t.Errorf("tags: %q %q %q", labels(list[0]), labels(list[1]), labels(list[3]))
	}
	if b, _ := json.Marshal(list[2]); !strings.Contains(string(b), `"tags":[]`) {
		t.Errorf("no tags must be [], not null: %s", b)
	}
	// Three queries for two relations, however many posts there are
	mock.reset()
	if _, err := posts.With("Author", "Tags").All(ctx); err != nil || len(mock.recorded()) != 4 {
		t.Errorf("%d queries, %v", len(mock.recorded()), err)
	}

	// Relations of relations
	deep, err := shelves.With("Posts.Author", "Posts.Tags").All(ctx)
	if err != nil || len(deep) != 2 || len(deep[0].Posts) != 4 || deep[0].Posts[0].Author == nil || len(deep[0].Posts[0].Tags) != 2 || len(deep[1].Posts) != 0 || deep[1].Posts == nil {
		t.Errorf("%+v %v", deep, err)
	}
}

func TestRelationMistakesAndFailures(t *testing.T) {
	ctx := context.Background()
	shelves, posts, mock := blog(t, "")
	for want, with := range map[string]string{
		`posts has no relation "Comments" (it has: Author, Tags)`: "Posts.Comments",
		`shelves has no relation "posts" (it has: Posts)`:         "posts",
	} {
		if _, err := shelves.With(with).All(ctx); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", with, err)
		}
	}
	mock.onQuery = func(q string, _ []any) (driver.Rows, error) {
		return newMockRows([]string{"id"}, [][]driver.Value{{int64(1)}}, nil), nil
	}
	if _, err := posts.With("Author").All(ctx); err == nil || !strings.Contains(err.Error(), "relation Author of posts: there is no column author_id") {
		t.Errorf("a column that isn't there: %v", err)
	}
	if _, err := posts.With("Tags").All(ctx); err == nil || !strings.Contains(err.Error(), "relation Tags of posts: there is no column tag_id") {
		t.Errorf("a pivot column that isn't there: %v", err)
	}
	for _, table := range []string{"posts", "authors", "post_tag", "`tags`"} {
		_, posts, _ := blog(t, table)
		if _, err := posts.With("Author", "Tags").All(ctx); err == nil || !strings.Contains(err.Error(), "gone away") {
			t.Errorf("without %s: %v", table, err)
		}
		if _, ok, err := posts.With("Author", "Tags").First(ctx); ok || err == nil {
			t.Errorf("First without %s: %v %v", table, ok, err)
		}
	}
}

// The conditions of a query with relations reach the database as they are given, and each step is a new query.
func TestRepoQueryConditions(t *testing.T) {
	ctx := context.Background()
	_, posts, mock := blog(t, "")
	base := posts.With("Author")
	q := base.With("Tags").Where("id", ">", 1).WhereIn("author_id", []any{7, 8}).WhereGroup(func(q *db.Query) *db.Query {
		return q.WhereEq("id", 1).OrWhere("id", "=", 2)
	}).OrderBy("id", "desc").Limit(5).Offset(10)
	if _, err := q.All(ctx); err != nil {
		t.Fatal(err)
	}
	got := mock.recorded()[0]
	if want := "SELECT * FROM `posts` WHERE `id` > ? AND `author_id` IN (?, ?) AND (`id` = ? OR `id` = ?) ORDER BY `id` DESC LIMIT 5 OFFSET 10"; got.Query != want {
		t.Errorf("%s", got.Query)
	}
	if fmt.Sprint(got.Args) != "[1 7 8 1 2]" {
		t.Errorf("%v", got.Args)
	}
	mock.reset()
	if _, _, err := base.Find(ctx, 3); err != nil {
		t.Fatal(err)
	}
	if got := mock.recorded()[0]; strings.Contains(got.Query, "`id` >") || !strings.Contains(got.Query, "WHERE `id` = ?") {
		t.Errorf("the first query changed the second: %s", got.Query)
	}
	mock.onQuery = func(q string, _ []any) (driver.Rows, error) {
		if !strings.Contains(q, "COUNT(") {
			return newMockRows([]string{"id"}, nil, nil), nil
		}
		return newMockRows([]string{"cnt"}, [][]driver.Value{{[]byte("4000000000")}}, nil), nil
	}
	if n, err := base.Count(ctx); err != nil || n != 4000000000 {
		t.Errorf("count: %d %v", n, err)
	}
	if _, ok, err := base.Find(ctx, 3); ok || err != nil {
		t.Errorf("a post that isn't there: %v %v", ok, err)
	}
}

type relEverything struct {
	ID    uint64            `json:"id"`
	On    bool              `json:"on"`
	Count uint8             `json:"count"`
	Ratio *float64          `json:"ratio"`
	At    time.Time         `json:"at"`
	Raw   json.RawMessage   `json:"raw"`
	Blob  []byte            `json:"blob"`
	Tags  []string          `json:"tags"`
	Meta  map[string]string `json:"meta"`
	Any   any               `json:"any"`
	Note  *string           `json:"note"`
}

// Every kind of field is written as something a driver takes, and only what changed.
func TestTrackedWritesEveryKindOfField(t *testing.T) {
	ctx := context.Background()
	conn, mock := newMockConn(t, "lynmock_mysql")
	columns := []string{"id", "on", "count", "ratio", "at", "raw", "blob", "tags", "meta", "any", "note"}
	row := []driver.Value{int64(1), int64(0), int64(3), []byte("0.5"), []byte("2026-12-18"), []byte(`{"a":1}`), []byte("AP8=\x00\xff"), []byte(`["x"]`), []byte(`{"k":"v"}`), []byte("text"), nil}
	mock.onQuery = func(string, []any) (driver.Rows, error) { return newMockRows(columns, [][]driver.Value{row}, nil), nil }
	repo := db.NewRepo[relEverything](conn, "things")
	repo.Fillable, repo.Timestamps = columns[1:], false
	e, err := repo.Edit(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	v := &e.Value
	if v.On || v.Count != 3 || *v.Ratio != 0.5 || v.At.Day() != 18 || string(v.Raw) != `{"a":1}` || len(v.Tags) != 1 || v.Meta["k"] != "v" || string(v.Blob) != "AP8=\x00\xff" || v.Any != "text" || v.Note != nil {
		t.Errorf("read as %+v", v)
	}
	if e.IsDirty() || e.Original().Count != 3 {
		t.Errorf("dirty at once: %v", e.Dirty())
	}
	v.At = v.At.In(time.FixedZone("here", 3600)) // the same moment
	if e.IsDirty("at") {
		t.Error("the same moment in another zone counts as a change")
	}

	note, ratio := "it's \"quoted\" 😀\n", 1.25
	v.On, v.Count, v.Ratio, v.At, v.Raw = true, 4, &ratio, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), json.RawMessage(`[1]`)
	v.Blob, v.Tags, v.Meta, v.Any, v.Note = []byte{0, 255}, nil, nil, nil, &note
	if !e.IsDirty("tags", "nobody") || e.IsDirty("id") || len(e.Dirty()) != 10 {
		t.Errorf("dirty: %v", e.Dirty())
	}
	written := map[string]any{}
	mock.onExec = func(q string, args []any) (driver.Result, error) {
		set, _, _ := strings.Cut(strings.SplitN(q, " SET ", 2)[1], " WHERE ")
		n := 0
		for _, part := range strings.Split(set, ", ") {
			name, val, _ := strings.Cut(part, " = ")
			if val == "NULL" {
				written[strings.Trim(name, "`")] = nil
				continue
			}
			written[strings.Trim(name, "`")] = args[n]
			n++
		}
		return mockResult{rowsAffected: 1}, nil
	}
	if err := e.Save(ctx); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"on": true, "count": int64(4), "ratio": 1.25, "at": "2026-01-02 03:04:05", "raw": "[1]", "blob": []byte{0, 255}, "tags": nil, "meta": nil, "any": nil, "note": note}
	if fmt.Sprint(written) != fmt.Sprint(want) {
		t.Errorf("wrote %v\nwant  %v", written, want)
	}

	// The record is gone, or the database is
	mock.onQuery = func(string, []any) (driver.Rows, error) { return newMockRows(columns, nil, nil), nil }
	var rpc *lyn.RpcError
	if _, err := repo.Edit(ctx, 1); !errors.As(err, &rpc) || rpc.Status != 404 {
		t.Errorf("a record that is gone: %v", err)
	}
	mock.onExec = func(string, []any) (driver.Result, error) { return nil, errors.New("read-only") }
	e.Value.On = !e.Value.On
	if err := e.Save(ctx); err == nil || !strings.Contains(err.Error(), "read-only") || !e.IsDirty("on") {
		t.Errorf("a write that failed: %v %v", err, e.Dirty())
	}
}
