package db

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
)

// Related is a Repo of any type, as the other side of a relation.
type Related interface {
	relatedTable() string
	primaryKey() string
	rowType() reflect.Type
	// loadInto reads the rows whose column is one of keys, with the nested relations, and returns them (as
	// values of rowType) with their raw rows.
	loadRelated(ctx context.Context, conn *Connection, column string, keys []any, with []string) ([]reflect.Value, []map[string]any, error)
}

type relation struct {
	name    string // the field of T
	related Related
	many    bool
	local   string // column of this table
	foreign string // column of the related table
	// Through a pivot table (BelongsToMany)
	pivot, pivotLocal, pivotForeign string
}

// relationChunk keeps `IN (...)` lists below what every database accepts as parameters.
const relationChunk = 1000

// HasMany declares that each record has many rows of related, whose foreignKey column holds this table's primary
// key. field is the field of T they go to: `Items []Item`.
func (r *Repo[T]) HasMany(field string, related Related, foreignKey string) *Repo[T] {
	return r.relate(relation{name: field, related: related, many: true, local: r.primaryKey(), foreign: foreignKey})
}

// HasOne is HasMany for one row: `Profile *Profile`.
func (r *Repo[T]) HasOne(field string, related Related, foreignKey string) *Repo[T] {
	return r.relate(relation{name: field, related: related, local: r.primaryKey(), foreign: foreignKey})
}

// BelongsTo declares that this table's foreignKey column holds the primary key of a row of related:
// `Customer *Customer`.
func (r *Repo[T]) BelongsTo(field string, related Related, foreignKey string) *Repo[T] {
	return r.relate(relation{name: field, related: related, local: foreignKey, foreign: related.primaryKey()})
}

// BelongsToMany declares a relation through a pivot table, whose foreignKey column holds this table's primary key
// and relatedKey that of related: `Tags []Tag`.
func (r *Repo[T]) BelongsToMany(field string, related Related, pivot, foreignKey, relatedKey string) *Repo[T] {
	return r.relate(relation{name: field, related: related, many: true, local: r.primaryKey(), foreign: related.primaryKey(),
		pivot: pivot, pivotLocal: foreignKey, pivotForeign: relatedKey})
}

// relate checks the field right away: a wrong declaration fails at start-up, not on the first visit.
func (r *Repo[T]) relate(rel relation) *Repo[T] {
	t := reflect.TypeFor[T]()
	f, ok := reflect.StructField{}, false
	if t.Kind() == reflect.Struct {
		f, ok = t.FieldByName(rel.name)
	}
	if !ok {
		panic(fmt.Sprintf("db: relation %s: %s has no such field", rel.name, t))
	}
	want := rel.related.rowType()
	got := f.Type
	if rel.many && got.Kind() == reflect.Slice {
		got = got.Elem()
	} else if rel.many {
		got = nil
	}
	if got != nil && got.Kind() == reflect.Pointer {
		got = got.Elem()
	}
	if got != want {
		shape := "*" + want.String()
		if rel.many {
			shape = "[]" + want.String()
		}
		panic(fmt.Sprintf("db: relation %s of %s must be a field of type %s, not %s", rel.name, t, shape, f.Type))
	}
	r.relations = append(slices.DeleteFunc(slices.Clone(r.relations), func(o relation) bool { return o.name == rel.name }), rel)
	return r
}

func (r *Repo[T]) relatedTable() string  { return r.TableName }
func (r *Repo[T]) rowType() reflect.Type { return reflect.TypeFor[T]() }
func (r *Repo[T]) primaryKey() string {
	if r.PrimaryKey == "" {
		return "id"
	}
	return r.PrimaryKey
}

func (r *Repo[T]) loadRelated(ctx context.Context, conn *Connection, column string, keys []any, with []string) ([]reflect.Value, []map[string]any, error) {
	var rows []map[string]any
	for chunk := range slices.Chunk(keys, relationChunk) {
		q := conn.Table(r.TableName).WhereIn(column, chunk)
		if r.SoftDeletes {
			q = q.WhereNull("deleted_at")
		}
		found, err := q.OrderBy(r.primaryKey(), "asc").Get(ctx)
		if err != nil {
			return nil, nil, err
		}
		rows = append(rows, found...)
	}
	items := make([]T, len(rows))
	out := make([]reflect.Value, len(rows))
	for i, row := range rows {
		if err := r.decodeRow(row, &items[i]); err != nil {
			return nil, nil, err
		}
		out[i] = reflect.ValueOf(&items[i]).Elem()
	}
	return out, rows, r.loadRelations(ctx, conn, items, rows, with)
}

