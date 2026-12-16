package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
)

// Repo provides Active-Record-style typed CRUD helpers (with fillable/hidden/soft-deletes/FindOrFail)
// on top of the hardened Query builder.
//
// Mass assignment (Create/Update attrs) is deny-by-default:
//   - Fillable lists the only assignable columns;
//   - otherwise, Guarded lists columns that are never assignable and everything else is allowed
//     (Guarded: []string{"*"} blocks all);
//   - with neither set, Create/Update fail with ErrMassAssignment unless Unguarded is true.
//
// The primary key is always stripped from attrs, and Guarded also applies on top of Fillable.
type Repo[T any] struct {
	Conn        *Connection
	TableName   string
	PrimaryKey  string
	Fillable    []string
	Guarded     []string
	Unguarded   bool
	Hidden      []string
	Timestamps  bool
	SoftDeletes bool
}

// ErrMassAssignment is returned by Repo.Create/Update when the Repo declares neither Fillable
// nor Guarded columns and is not explicitly Unguarded.
var ErrMassAssignment = errors.New("db: mass assignment denied: set Repo.Fillable, Repo.Guarded or Repo.Unguarded")

// NewRepo constructs a typed Repo for a table.
func NewRepo[T any](conn *Connection, table string) *Repo[T] {
	return &Repo[T]{
		Conn:       conn,
		TableName:  table,
		PrimaryKey: "id",
		Timestamps: true,
	}
}

func (r *Repo[T]) query() *Query {
	c := r.Conn
	if c == nil {
		c = Default()
	}
	q := c.Table(r.TableName)
	if r.SoftDeletes {
		q = q.WhereNull("deleted_at")
	}
	return q
}

// All returns all (non-deleted) records decoded into T.
func (r *Repo[T]) All(ctx context.Context) ([]T, error) {
	rows, err := r.query().Get(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]T, 0, len(rows))
	for _, row := range rows {
		var item T
		if err := r.decodeRow(row, &item); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

// Find finds a single record by primary key, returning (zero, false, nil) if not found.
func (r *Repo[T]) Find(ctx context.Context, id any) (T, bool, error) {
	var zero T
	row, err := r.query().WhereEq(r.PrimaryKey, id).First(ctx)
	if err != nil {
		return zero, false, err
	}
	if row == nil {
		return zero, false, nil
	}
	var item T
	if err := r.decodeRow(row, &item); err != nil {
		return zero, false, err
	}
	return item, true, nil
}

// FindOrFail finds a record by primary key or returns a 404 *lyn.RpcError.
func (r *Repo[T]) FindOrFail(ctx context.Context, id any) (T, error) {
	item, ok, err := r.Find(ctx, id)
	if err != nil {
		return item, err
	}
	if !ok {
		return item, lyn.NewRpcError(fmt.Sprintf("%s #%v not found", r.TableName, id), http.StatusNotFound)
	}
	return item, nil
}

// Create inserts a record respecting Fillable/Guarded and Timestamps, returning LastInsertId.
func (r *Repo[T]) Create(ctx context.Context, attrs map[string]any) (int64, error) {
	data, err := r.filterFillable(attrs)
	if err != nil {
		return 0, err
	}
	if r.Timestamps {
		now := time.Now().UTC().Format(time.RFC3339)
		if _, ok := data["created_at"]; !ok {
			data["created_at"] = now
		}
		if _, ok := data["updated_at"]; !ok {
			data["updated_at"] = now
		}
	}
	res, err := r.conn().Table(r.TableName).Insert(ctx, data)
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	return id, nil
}

// Update updates a record by primary key respecting Fillable/Guarded and Timestamps.
func (r *Repo[T]) Update(ctx context.Context, id any, attrs map[string]any) error {
	data, err := r.filterFillable(attrs)
	if err != nil {
		return err
	}
	if r.Timestamps {
		data["updated_at"] = time.Now().UTC().Format(time.RFC3339)
	}
	_, err = r.query().WhereEq(r.PrimaryKey, id).Update(ctx, data)
	return err
}

// Delete soft-deletes (if SoftDeletes is true) or hard-deletes a record by primary key.
func (r *Repo[T]) Delete(ctx context.Context, id any) error {
	if r.SoftDeletes {
		now := time.Now().UTC().Format(time.RFC3339)
		_, err := r.conn().Table(r.TableName).WhereEq(r.PrimaryKey, id).Update(ctx, map[string]any{"deleted_at": now})
		return err
	}
	_, err := r.conn().Table(r.TableName).WhereEq(r.PrimaryKey, id).Delete(ctx)
	return err
}

// Restore clears deleted_at on a soft-deleted record.
func (r *Repo[T]) Restore(ctx context.Context, id any) error {
	_, err := r.conn().Table(r.TableName).WhereEq(r.PrimaryKey, id).Update(ctx, map[string]any{"deleted_at": nil})
	return err
}

func (r *Repo[T]) conn() *Connection {
	if r.Conn != nil {
		return r.Conn
	}
	return Default()
}

func (r *Repo[T]) filterFillable(attrs map[string]any) (map[string]any, error) {
	if len(r.Fillable) == 0 && len(r.Guarded) == 0 && !r.Unguarded {
		return nil, ErrMassAssignment
	}
	pk := r.PrimaryKey
	if pk == "" {
		pk = "id"
	}
	// Column names are compared trimmed and case-folded: SQL identifiers are case-insensitive
	// on most databases, so "IS_ADMIN" must not slip past Guarded: ["is_admin"].
	guarded := make(map[string]bool, len(r.Guarded)+1)
	for _, g := range r.Guarded {
		if strings.TrimSpace(g) == "*" {
			return map[string]any{}, nil
		}
		guarded[normalizeColumn(g)] = true
	}
	guarded[normalizeColumn(pk)] = true
	var allowed map[string]string
	if len(r.Fillable) > 0 {
		allowed = make(map[string]string, len(r.Fillable))
		for _, f := range r.Fillable {
			allowed[normalizeColumn(f)] = strings.TrimSpace(f)
		}
	}
	out := make(map[string]any, len(attrs))
	for k, v := range attrs {
		nk := normalizeColumn(k)
		if guarded[nk] {
			continue
		}
		if allowed != nil {
			canon, ok := allowed[nk]
			if !ok {
				continue
			}
			k = canon // always write the declared column name
		}
		out[k] = v
	}
	return out, nil
}

func normalizeColumn(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

func (r *Repo[T]) decodeRow(row map[string]any, dst *T) error {
	cleaned := make(map[string]any, len(row))
	hidden := make(map[string]bool, len(r.Hidden))
	for _, h := range r.Hidden {
		hidden[h] = true
	}
	for k, v := range row {
		if !hidden[k] {
			cleaned[k] = v
		}
	}
	b, err := json.Marshal(cleaned)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}
