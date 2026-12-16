package db_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/lyn-framework/lyn-go/src/db"
)

type recordedSQL struct {
	Query string
	Args  []any
}

type mockInstance struct {
	mu         sync.Mutex
	queries    []recordedSQL
	onBegin    func() error
	onCommit   func() error
	onRollback func() error
	onExec     func(query string, args []any) (driver.Result, error)
	onQuery    func(query string, args []any) (driver.Rows, error)
	closes     int
}

func (m *mockInstance) closedCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closes
}

func (m *mockInstance) record(q string, args []any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := append([]any(nil), args...)
	m.queries = append(m.queries, recordedSQL{Query: q, Args: cp})
}

func (m *mockInstance) recorded() []recordedSQL {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]recordedSQL, len(m.queries))
	copy(out, m.queries)
	return out
}

func (m *mockInstance) reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.queries = nil
}

type mockDriver struct{}

var (
	mockMu   sync.Mutex
	mockReg  = map[string]*mockInstance{}
	mockSeq  int64
	mockOnce sync.Once
)

func ensureMockDriversRegistered() {
	mockOnce.Do(func() {
		sql.Register("lynmock_sqlite", &mockDriver{})
		sql.Register("lynmock_postgres", &mockDriver{})
		sql.Register("lynmock_mysql", &mockDriver{})
		sql.Register("lynmock_sqlsrv", &mockDriver{})
	})
}

func newMockConn(t *testing.T, driverName string, connName ...string) (*db.Connection, *mockInstance) {
	t.Helper()
	ensureMockDriversRegistered()
	dsn := fmt.Sprintf("mock_dsn_%d", atomic.AddInt64(&mockSeq, 1))
	inst := &mockInstance{}
	mockMu.Lock()
	mockReg[dsn] = inst
	mockMu.Unlock()

	conn, err := db.Connect(driverName, dsn, connName...)
	if err != nil {
		t.Fatalf("db.Connect(%s) failed: %v", driverName, err)
	}
	t.Cleanup(func() {
		_ = conn.DB.Close()
		mockMu.Lock()
		delete(mockReg, dsn)
		mockMu.Unlock()
	})
	return conn, inst
}

func (d *mockDriver) Open(dsn string) (driver.Conn, error) {
	mockMu.Lock()
	inst := mockReg[dsn]
	mockMu.Unlock()
	if inst == nil {
		return nil, fmt.Errorf("unknown mock dsn %q", dsn)
	}
	return &mockConn{inst: inst}, nil
}

type mockConn struct {
	inst *mockInstance
}

func (c *mockConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("prepare unused") }
func (c *mockConn) Close() error {
	c.inst.mu.Lock()
	c.inst.closes++
	c.inst.mu.Unlock()
	return nil
}

func (c *mockConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *mockConn) BeginTx(_ context.Context, _ driver.TxOptions) (driver.Tx, error) {
	c.inst.mu.Lock()
	fn := c.inst.onBegin
	c.inst.mu.Unlock()
	if fn != nil {
		if err := fn(); err != nil {
			return nil, err
		}
	}
	return &mockTx{inst: c.inst}, nil
}

func (c *mockConn) ExecContext(_ context.Context, query string, named []driver.NamedValue) (driver.Result, error) {
	args := namedToAny(named)
	c.inst.record(query, args)
	c.inst.mu.Lock()
	fn := c.inst.onExec
	c.inst.mu.Unlock()
	if fn != nil {
		return fn(query, args)
	}
	return mockResult{lastID: 1, rowsAffected: 1}, nil
}

func (c *mockConn) QueryContext(_ context.Context, query string, named []driver.NamedValue) (driver.Rows, error) {
	args := namedToAny(named)
	c.inst.record(query, args)
	c.inst.mu.Lock()
	fn := c.inst.onQuery
	c.inst.mu.Unlock()
	if fn != nil {
		return fn(query, args)
	}
	return newMockRows([]string{"id"}, nil, nil), nil
}

func namedToAny(named []driver.NamedValue) []any {
	if len(named) == 0 {
		return nil
	}
	out := make([]any, len(named))
	for i, nv := range named {
		out[i] = nv.Value
	}
	return out
}

type mockTx struct {
	inst *mockInstance
}

func (tx *mockTx) Commit() error {
	tx.inst.mu.Lock()
	fn := tx.inst.onCommit
	tx.inst.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return nil
}

func (tx *mockTx) Rollback() error {
	tx.inst.mu.Lock()
	fn := tx.inst.onRollback
	tx.inst.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return nil
}

type mockResult struct {
	lastID       int64
	rowsAffected int64
}

func (r mockResult) LastInsertId() (int64, error) { return r.lastID, nil }
func (r mockResult) RowsAffected() (int64, error) { return r.rowsAffected, nil }

type mockRows struct {
	cols    []string
	data    [][]driver.Value
	idx     int
	nextErr error
}

func newMockRows(cols []string, data [][]driver.Value, nextErr error) driver.Rows {
	return &mockRows{cols: cols, data: data, nextErr: nextErr}
}

func (r *mockRows) Columns() []string { return r.cols }
func (r *mockRows) Close() error      { return nil }
func (r *mockRows) Next(dest []driver.Value) error {
	if r.idx < len(r.data) {
		copy(dest, r.data[r.idx])
		r.idx++
		return nil
	}
	if r.nextErr != nil {
		err := r.nextErr
		r.nextErr = nil
		return err
	}
	return io.EOF
}
