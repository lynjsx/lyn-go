package db_test

import (
	"context"
	"database/sql/driver"
	"errors"
	"math"
	"net/http"
	"strings"
	"testing"

	"github.com/lyn-framework/lyn-go/lyn"
	"github.com/lyn-framework/lyn-go/src/db"
)

func TestRepoCRUDFillableHiddenSoftDeletesAndErrors(t *testing.T) {
	// Register default connection so nil-Conn Repo fallback is also tested.
	defConn, defMock := newMockConn(t, "lynmock_sqlite")
	ctx := context.Background()

	type User struct {
		ID           int64  `json:"id"`
		Name         string `json:"name"`
		PasswordHash string `json:"password_hash"`
	}

	// Repo with nil Conn uses Default()
	nilConnRepo := &db.Repo[User]{
		TableName:   "users",
		PrimaryKey:  "id",
		Fillable:    []string{"name"},
		Hidden:      []string{"password_hash"},
		Timestamps:  true,
		SoftDeletes: true,
	}

	// All() success with Hidden stripping and SoftDeletes WHERE deleted_at IS NULL
	defMock.reset()
	defMock.onQuery = func(string, []any) (driver.Rows, error) {
		return newMockRows(
			[]string{"id", "name", "password_hash"},
			[][]driver.Value{
				{int64(1), "Ada", "secret-hash"},
				{int64(2), "Grace", "another-hash"},
			},
			nil,
		), nil
	}
	users, err := nilConnRepo.All(ctx)
	if err != nil || len(users) != 2 {
		t.Fatalf("All failed: %+v err=%v", users, err)
	}
	if users[0].Name != "Ada" || users[0].PasswordHash != "" {
		t.Fatalf("expected Hidden field stripped, got %+v", users[0])
	}
	if rec := defMock.recorded(); len(rec) != 1 || !strings.Contains(rec[0].Query, `"deleted_at" IS NULL`) {
		t.Fatalf("expected SoftDeletes filter in All query, got %+v", rec)
	}

	// All() query error
	defMock.onQuery = func(string, []any) (driver.Rows, error) {
		return nil, errors.New("all query boom")
	}
	if _, err := nilConnRepo.All(ctx); err == nil {
		t.Fatal("expected All query error")
	}

	// All() decode error (string in int64 field)
	defMock.onQuery = func(string, []any) (driver.Rows, error) {
		return newMockRows([]string{"id", "name"}, [][]driver.Value{{"not-an-int", "Ada"}}, nil), nil
	}
	if _, err := nilConnRepo.All(ctx); err == nil {
		t.Fatal("expected All decode error")
	}

	// Find & FindOrFail: found, not found, query error, decode error
	repo := db.NewRepo[User](defConn, "users")
	repo.Hidden = []string{"password_hash"}

	defMock.onQuery = func(string, []any) (driver.Rows, error) {
		return newMockRows([]string{"id", "name", "password_hash"}, [][]driver.Value{{int64(5), "Linus", "hash"}}, nil), nil
	}
	u, ok, err := repo.Find(ctx, 5)
	if err != nil || !ok || u.ID != 5 || u.Name != "Linus" || u.PasswordHash != "" {
		t.Fatalf("unexpected Find result: %+v ok=%v err=%v", u, ok, err)
	}
	u2, err := repo.FindOrFail(ctx, 5)
	if err != nil || u2.ID != 5 {
		t.Fatalf("unexpected FindOrFail found result: %+v err=%v", u2, err)
	}

	// Find not found -> FindOrFail 404
	defMock.onQuery = func(string, []any) (driver.Rows, error) {
		return newMockRows([]string{"id"}, nil, nil), nil
	}
	_, ok, err = repo.Find(ctx, 999)
	if err != nil || ok {
		t.Fatalf("expected not found, got ok=%v err=%v", ok, err)
	}
	_, err = repo.FindOrFail(ctx, 999)
	var rpcErr *lyn.RpcError
	if !errors.As(err, &rpcErr) || rpcErr.Status != http.StatusNotFound {
		t.Fatalf("expected 404 RpcError, got %v", err)
	}

	// Find query error -> propagated by FindOrFail
	defMock.onQuery = func(string, []any) (driver.Rows, error) {
		return nil, errors.New("find query boom")
	}
	if _, err := repo.FindOrFail(ctx, 1); err == nil || !strings.Contains(err.Error(), "find query boom") {
		t.Fatalf("expected propagated Find error, got %v", err)
	}

	// Find decode error (unmarshal) and marshal error (NaN float)
	defMock.onQuery = func(string, []any) (driver.Rows, error) {
		return newMockRows([]string{"id"}, [][]driver.Value{{"bad-int"}}, nil), nil
	}
	if _, _, err := repo.Find(ctx, 1); err == nil {
		t.Fatal("expected Find decode error")
	}
	defMock.onQuery = func(string, []any) (driver.Rows, error) {
		return newMockRows([]string{"id", "score"}, [][]driver.Value{{int64(1), math.NaN()}}, nil), nil
	}
	if _, _, err := repo.Find(ctx, 1); err == nil {
		t.Fatal("expected Find marshal error on NaN")
	}

	// Create with Fillable + Timestamps (auto-populated)
	defMock.reset()
	defMock.onExec = func(string, []any) (driver.Result, error) {
		return mockResult{lastID: 42, rowsAffected: 1}, nil
	}
	id, err := nilConnRepo.Create(ctx, map[string]any{
		"name":     "Ada",
		"is_admin": true, // must be filtered out by Fillable
	})
	if err != nil || id != 42 {
		t.Fatalf("Create failed: id=%d err=%v", id, err)
	}
	rec := defMock.recorded()
	if len(rec) != 1 || strings.Contains(rec[0].Query, "is_admin") || !strings.Contains(rec[0].Query, "created_at") || !strings.Contains(rec[0].Query, "updated_at") {
		t.Fatalf("unexpected Create SQL with Fillable/Timestamps: %+v", rec)
	}

	// Without Fillable/Guarded the Repo denies mass assignment by default.
	defMock.reset()
	if _, err := repo.Create(ctx, map[string]any{"name": "Grace", "is_admin": true}); !errors.Is(err, db.ErrMassAssignment) {
		t.Fatalf("expected ErrMassAssignment without Fillable, got %v", err)
	}
	if err := repo.Update(ctx, 1, map[string]any{"is_admin": true}); !errors.Is(err, db.ErrMassAssignment) {
		t.Fatalf("expected ErrMassAssignment on Update without Fillable, got %v", err)
	}
	if rec := defMock.recorded(); len(rec) != 0 {
		t.Fatalf("denied mass assignment must not touch the DB: %+v", rec)
	}

	// Create Unguarded & with explicit timestamps already provided (primary key still stripped)
	repo.Unguarded = true
	defMock.reset()
	_, err = repo.Create(ctx, map[string]any{
		"id":         999,
		"name":       "Grace",
		"created_at": "2025-01-01T00:00:00Z",
		"updated_at": "2025-01-02T00:00:00Z",
	})
	if err != nil {
		t.Fatalf("Create without Fillable failed: %v", err)
	}
	rec = defMock.recorded()
	if len(rec) != 1 || rec[0].Args[0] != "2025-01-01T00:00:00Z" {
		t.Fatalf("expected explicit created_at preserved: %+v", rec)
	}

	// Create insert error
	defMock.onExec = func(string, []any) (driver.Result, error) {
		return nil, errors.New("insert boom")
	}
	if _, err := repo.Create(ctx, map[string]any{"name": "Fail"}); err == nil {
		t.Fatal("expected Create error")
	}
	defMock.onExec = nil

	// Update with Fillable + Timestamps + SoftDeletes
	defMock.reset()
	if err := nilConnRepo.Update(ctx, 42, map[string]any{"name": "Updated", "is_admin": true}); err != nil {
		t.Fatalf("Update failed: %v", err)
	}
	rec = defMock.recorded()
	if len(rec) != 1 || !strings.Contains(rec[0].Query, "UPDATE") || strings.Contains(rec[0].Query, "is_admin") || !strings.Contains(rec[0].Query, "updated_at") || !strings.Contains(rec[0].Query, `"deleted_at" IS NULL`) {
		t.Fatalf("unexpected Update SQL: %+v", rec)
	}

	// Delete with SoftDeletes=true (UPDATE deleted_at)
	defMock.reset()
	if err := nilConnRepo.Delete(ctx, 42); err != nil {
		t.Fatalf("Soft Delete failed: %v", err)
	}
	rec = defMock.recorded()
	if len(rec) != 1 || !strings.HasPrefix(rec[0].Query, `UPDATE "users" SET "deleted_at"`) {
		t.Fatalf("expected soft delete UPDATE, got %+v", rec)
	}

	// Delete with SoftDeletes=false (DELETE FROM)
	defMock.reset()
	if err := repo.Delete(ctx, 42); err != nil {
		t.Fatalf("Hard Delete failed: %v", err)
	}
	rec = defMock.recorded()
	if len(rec) != 1 || !strings.HasPrefix(rec[0].Query, `DELETE FROM "users" WHERE "id" = ?`) {
		t.Fatalf("expected hard delete DELETE, got %+v", rec)
	}

	// Restore clears deleted_at to nil
	defMock.reset()
	if err := nilConnRepo.Restore(ctx, 42); err != nil {
		t.Fatalf("Restore failed: %v", err)
	}
	rec = defMock.recorded()
	if len(rec) != 1 || !strings.HasPrefix(rec[0].Query, `UPDATE "users" SET "deleted_at" = ? WHERE "id" = ?`) || rec[0].Args[0] != nil {
		t.Fatalf("unexpected Restore SQL/args: %+v", rec)
	}
}