// relationKey makes keys of two columns comparable: a driver may return one as a number and the other as text.
func relationKey(v any) string {
	if b, ok := v.([]byte); ok {
		return string(b)
	}
	return fmt.Sprint(v)
}

// loadRelations fills the relations named in with ("Items", "Items.Product") in items, with one query per
// relation (two through a pivot table).
func (r *Repo[T]) loadRelations(ctx context.Context, conn *Connection, items []T, rows []map[string]any, with []string) error {
	var order []string
	nested := map[string][]string{}
	for _, name := range with {
		first, rest, deep := strings.Cut(name, ".")
		if _, ok := nested[first]; !ok {
			nested[first] = nil
			order = append(order, first)
		}
		if deep {
			nested[first] = append(nested[first], rest)
		}
	}
	for _, name := range order {
		i := slices.IndexFunc(r.relations, func(rel relation) bool { return rel.name == name })
		if i < 0 {
			var known []string
			for _, rel := range r.relations {
				known = append(known, rel.name)
			}
			return fmt.Errorf("db: %s has no relation %q (it has: %s)", r.TableName, name, strings.Join(known, ", "))
		}
		if len(items) == 0 {
			continue
		}
		if err := loadRelation(ctx, conn, r.relations[i], items, rows, nested[name]); err != nil {
			return fmt.Errorf("db: relation %s of %s: %w", name, r.TableName, err)
		}
	}
	return nil
}

func loadRelation[T any](ctx context.Context, conn *Connection, rel relation, items []T, rows []map[string]any, with []string) error {
	unique := func(rows []map[string]any, column string) ([]any, error) {
		seen := map[string]bool{}
		var keys []any
		for _, row := range rows {
			v, ok := row[column]
			if !ok {
				return nil, fmt.Errorf("there is no column %s", column)
			}
			if k := relationKey(v); v != nil && !seen[k] {
				seen[k] = true
				keys = append(keys, v)
			}
		}
		return keys, nil
	}
	keys, err := unique(rows, rel.local)
	if err != nil {
		return err
	}

	// For a pivot table: which related keys each record has
	var links map[string][]string
	if rel.pivot != "" {
		var pivots []map[string]any
		for chunk := range slices.Chunk(keys, relationChunk) {
			found, err := conn.Table(rel.pivot).Select(rel.pivotLocal, rel.pivotForeign).WhereIn(rel.pivotLocal, chunk).Get(ctx)
			if err != nil {
				return err
			}
			pivots = append(pivots, found...)
		}
		links = map[string][]string{}
		for _, p := range pivots {
			k := relationKey(p[rel.pivotLocal])
			links[k] = append(links[k], relationKey(p[rel.pivotForeign]))
		}
		if len(pivots) == 0 {
			keys = nil
		} else if keys, err = unique(pivots, rel.pivotForeign); err != nil {
			return err
		}
	}

	related := map[string][]reflect.Value{}
	position := map[string]int{} // where a related row comes in the order of the query
	if len(keys) > 0 {
		values, raw, err := rel.related.loadRelated(ctx, conn, rel.foreign, keys, with)
		if err != nil {
			return err
		}
		for i, v := range values {
			k := relationKey(raw[i][rel.foreign])
			related[k] = append(related[k], v)
			position[k] = i
		}
	}

	for i := range items {
		field := reflect.ValueOf(&items[i]).Elem().FieldByName(rel.name)
		var found []reflect.Value
		if key := rows[i][rel.local]; key != nil {
			if links == nil {
				found = related[relationKey(key)]
			} else {
				ks := slices.Clone(links[relationKey(key)])
				slices.SortStableFunc(ks, func(a, b string) int { return position[a] - position[b] })
				for _, k := range slices.Compact(ks) {
					found = append(found, related[k]...)
				}
			}
		}
		// Each record gets copies, so changing one doesn't change another that shares the related row
		asElem := func(v reflect.Value, t reflect.Type) reflect.Value {
			if t.Kind() != reflect.Pointer {
				return v
			}
			p := reflect.New(t.Elem())
			p.Elem().Set(v)
			return p
		}
		if rel.many {
			list := reflect.MakeSlice(field.Type(), len(found), len(found)) // empty, not nil: JSON [] and not null
			for j, v := range found {
				list.Index(j).Set(asElem(v, field.Type().Elem()))
			}
			field.Set(list)
		} else if len(found) > 0 {
			field.Set(asElem(found[0], field.Type()))
		}
	}
	return nil
}

