package integration

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/db"
)

type itTag struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}
type itComment struct {
	ID     int64   `json:"id"`
	PostID int64   `json:"post_id"`
	Body   string  `json:"body"`
	Author *itUser `json:"author,omitempty"`
}
type itUser struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Password string `json:"password"`
}
type itPost struct {
	ID        int64          `json:"id"`
	UserID    *int64         `json:"user_id"`
	Title     string         `json:"title"`
	Price     float64        `json:"price"`
	Live      bool           `json:"live"`
	Meta      map[string]int `json:"meta"`
	ShownAt   *time.Time     `json:"shown_at"`
	UpdatedAt *time.Time     `json:"updated_at"`
	Author    *itUser        `json:"author"`
	Comments  []itComment    `json:"comments"`
	Tags      []*itTag       `json:"tags"`
}

// TestRepoRelationsAndDirtyTracking declares every kind of relation, loads them, and saves only what changed.
func TestRepoRelationsAndDirtyTracking(t *testing.T) {
	forEachEngine(t, func(t *testing.T, e engine) {
		conn := e.open(t)
		reset(t, conn, "it_posts", "it_users", "it_comments", "it_tags", "it_post_tags")
		ctx := ctxT(t, time.Minute)
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		must(conn.CreateTable(ctx, "it_users", func(t *db.TableBlueprint) { t.ID(); t.String("name"); t.String("password") }))
		must(conn.CreateTable(ctx, "it_posts", func(t *db.TableBlueprint) {
			t.ID()
			t.BigInteger("user_id").SetNullable()
			t.String("title")
			t.Decimal("price", 10, 2)
			t.Boolean("live")
			t.JSON("meta").SetNullable()
			t.Timestamp("shown_at").SetNullable()
			t.Timestamps()
		}))
		must(conn.CreateTable(ctx, "it_comments", func(t *db.TableBlueprint) {
			t.ID()
			t.BigInteger("post_id")
			t.BigInteger("user_id")
			t.String("body")
			t.Timestamp("deleted_at").SetNullable()
		}))
		must(conn.CreateTable(ctx, "it_tags", func(t *db.TableBlueprint) { t.ID(); t.String("name") }))
		must(conn.CreateTable(ctx, "it_post_tags", func(t *db.TableBlueprint) { t.BigInteger("post_id"); t.BigInteger("tag_id") }))
		insert := func(table string, rows ...map[string]any) {
			t.Helper()
			for _, row := range rows {
				_, err := conn.Table(table).Insert(ctx, row)
				must(err)
			}
		}
		insert("it_users", map[string]any{"name": "Ann", "password": "x"}, map[string]any{"name": "Bo", "password": "y"})
		insert("it_tags", map[string]any{"name": "go"}, map[string]any{"name": "web"})
		insert("it_post_tags", map[string]any{"post_id": 1, "tag_id": 2}, map[string]any{"post_id": 1, "tag_id": 1}, map[string]any{"post_id": 2, "tag_id": 2})

		users := db.NewRepo[itUser](conn, "it_users")
		users.Hidden = []string{"password"}
		comments := db.NewRepo[itComment](conn, "it_comments").BelongsTo("Author", users, "user_id")
		comments.SoftDeletes = true
		posts := db.NewRepo[itPost](conn, "it_posts").
			BelongsTo("Author", users, "user_id").
			HasMany("Comments", comments, "post_id").
			BelongsToMany("Tags", db.NewRepo[itTag](conn, "it_tags"), "it_post_tags", "post_id", "tag_id")
		posts.Fillable = []string{"title", "price", "live", "meta", "shown_at", "user_id"}

		for _, p := range []map[string]any{
			{"title": "One", "price": 9.5, "live": true, "user_id": 1, "meta": `{"views":1}`},
			{"title": "Two", "price": 1, "live": false, "user_id": 1},
			{"title": "Three", "price": 2, "live": false, "user_id": nil},
		} {
			_, err := posts.Create(ctx, p)
			must(err)
		}
		insert("it_comments",
			map[string]any{"post_id": 1, "user_id": 2, "body": "first"},
			map[string]any{"post_id": 1, "user_id": 1, "body": "second"},
			map[string]any{"post_id": 1, "user_id": 1, "body": "gone", "deleted_at": conn.TimeValue(time.Now())})

		queries := 0
		remove := conn.AddQueryHook(func(db.QueryLogEntry) { queries++ })
		all, err := posts.With("Author", "Tags", "Comments.Author").OrderBy("id", "asc").All(ctx)
		remove()
		must(err)
		if queries != 6 { // posts, users, pivot, tags, comments, their users
			t.Errorf("%d queries", queries)
		}
		one, two, three := all[0], all[1], all[2]
		if one.Author == nil || one.Author.Name != "Ann" || one.Author.Password != "" || two.Author == nil || three.Author != nil {
			t.Errorf("authors: %+v %+v %+v", one.Author, two.Author, three.Author)
		}
		if one.Author == two.Author {
			t.Error("two posts share one author value")
		}
		if len(one.Comments) != 2 || one.Comments[0].Body != "first" || one.Comments[0].Author == nil || one.Comments[0].Author.Name != "Bo" {
			t.Errorf("comments: %+v", one.Comments)
		}
		if two.Comments == nil || len(two.Comments) != 0 {
			t.Errorf("no comments must be an empty list: %#v", two.Comments)
		}
		if len(one.Tags) != 2 || one.Tags[0].Name != "go" || len(two.Tags) != 1 || len(three.Tags) != 0 {
			t.Errorf("tags: %v %v %v", one.Tags, two.Tags, three.Tags)
		}
		if !one.Live || two.Live || one.Price != 9.5 || one.Meta["views"] != 1 {
			t.Errorf("columns: %+v", one)
		}
		if p, ok, err := posts.With("Comments").Find(ctx, 1); err != nil || !ok || len(p.Comments) != 2 {
			t.Errorf("find: %+v %v %v", p, ok, err)
		}
		if n, err := posts.Query().WhereGroup(func(q *db.Query) *db.Query {
			return q.WhereEq("title", "One").OrWhere("title", "=", "Two")
		}).WhereEq("user_id", 1).Count(ctx); err != nil || n != 2 {
			t.Errorf("count: %d %v", n, err)
		}
		if _, err := posts.With("Coments").All(ctx); err == nil || !strings.Contains(err.Error(), `no relation "Coments"`) {
			t.Errorf("a misspelled relation: %v", err)
		}

		// Dirty tracking
		p, err := posts.Edit(ctx, 1)
		must(err)
		if p.IsDirty() {
			t.Errorf("just read, and dirty: %v", p.Dirty())
		}
		var writes []string
		remove = conn.AddQueryHook(func(q db.QueryLogEntry) {
			if strings.HasPrefix(q.SQL, "UPDATE") {
				writes = append(writes, q.SQL)
			}
		})
		defer remove()
		must(p.Save(ctx))
		if len(writes) != 0 {
			t.Errorf("a clean record was written: %v", writes)
		}
		shown := time.Date(2026, 12, 18, 9, 30, 0, 0, time.UTC)
		p.Value.Title = "One!"
		p.Value.Meta["views"] = 2
		p.Value.ShownAt = &shown
		p.Value.Live = false
		p.Value.UserID = nil
		if got := strings.Join(p.Dirty(), " "); got != "live meta shown_at title user_id" {
			t.Errorf("dirty: %s", got)
		}
		if !p.IsDirty("title") || p.IsDirty("price") || p.Original().Title != "One" {
			t.Error("IsDirty or Original is wrong")
		}
		// a change another request made to a column this one didn't touch stays
		_, err = conn.Table("it_posts").WhereEq("id", 1).Update(ctx, map[string]any{"price": 12})
		must(err)
		writes = nil
		must(p.Save(ctx))
		if len(writes) != 1 || strings.Contains(writes[0], "price") {
			t.Errorf("update: %v", writes)
		}
		if p.IsDirty() || p.Value.Price != 12 {
			t.Errorf("after saving: %v, price %v", p.Dirty(), p.Value.Price)
		}
		got, err := posts.FindOrFail(ctx, 1)
		must(err)
		if got.Title != "One!" || got.Meta["views"] != 2 || got.Live || got.UserID != nil || got.Price != 12 || got.ShownAt == nil || !got.ShownAt.Equal(shown) {
			t.Errorf("saved: %+v (shown %v)", got, got.ShownAt)
		}

		u, err := users.Edit(ctx, 1)
		must(err)
		users.Fillable = []string{"name"}
		u.Value.Password = "stolen" // Hidden: not read, so not tracked
		if u.IsDirty() {
			t.Error("a hidden column is tracked")
		}
		guarded := db.NewRepo[itUser](conn, "it_users")
		guarded.Guarded = []string{"password"}
		g, err := guarded.Edit(ctx, 1)
		must(err)
		g.Value.Name, g.Value.Password = "New", "stolen"
		if err := g.Save(ctx); !errors.Is(err, db.ErrMassAssignment) || !strings.Contains(fmt.Sprint(err), "password") {
			t.Errorf("a guarded column: %v", err)
		}
		if row, _ := conn.Table("it_users").WhereEq("id", 1).First(ctx); fmt.Sprint(row["name"]) != "Ann" {
			t.Errorf("half of a refused save was written: %v", row)
		}
		var rpc *lyn.RpcError
		if _, err := posts.Edit(ctx, 99); !errors.As(err, &rpc) || rpc.Status != http.StatusNotFound {
			t.Errorf("a record that isn't there: %v", err)
		}
	})
}