func TestSeedAndSeederFunc(t *testing.T) {
	conn, _ := newMockConn(t, "lynmock_sqlite", "seed_test")
	ctx := context.Background()

	var order []string
	s1 := db.SeederFunc{
		SeederName: "users_seeder",
		Fn: func(ctx context.Context, c *db.Connection) error {
			order = append(order, "users")
			_, err := c.Exec(ctx, "INSERT INTO users (name) VALUES (?)", "admin")
			return err
		},
	}
	s2 := db.SeederFunc{
		SeederName: "posts_seeder",
		Fn: func(ctx context.Context, c *db.Connection) error {
			order = append(order, "posts")
			return nil
		},
	}
	if err := conn.Seed(ctx, s1, s2); err != nil {
		t.Fatalf("Seed failed: %v", err)
	}
	if len(order) != 2 || order[0] != "users" || order[1] != "posts" {
		t.Fatalf("unexpected seed order: %+v", order)
	}

	// Failing seeder wraps error with seeder name
	sFail := db.SeederFunc{
		SeederName: "broken_seeder",
		Fn: func(context.Context, *db.Connection) error {
			return errors.New("constraint violation")
		},
	}
	err := conn.Seed(ctx, sFail)
	if err == nil || !strings.Contains(err.Error(), "seeder broken_seeder failed: constraint violation") {
		t.Fatalf("unexpected failing seeder err: %v", err)
	}
}