// RepoQuery is a Repo with relations to load and conditions. Every method returns a new one.
type RepoQuery[T any] struct {
	repo *Repo[T]
	with []string
	q    *Query
}

// Query starts a typed query: repo.Query().Where("status", "=", "open").All(ctx).
func (r *Repo[T]) Query() *RepoQuery[T] { return &RepoQuery[T]{repo: r, q: r.query()} }

// With loads relations with the records, each with one query however many records there are:
// Orders.With("Customer", "Items.Product").All(ctx).
func (r *Repo[T]) With(relations ...string) *RepoQuery[T] { return r.Query().With(relations...) }

func (rq *RepoQuery[T]) and(q *Query) *RepoQuery[T] {
	return &RepoQuery[T]{repo: rq.repo, with: rq.with, q: q}
}

// With adds relations to load.
func (rq *RepoQuery[T]) With(relations ...string) *RepoQuery[T] {
	return &RepoQuery[T]{repo: rq.repo, with: append(slices.Clone(rq.with), relations...), q: rq.q}
}

func (rq *RepoQuery[T]) Where(col, op string, val any) *RepoQuery[T] {
	return rq.and(rq.q.Where(col, op, val))
}
func (rq *RepoQuery[T]) WhereEq(col string, val any) *RepoQuery[T] {
	return rq.and(rq.q.WhereEq(col, val))
}
func (rq *RepoQuery[T]) WhereIn(col string, vals []any) *RepoQuery[T] {
	return rq.and(rq.q.WhereIn(col, vals))
}

// WhereGroup adds conditions in parentheses, for OrWhere and what else Query has.
func (rq *RepoQuery[T]) WhereGroup(fn func(q *Query) *Query) *RepoQuery[T] {
	return rq.and(rq.q.WhereGroup(fn))
}
func (rq *RepoQuery[T]) OrderBy(col, dir string) *RepoQuery[T] { return rq.and(rq.q.OrderBy(col, dir)) }
func (rq *RepoQuery[T]) Limit(n int) *RepoQuery[T]             { return rq.and(rq.q.Limit(n)) }
func (rq *RepoQuery[T]) Offset(n int) *RepoQuery[T]            { return rq.and(rq.q.Offset(n)) }

// All returns the records.
func (rq *RepoQuery[T]) All(ctx context.Context) ([]T, error) {
	rows, err := rq.q.Get(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]T, len(rows))
	for i, row := range rows {
		if err := rq.repo.decodeRow(row, &items[i]); err != nil {
			return nil, err
		}
	}
	return items, rq.repo.loadRelations(ctx, rq.repo.conn(), items, rows, rq.with)
}

// First returns the first record, and false when there is none.
func (rq *RepoQuery[T]) First(ctx context.Context) (T, bool, error) {
	items, err := rq.Limit(1).All(ctx)
	if err != nil || len(items) == 0 {
		var zero T
		return zero, false, err
	}
	return items[0], true, nil
}

// Find returns the record with this primary key, and false when there is none.
func (rq *RepoQuery[T]) Find(ctx context.Context, id any) (T, bool, error) {
	return rq.WhereEq(rq.repo.primaryKey(), id).First(ctx)
}

// Count counts the records.
func (rq *RepoQuery[T]) Count(ctx context.Context) (int64, error) { return rq.q.Count(ctx) }

// Tracked is a record that knows what was changed since it was read. Change Value, then Save.
type Tracked[T any] struct {
	Value T

	repo     *Repo[T]
	id       any
	original T
	columns  []columnField // those the row has and T has a field for
}

