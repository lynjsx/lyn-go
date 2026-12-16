package db

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
)

// Seeder populates initial or fixture database data (matching Laravel / Laravel Go seeders).
type Seeder interface {
	Name() string
	Run(ctx context.Context, conn *Connection) error
}

// SeederFunc adapts a plain function into a Seeder.
type SeederFunc struct {
	SeederName string
	Fn         func(ctx context.Context, conn *Connection) error
}

func (s SeederFunc) Name() string                                    { return s.SeederName }
func (s SeederFunc) Run(ctx context.Context, conn *Connection) error { return s.Fn(ctx, conn) }

// Seed executes seeders in order inside a transaction per seeder.
func (c *Connection) Seed(ctx context.Context, seeders ...Seeder) error {
	for _, s := range seeders {
		if err := c.Transaction(ctx, func(txCtx context.Context) error {
			return s.Run(txCtx, c)
		}); err != nil {
			return fmt.Errorf("seeder %s failed: %w", s.Name(), err)
		}
	}
	return nil
}

// -----------------------------------------------------------------------------
// N+1-Free Batched Eager Loading Relationships (HasOne, HasMany, BelongsTo)

// EagerLoadHasMany batch-loads child records (`SELECT * FROM childTable WHERE foreignKey IN (...)`)
// in a single query and invokes assign(parent, children) for every parent — zero N+1 queries!
func EagerLoadHasMany[P any, C any, K comparable](
	ctx context.Context,
	conn *Connection,
	parents []*P,
	parentKey func(*P) K,
	childTable string,
	foreignKey string,
	childFK func(C) K,
	assign func(*P, []C),
) error {
	if len(parents) == 0 {
		return nil
	}
	if conn == nil {
		conn = Default()
	}
	keySet := make(map[K]bool, len(parents))
	keys := make([]any, 0, len(parents))
	for _, p := range parents {
		k := parentKey(p)
		if !keySet[k] {
			keySet[k] = true
			keys = append(keys, k)
		}
	}
	rows, err := conn.Table(childTable).WhereIn(foreignKey, keys).Get(ctx)
	if err != nil {
		return err
	}
	grouped := make(map[K][]C)
	for _, row := range rows {
		var child C
		if err := decodeRowGeneric(row, &child); err != nil {
			return err
		}
		fk := childFK(child)
		grouped[fk] = append(grouped[fk], child)
	}
	for _, p := range parents {
		assign(p, grouped[parentKey(p)])
	}
	return nil
}

// EagerLoadHasOne batch-loads a single related child record per parent in one SQL query.
func EagerLoadHasOne[P any, C any, K comparable](
	ctx context.Context,
	conn *Connection,
	parents []*P,
	parentKey func(*P) K,
	childTable string,
	foreignKey string,
	childFK func(C) K,
	assign func(*P, *C),
) error {
	return EagerLoadHasMany(ctx, conn, parents, parentKey, childTable, foreignKey, childFK, func(p *P, list []C) {
		if len(list) > 0 {
			c := list[0]
			assign(p, &c)
		}
	})
}

// EagerLoadBelongsTo batch-loads parent/owner records (`SELECT * FROM ownerTable WHERE ownerKey IN (...)`)
// in a single query and attaches them to every child — zero N+1 queries!
func EagerLoadBelongsTo[C any, O any, K comparable](
	ctx context.Context,
	conn *Connection,
	children []*C,
	foreignKey func(*C) K,
	ownerTable string,
	ownerKeyCol string,
	ownerKey func(O) K,
	assign func(*C, *O),
) error {
	if len(children) == 0 {
		return nil
	}
	if conn == nil {
		conn = Default()
	}
	keySet := make(map[K]bool, len(children))
	keys := make([]any, 0, len(children))
	for _, ch := range children {
		k := foreignKey(ch)
		if !keySet[k] {
			keySet[k] = true
			keys = append(keys, k)
		}
	}
	rows, err := conn.Table(ownerTable).WhereIn(ownerKeyCol, keys).Get(ctx)
	if err != nil {
		return err
	}
	byKey := make(map[K]O, len(rows))
	for _, row := range rows {
		var owner O
		if err := decodeRowGeneric(row, &owner); err != nil {
			return err
		}
		byKey[ownerKey(owner)] = owner
	}
	for _, ch := range children {
		if owner, ok := byKey[foreignKey(ch)]; ok {
			cp := owner
			assign(ch, &cp)
		}
	}
	return nil
}

// EagerLoadBelongsToMany batch-loads many-to-many records through a pivot table in 2 batched queries.
func EagerLoadBelongsToMany[P any, R any, PK comparable, RK comparable](
	ctx context.Context,
	conn *Connection,
	parents []*P,
	parentKey func(*P) PK,
	pivotTable, pivotParentCol, pivotRelatedCol string,
	relatedTable, relatedKeyCol string,
	relatedKey func(R) RK,
	parsePK func(any) PK,
	parseRK func(any) RK,
	assign func(*P, []R),
) error {
	if len(parents) == 0 {
		return nil
	}
	if conn == nil {
		conn = Default()
	}
	pKeys := make([]any, 0, len(parents))
	pSeen := make(map[PK]bool)
	for _, p := range parents {
		k := parentKey(p)
		if !pSeen[k] {
			pSeen[k] = true
			pKeys = append(pKeys, k)
		}
	}
	pivots, err := conn.Table(pivotTable).WhereIn(pivotParentCol, pKeys).Get(ctx)
	if err != nil {
		return err
	}
	if len(pivots) == 0 {
		for _, p := range parents {
			assign(p, nil)
		}
		return nil
	}

	parentToRelated := make(map[PK][]RK)
	rKeys := make([]any, 0, len(pivots))
	rSeen := make(map[RK]bool)
	for _, pv := range pivots {
		pk := parsePK(pv[pivotParentCol])
		rk := parseRK(pv[pivotRelatedCol])
		parentToRelated[pk] = append(parentToRelated[pk], rk)
		if !rSeen[rk] {
			rSeen[rk] = true
			rKeys = append(rKeys, rk)
		}
	}

	relRows, err := conn.Table(relatedTable).WhereIn(relatedKeyCol, rKeys).Get(ctx)
	if err != nil {
		return err
	}
	byRK := make(map[RK]R, len(relRows))
	for _, row := range relRows {
		var rel R
		if err := decodeRowGeneric(row, &rel); err != nil {
			return err
		}
		byRK[relatedKey(rel)] = rel
	}
	for _, p := range parents {
		rks := parentToRelated[parentKey(p)]
		list := make([]R, 0, len(rks))
		for _, rk := range rks {
			if rel, ok := byRK[rk]; ok {
				list = append(list, rel)
			}
		}
		assign(p, list)
	}
	return nil
}

func decodeRowGeneric[T any](row map[string]any, dst *T) error {
	// Ensure deterministic field encoding
	keys := make([]string, 0, len(row))
	for k := range row {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	b, err := json.Marshal(row)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}