func TestEagerLoadHasManyAndHasOne(t *testing.T) {
	_, defMock := newMockConn(t, "lynmock_sqlite")
	ctx := context.Background()

	type Post struct {
		ID     int64  `json:"id"`
		UserID int64  `json:"user_id"`
		Title  string `json:"title"`
	}
	type User struct {
		ID      int64
		Posts   []Post
		TopPost *Post
	}

	// Empty parents -> no-op, zero queries
	defMock.reset()
	if err := db.EagerLoadHasMany[User, Post, int64](
		ctx, nil, nil,
		func(u *User) int64 { return u.ID },
		"posts", "user_id",
		func(p Post) int64 { return p.UserID },
		func(u *User, ps []Post) { u.Posts = ps },
	); err != nil {
		t.Fatalf("empty EagerLoadHasMany failed: %v", err)
	}
	if len(defMock.recorded()) != 0 {
		t.Fatal("expected 0 queries for empty parents")
	}

	// Batch load with nil conn (uses Default()), duplicate parent IDs, and parent with 0 children
	u1 := &User{ID: 1}
	u1Dup := &User{ID: 1}
	u2 := &User{ID: 2}
	defMock.onQuery = func(string, []any) (driver.Rows, error) {
		return newMockRows(
			[]string{"id", "user_id", "title"},
			[][]driver.Value{
				{int64(10), int64(1), "First"},
				{int64(11), int64(1), "Second"},
			},
			nil,
		), nil
	}
	if err := db.EagerLoadHasMany(
		ctx, nil, []*User{u1, u1Dup, u2},
		func(u *User) int64 { return u.ID },
		"posts", "user_id",
		func(p Post) int64 { return p.UserID },
		func(u *User, ps []Post) { u.Posts = ps },
	); err != nil {
		t.Fatalf("EagerLoadHasMany failed: %v", err)
	}
	if len(u1.Posts) != 2 || len(u1Dup.Posts) != 2 || len(u2.Posts) != 0 {
		t.Fatalf("unexpected HasMany results: u1=%+v u2=%+v", u1.Posts, u2.Posts)
	}
	if rec := defMock.recorded(); len(rec) != 1 || len(rec[0].Args) != 2 {
		t.Fatalf("expected 1 batched query with 2 deduplicated keys, got %+v", rec)
	}

	// EagerLoadHasOne assigns first child for u1 and leaves u2 nil
	if err := db.EagerLoadHasOne(
		ctx, nil, []*User{u1, u2},
		func(u *User) int64 { return u.ID },
		"posts", "user_id",
		func(p Post) int64 { return p.UserID },
		func(u *User, p *Post) { u.TopPost = p },
	); err != nil {
		t.Fatalf("EagerLoadHasOne failed: %v", err)
	}
	if u1.TopPost == nil || u1.TopPost.Title != "First" || u2.TopPost != nil {
		t.Fatalf("unexpected HasOne results: u1=%+v u2=%+v", u1.TopPost, u2.TopPost)
	}

	// Query error
	defMock.onQuery = func(string, []any) (driver.Rows, error) {
		return nil, errors.New("hasmany boom")
	}
	if err := db.EagerLoadHasMany(
		ctx, nil, []*User{u1},
		func(u *User) int64 { return u.ID },
		"posts", "user_id",
		func(p Post) int64 { return p.UserID },
		func(u *User, ps []Post) { u.Posts = ps },
	); err == nil {
		t.Fatal("expected HasMany query error")
	}

	// Decode error (unmarshal & NaN marshal)
	defMock.onQuery = func(string, []any) (driver.Rows, error) {
		return newMockRows([]string{"id", "user_id"}, [][]driver.Value{{"bad-int", int64(1)}}, nil), nil
	}
	if err := db.EagerLoadHasMany(
		ctx, nil, []*User{u1},
		func(u *User) int64 { return u.ID },
		"posts", "user_id",
		func(p Post) int64 { return p.UserID },
		func(u *User, ps []Post) { u.Posts = ps },
	); err == nil {
		t.Fatal("expected HasMany decode error")
	}
	defMock.onQuery = func(string, []any) (driver.Rows, error) {
		return newMockRows([]string{"id", "user_id", "bad"}, [][]driver.Value{{int64(1), int64(1), math.NaN()}}, nil), nil
	}
	if err := db.EagerLoadHasMany(
		ctx, nil, []*User{u1},
		func(u *User) int64 { return u.ID },
		"posts", "user_id",
		func(p Post) int64 { return p.UserID },
		func(u *User, ps []Post) { u.Posts = ps },
	); err == nil {
		t.Fatal("expected HasMany marshal error on NaN")
	}
}