// Edit reads a record to change it: Save then writes only the columns that differ. A record that isn't there is
// a 404 *lyn.RpcError.
func (r *Repo[T]) Edit(ctx context.Context, id any) (*Tracked[T], error) {
	row, err := r.query().WhereEq(r.primaryKey(), id).First(ctx)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, lyn.NewRpcError(fmt.Sprintf("%s #%v not found", r.TableName, id), http.StatusNotFound)
	}
	t := &Tracked[T]{repo: r, id: id}
	for _, dst := range []*T{&t.Value, &t.original} { // twice, so that they share no slice or map
		if err := r.decodeRow(row, dst); err != nil {
			return nil, err
		}
	}
	fields := columnFields(reflect.TypeFor[T]())
	for column := range row {
		f, ok := fields[strings.ToLower(column)]
		if ok && !strings.EqualFold(column, r.primaryKey()) && !slices.Contains(r.Hidden, column) {
			f.name = column
			t.columns = append(t.columns, f)
		}
	}
	slices.SortFunc(t.columns, func(a, b columnField) int { return strings.Compare(a.name, b.name) })
	return t, nil
}

func (t *Tracked[T]) changed() []columnField {
	now, was := reflect.ValueOf(&t.Value).Elem(), reflect.ValueOf(&t.original).Elem()
	var out []columnField
	for _, f := range t.columns {
		a, aerr := now.FieldByIndexErr(f.index)
		b, berr := was.FieldByIndexErr(f.index)
		if aerr != nil && berr != nil {
			continue // in an embedded pointer that is nil in both
		}
		if aerr != nil || berr != nil {
			out = append(out, f)
			continue
		}
		if at, ok := a.Interface().(time.Time); ok {
			if at.Equal(b.Interface().(time.Time)) {
				continue
			}
		} else if reflect.DeepEqual(a.Interface(), b.Interface()) {
			continue
		}
		out = append(out, f)
	}
	return out
}

// Dirty returns the columns that were changed and not saved yet, sorted.
func (t *Tracked[T]) Dirty() []string {
	var names []string
	for _, f := range t.changed() {
		names = append(names, f.name)
	}
	return names
}

// IsDirty reports whether any of columns was changed, or without columns, anything.
func (t *Tracked[T]) IsDirty(columns ...string) bool {
	dirty := t.Dirty()
	if len(columns) == 0 {
		return len(dirty) > 0
	}
	return slices.ContainsFunc(columns, func(c string) bool { return slices.Contains(dirty, c) })
}

// Original returns the record as it was read, or last saved.
func (t *Tracked[T]) Original() T { return t.original }

// Save writes the changed columns, and updated_at; nothing when nothing changed. A changed column that Fillable and
// Guarded don't let through is an ErrMassAssignment: nothing is saved then.
func (t *Tracked[T]) Save(ctx context.Context) error {
	changed := t.changed()
	if len(changed) == 0 {
		return nil
	}
	conn := t.repo.conn()
	now := reflect.ValueOf(&t.Value).Elem()
	attrs := make(map[string]any, len(changed))
	for _, f := range changed {
		var v any
		if field, err := now.FieldByIndexErr(f.index); err == nil {
			if v, err = conn.columnValue(field); err != nil {
				return err
			}
		}
		attrs[f.name] = v
	}
	allowed, err := t.repo.filterFillable(attrs)
	if err != nil {
		return err
	}
	for _, f := range changed {
		if _, ok := allowed[f.name]; !ok && !(t.repo.Timestamps && f.name == "updated_at") {
			return fmt.Errorf("%w: column %s was changed, but isn't in Fillable or is in Guarded", ErrMassAssignment, f.name)
		}
	}
	if err := t.repo.Update(ctx, t.id, attrs); err != nil {
		return err
	}
	// The snapshot is made from the row, so that what is saved and what is tracked can't differ
	fresh, err := t.repo.Edit(ctx, t.id)
	if err != nil {
		return err
	}
	t.original, t.columns = fresh.original, fresh.columns
	saved := reflect.ValueOf(&fresh.Value).Elem()
	for _, f := range t.columns {
		to, terr := now.FieldByIndexErr(f.index)
		from, ferr := saved.FieldByIndexErr(f.index)
		if terr == nil && ferr == nil {
			to.Set(from)
		}
	}
	return nil
}