func TestEagerLoadBelongsTo(t *testing.T) {
	_, defMock := newMockConn(t, "lynmock_sqlite")
	ctx := context.Background()

	type Author struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	type Post struct {
		ID       int64
		AuthorID int64
		Author   *Author
	}

	// Empty children -> no-op
	defMock.reset()
	if err := db.EagerLoadBelongsTo[Post, Author, int64](
		ctx, nil, nil,
		func(p *Post) int64 { return p.AuthorID },
		"authors", "id",
		func(a Author) int64 { return a.ID },
		func(p *Post, a *Author) { p.Author = a },
	); err != nil {
		t.Fatalf("empty BelongsTo failed: %v", err)
	}
	if len(defMock.recorded()) != 0 {
		t.Fatal("expected 0 queries for empty children")
	}

	// Batch load with nil conn, duplicate FKs, and one missing owner
	p1 := &Post{ID: 1, AuthorID: 10}
	p2 := &Post{ID: 2, AuthorID: 10}
	p3 := &Post{ID: 3, AuthorID: 99}
	defMock.onQuery = func(string, []any) (driver.Rows, error) {
		return newMockRows([]string{"id", "name"}, [][]driver.Value{{int64(10), "Ada"}}, nil), nil
	}
	if err := db.EagerLoadBelongsTo(
		ctx, nil, []*Post{p1, p2, p3},
		func(p *Post) int64 { return p.AuthorID },
		"authors", "id",
		func(a Author) int64 { return a.ID },
		func(p *Post, a *Author) { p.Author = a },
	); err != nil {
		t.Fatalf("BelongsTo failed: %v", err)
	}
	if p1.Author == nil || p1.Author.Name != "Ada" || p2.Author == nil || p2.Author.Name != "Ada" || p3.Author != nil {
		t.Fatalf("unexpected BelongsTo results: p1=%+v p2=%+v p3=%+v", p1.Author, p2.Author, p3.Author)
	}

	// Query error
	defMock.onQuery = func(string, []any) (driver.Rows, error) {
		return nil, errors.New("belongsto boom")
	}
	if err := db.EagerLoadBelongsTo(
		ctx, nil, []*Post{p1},
		func(p *Post) int64 { return p.AuthorID },
		"authors", "id",
		func(a Author) int64 { return a.ID },
		func(p *Post, a *Author) { p.Author = a },
	); err == nil {
		t.Fatal("expected BelongsTo query error")
	}

	// Decode error
	defMock.onQuery = func(string, []any) (driver.Rows, error) {
		return newMockRows([]string{"id", "name"}, [][]driver.Value{{"bad-int", "Ada"}}, nil), nil
	}
	if err := db.EagerLoadBelongsTo(
		ctx, nil, []*Post{p1},
		func(p *Post) int64 { return p.AuthorID },
		"authors", "id",
		func(a Author) int64 { return a.ID },
		func(p *Post, a *Author) { p.Author = a },
	); err == nil {
		t.Fatal("expected BelongsTo decode error")
	}
}

func TestEagerLoadBelongsToMany(t *testing.T) {
	_, defMock := newMockConn(t, "lynmock_sqlite")
	ctx := context.Background()

	type Tag struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	type Post struct {
		ID   int64
		Tags []Tag
	}
	asInt64 := func(v any) int64 {
		n, _ := v.(int64)
		return n
	}

	// 1. Empty parents -> no-op
	defMock.reset()
	if err := db.EagerLoadBelongsToMany[Post, Tag, int64, int64](
		ctx, nil, nil,
		func(p *Post) int64 { return p.ID },
		"post_tags", "post_id", "tag_id",
		"tags", "id",
		func(tg Tag) int64 { return tg.ID },
		asInt64, asInt64,
		func(p *Post, tgs []Tag) { p.Tags = tgs },
	); err != nil {
		t.Fatalf("empty BelongsToMany failed: %v", err)
	}
	if len(defMock.recorded()) != 0 {
		t.Fatal("expected 0 queries for empty parents")
	}

	// 2. Empty pivots -> assigns nil to parents, skips related query
	p1 := &Post{ID: 1, Tags: []Tag{{ID: 999}}}
	p2 := &Post{ID: 2}
	defMock.reset()
	defMock.onQuery = func(string, []any) (driver.Rows, error) {
		return newMockRows([]string{"post_id", "tag_id"}, nil, nil), nil
	}
	if err := db.EagerLoadBelongsToMany(
		ctx, nil, []*Post{p1, p2},
		func(p *Post) int64 { return p.ID },
		"post_tags", "post_id", "tag_id",
		"tags", "id",
		func(tg Tag) int64 { return tg.ID },
		asInt64, asInt64,
		func(p *Post, tgs []Tag) { p.Tags = tgs },
	); err != nil {
		t.Fatalf("empty pivots BelongsToMany failed: %v", err)
	}
	if p1.Tags != nil || len(defMock.recorded()) != 1 {
		t.Fatalf("expected nil tags and 1 query on empty pivots, got tags=%+v rec=%+v", p1.Tags, defMock.recorded())
	}

	// 3. Full 2-query batch load with duplicate parent/related keys + orphan pivot tag
	p1Dup := &Post{ID: 1}
	p3 := &Post{ID: 3}
	defMock.reset()
	defMock.onQuery = func(q string, _ []any) (driver.Rows, error) {
		if strings.Contains(q, `"post_tags"`) {
			return newMockRows(
				[]string{"post_id", "tag_id"},
				[][]driver.Value{
					{int64(1), int64(10)},
					{int64(1), int64(20)},
					{int64(2), int64(10)}, // duplicate related key 10
					{int64(2), int64(99)}, // missing tag in related table
				},
				nil,
			), nil
		}
		return newMockRows(
			[]string{"id", "name"},
			[][]driver.Value{
				{int64(10), "go"},
				{int64(20), "web"},
			},
			nil,
		), nil
	}
	if err := db.EagerLoadBelongsToMany(
		ctx, nil, []*Post{p1, p1Dup, p2, p3},
		func(p *Post) int64 { return p.ID },
		"post_tags", "post_id", "tag_id",
		"tags", "id",
		func(tg Tag) int64 { return tg.ID },
		asInt64, asInt64,
		func(p *Post, tgs []Tag) { p.Tags = tgs },
	); err != nil {
		t.Fatalf("BelongsToMany failed: %v", err)
	}
	if len(p1.Tags) != 2 || len(p1Dup.Tags) != 2 || len(p2.Tags) != 1 || p2.Tags[0].Name != "go" || len(p3.Tags) != 0 {
		t.Fatalf("unexpected BelongsToMany tags: p1=%+v p2=%+v p3=%+v", p1.Tags, p2.Tags, p3.Tags)
	}
	if len(defMock.recorded()) != 2 {
		t.Fatalf("expected exactly 2 queries, got %d", len(defMock.recorded()))
	}

	// 4. Pivot query error
	defMock.onQuery = func(string, []any) (driver.Rows, error) {
		return nil, errors.New("pivot boom")
	}
	if err := db.EagerLoadBelongsToMany(
		ctx, nil, []*Post{p1},
		func(p *Post) int64 { return p.ID },
		"post_tags", "post_id", "tag_id",
		"tags", "id",
		func(tg Tag) int64 { return tg.ID },
		asInt64, asInt64,
		func(p *Post, tgs []Tag) { p.Tags = tgs },
	); err == nil {
		t.Fatal("expected pivot query error")
	}

	// 5. Related query error
	defMock.onQuery = func(q string, _ []any) (driver.Rows, error) {
		if strings.Contains(q, `"post_tags"`) {
			return newMockRows([]string{"post_id", "tag_id"}, [][]driver.Value{{int64(1), int64(10)}}, nil), nil
		}
		return nil, errors.New("related boom")
	}
	if err := db.EagerLoadBelongsToMany(
		ctx, nil, []*Post{p1},
		func(p *Post) int64 { return p.ID },
		"post_tags", "post_id", "tag_id",
		"tags", "id",
		func(tg Tag) int64 { return tg.ID },
		asInt64, asInt64,
		func(p *Post, tgs []Tag) { p.Tags = tgs },
	); err == nil {
		t.Fatal("expected related query error")
	}

	// 6. Related decode error
	defMock.onQuery = func(q string, _ []any) (driver.Rows, error) {
		if strings.Contains(q, `"post_tags"`) {
			return newMockRows([]string{"post_id", "tag_id"}, [][]driver.Value{{int64(1), int64(10)}}, nil), nil
		}
		return newMockRows([]string{"id", "name"}, [][]driver.Value{{"bad-int", "go"}}, nil), nil
	}
	if err := db.EagerLoadBelongsToMany(
		ctx, nil, []*Post{p1},
		func(p *Post) int64 { return p.ID },
		"post_tags", "post_id", "tag_id",
		"tags", "id",
		func(tg Tag) int64 { return tg.ID },
		asInt64, asInt64,
		func(p *Post, tgs []Tag) { p.Tags = tgs },
	); err == nil {
		t.Fatal("expected related decode error")
	}
}
