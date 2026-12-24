package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lynjsx/lyn-go/internal/commitbatch"
	"github.com/lynjsx/lyn-go/lyn"
)

// Dialect represents the SQL dialect for identifier quoting and bind placeholders.
type Dialect string

const (
	DialectSQLite    Dialect = "sqlite"
	DialectPostgres  Dialect = "postgres"
	DialectMySQL     Dialect = "mysql"
	DialectSQLServer Dialect = "sqlsrv"
)

// ReadEvent describes a table read observed by a registered live read hook.
type ReadEvent struct {
	Table string
	Where map[string]any
}

// WriteEvent describes a table mutation observed by a registered live write hook.
type WriteEvent struct {
	Table  string
	Action string
	ID     any
	Values map[string]any
}

var (
	readHook  atomic.Pointer[func(ctx context.Context, ev ReadEvent)]
	writeHook atomic.Pointer[func(ctx context.Context, ev WriteEvent)]
)

// SetReadHook installs (or clears when fn is nil) the global query read tracking hook.
// When unset, queries incur a single atomic nil check with zero allocations.
func SetReadHook(fn func(ctx context.Context, ev ReadEvent)) {
	if fn == nil {
		readHook.Store(nil)
		return
	}
	readHook.Store(&fn)
}

// SetWriteHook installs (or clears when fn is nil) the global query write tracking hook.
// When unset, mutations incur a single atomic nil check with zero allocations. A write made inside a
// Transaction reaches fn after the COMMIT (with the context the transaction was started with), and
// never if it is rolled back.
func SetWriteHook(fn func(ctx context.Context, ev WriteEvent)) {
	if fn == nil {
		writeHook.Store(nil)
		return
	}
	writeHook.Store(&fn)
}

// QueryLogEntry records an executed SQL statement for Lyn Studio & dev debugging.
type QueryLogEntry struct {
	SQL        string    `json:"sql"`
	Args       []any     `json:"args,omitempty"`
	DurationMs float64   `json:"durationMs"`
	Error      string    `json:"error,omitempty"`
	Timestamp  time.Time `json:"timestamp"`

	// Ctx is the context the statement ran with, for hooks only (the kept log doesn't have it): a tracing hook finds the
	// span the statement belongs to.
	Ctx context.Context `json:"-"`
}

// Connection wraps a *sql.DB with dialect, query profiling, and nested SAVEPOINT transaction support.
type Connection struct {
	DB      *sql.DB
	Dialect Dialect
	Name    string

	// LogBindings keeps the plaintext bound arguments in the query log and in query hooks.
	// By default (false) every argument is redacted to a type placeholder such as "<string>",
	// so passwords, tokens and PII never sit in memory-resident logs or reach Studio/trace exporters.
	// Enable it only for local debugging; set it before the connection is used concurrently.
	LogBindings bool

	mu      sync.RWMutex
	log     []QueryLogEntry
	maxLog  int
	onQuery func(QueryLogEntry)
	hooks   []queryHook
	hookSeq uint64

	file *sqliteFile // of a SQLite file opened by Connect or Register
}

type queryHook struct {
	id uint64
	fn func(QueryLogEntry)
}

type lazyConfig struct {
	driver string
	dsn    string
}

var (
	connMu      sync.RWMutex
	conns       = map[string]*Connection{}
	lazyConfigs = map[string]lazyConfig{}
	defName     = "default"
)

func resolveConnName(name []string) string {
	if len(name) > 0 && name[0] != "" {
		return name[0]
	}
	return defName
}

func newConnection(driver string, sqlDB *sql.DB, n string) *Connection {
	dialect := detectDialect(driver)
	c := &Connection{
		DB:      sqlDB,
		Dialect: dialect,
		Name:    n,
		maxLog:  200,
	}
	if dialect == DialectSQLite {
		// Best-effort SQLite pragmas (foreign keys)
		_, _ = sqlDB.Exec("PRAGMA foreign_keys = ON")
	}
	return c
}

// Connect opens a database/sql connection and registers it (name defaults to "default").
func Connect(driver, dsn string, name ...string) (*Connection, error) {
	sqlDB, file, err := openPool(driver, dsn)
	if err != nil {
		return nil, err
	}
	c := newConnection(driver, sqlDB, resolveConnName(name))
	c.file = file
	register(c)
	return c, nil
}

// Register stores a lazy database connection factory; Get/Default opens it on first use.
func Register(driver, dsn string, name ...string) {
	n := resolveConnName(name)
	connMu.Lock()
	delete(conns, n)
	lazyConfigs[n] = lazyConfig{driver: driver, dsn: dsn}
	connMu.Unlock()
}

// IsConnected reports whether the named connection (default: "default") is already open,
// without triggering lazy connection opening.
func IsConnected(name ...string) bool {
	n := resolveConnName(name)
	connMu.RLock()
	_, ok := conns[n]
	connMu.RUnlock()
	return ok
}

// RegisterDB wraps an existing *sql.DB as a named Connection.
func RegisterDB(driver string, sqlDB *sql.DB, name ...string) *Connection {
	c := newConnection(driver, sqlDB, resolveConnName(name))
	register(c)
	return c
}

func register(c *Connection) {
	connMu.Lock()
	defer connMu.Unlock()
	delete(lazyConfigs, c.Name)
	conns[c.Name] = c
}

// ConnectionInfo names a registered connection.
type ConnectionInfo struct {
	Name   string
	Driver string // the dialect: sqlite, postgres, mysql or sqlsrv
}

// Connections lists the connections the app has, by name, the default one ("default") first. It opens none.
func Connections() []ConnectionInfo {
	connMu.RLock()
	defer connMu.RUnlock()
	out := make([]ConnectionInfo, 0, len(conns)+len(lazyConfigs))
	for name, c := range conns {
		out = append(out, ConnectionInfo{Name: name, Driver: string(c.Dialect)})
	}
	for name, cfg := range lazyConfigs {
		out = append(out, ConnectionInfo{Name: name, Driver: string(detectDialect(cfg.driver))})
	}
	sort.Slice(out, func(i, j int) bool {
		if first := out[i].Name == defName; first || out[j].Name == defName {
			return first
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// Default returns the default Connection (opening lazily if registered via Register, or nil).
func Default() *Connection {
	return Get(defName)
}

// Get returns a named Connection, opening it lazily on first use if registered via Register.
func Get(name string) *Connection {
	connMu.RLock()
	c, ok := conns[name]
	_, hasLazy := lazyConfigs[name]
	connMu.RUnlock()
	if ok || !hasLazy {
		return c
	}

	connMu.Lock()
	defer connMu.Unlock()
	if c, ok := conns[name]; ok {
		return c
	}
	cfg, ok := lazyConfigs[name]
	if !ok {
		return nil
	}
	sqlDB, file, err := openPool(cfg.driver, cfg.dsn)
	if err != nil {
		return nil
	}
	c = newConnection(cfg.driver, sqlDB, name)
	c.file = file
	conns[name] = c
	delete(lazyConfigs, name)
	return c
}

// EnableWAL enables SQLite WAL journal mode and NORMAL synchronous mode (no-op on other dialects).
func (c *Connection) EnableWAL(ctx context.Context) error {
	if c.Dialect != DialectSQLite {
		return nil
	}
	if _, err := c.Exec(ctx, "PRAGMA journal_mode=WAL"); err != nil {
		return err
	}
	_, err := c.Exec(ctx, "PRAGMA synchronous=NORMAL")
	return err
}

// Table starts a fluent Query builder against the default connection.
func Table(name string) *Query {
	return Default().Table(name)
}

func detectDialect(driver string) Dialect {
	d := strings.ToLower(driver)
	switch {
	case strings.Contains(d, "postgres") || strings.Contains(d, "pgx"):
		return DialectPostgres
	case strings.Contains(d, "mysql"):
		return DialectMySQL
	case strings.Contains(d, "sqlsrv") || strings.Contains(d, "mssql") || strings.Contains(d, "sqlserver"):
		return DialectSQLServer
	default:
		return DialectSQLite
	}
}

// OnQuery sets the single legacy listener invoked after every SQL query (nil clears it).
// It replaces any listener previously set through OnQuery but never affects hooks added with
// AddQueryHook; prefer AddQueryHook so several observers (Studio profiler, tracing) can coexist.
func (c *Connection) OnQuery(fn func(QueryLogEntry)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onQuery = fn
}

// AddQueryHook registers an additional listener invoked after every SQL query and returns a
// function that removes it (safe to call more than once). Hooks run synchronously on the
// querying goroutine, in registration order, after the legacy OnQuery listener. Entries passed
// to hooks carry redacted arguments unless LogBindings is enabled.
func (c *Connection) AddQueryHook(fn func(QueryLogEntry)) (remove func()) {
	if fn == nil {
		return func() {}
	}
	c.mu.Lock()
	c.hookSeq++
	id := c.hookSeq
	c.hooks = append(c.hooks, queryHook{id: id, fn: fn})
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		for i, h := range c.hooks {
			if h.id == id {
				c.hooks = append(c.hooks[:i:i], c.hooks[i+1:]...)
				return
			}
		}
	}
}

// RedactArgs replaces every bound argument with a type placeholder (e.g. "<string>", "<int64>",
// "<nil>"), preserving the argument count and types for debugging without exposing values.
func RedactArgs(args []any) []any {
	if len(args) == 0 {
		return nil
	}
	out := make([]any, len(args))
	for i, a := range args {
		if a == nil {
			out[i] = "<nil>"
			continue
		}
		out[i] = "<" + fmt.Sprintf("%T", a) + ">"
	}
	return out
}

// QueryLog returns a copy of recently recorded SQL queries.
func (c *Connection) QueryLog() []QueryLogEntry {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]QueryLogEntry, len(c.log))
	copy(out, c.log)
	return out
}

// ClearQueryLog empties the query log.
func (c *Connection) ClearQueryLog() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.log = nil
}

func (c *Connection) recordQuery(ctx context.Context, sqlStr string, args []any, dur time.Duration, err error) {
	logged := RedactArgs(args)
	if c.LogBindings && len(args) > 0 {
		logged = append([]any(nil), args...)
	}
	entry := QueryLogEntry{
		SQL:        sqlStr,
		Args:       logged,
		DurationMs: float64(dur.Microseconds()) / 1000.0,
		Timestamp:  time.Now(),
	}
	if err != nil {
		entry.Error = err.Error()
	}
	c.mu.Lock()
	c.log = append(c.log, entry)
	if c.maxLog > 0 && len(c.log) > c.maxLog {
		c.log = c.log[len(c.log)-c.maxLog:]
	}
	hook := c.onQuery
	var hooks []queryHook
	if len(c.hooks) > 0 {
		hooks = append(hooks, c.hooks...)
	}
	c.mu.Unlock()
	entry.Ctx = ctx
	if hook != nil {
		hook(entry)
	}
	for _, h := range hooks {
		h.fn(entry)
	}
}

// -----------------------------------------------------------------------------
// Nested SAVEPOINT Transactions

// TxOptions configures transaction behavior (e.g. SQLite BEGIN IMMEDIATE).
type TxOptions struct {
	Immediate bool
}

type txCtxKey struct{}

// txState is the transaction bound to a context. States form a chain (parent) so a context can
// carry open transactions of several connections at once; each Connection only ever uses the
// state it owns (same *Connection, or another Connection wrapping the same *sql.DB).
type txState struct {
	owner  *Connection
	exec   sqlExecutor
	depth  int
	parent *txState

	mu          sync.Mutex
	afterCommit []func(ctx context.Context) // AfterCommit callbacks registered at this level
	afterEnd    []func(ctx context.Context) // AfterTransaction callbacks, of an outermost transaction
}

func (st *txState) addAfterCommit(fns ...func(ctx context.Context)) {
	st.mu.Lock()
	st.afterCommit = append(st.afterCommit, fns...)
	st.mu.Unlock()
}

func (st *txState) takeAfterCommit() []func(ctx context.Context) {
	st.mu.Lock()
	defer st.mu.Unlock()
	fns := st.afterCommit
	st.afterCommit = nil
	return fns
}

type sqlExecutor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func (c *Connection) owns(st *txState) bool {
	return st.owner == c || (st.owner != nil && st.owner.DB != nil && st.owner.DB == c.DB)
}

// txFor returns the innermost transaction state in ctx that belongs to c, or nil.
func (c *Connection) txFor(ctx context.Context) *txState {
	st, _ := ctx.Value(txCtxKey{}).(*txState)
	for ; st != nil; st = st.parent {
		if st.exec != nil && c.owns(st) {
			return st
		}
	}
	return nil
}

// InTransaction reports whether ctx carries an open transaction of this connection.
func (c *Connection) InTransaction(ctx context.Context) bool {
	return c.txFor(ctx) != nil
}

// AfterCommit runs fn once the transaction of c that ctx carries has committed: after the outermost
// COMMIT, with the context that transaction was started with. A rollback of the transaction, or of the
// nested transaction (savepoint) fn was registered in, drops fn. Outside a transaction of c, fn runs now.
//
// The transaction is the one Transaction or TransactionWithOptions started (BEGIN, or BEGIN IMMEDIATE on
// SQLite), however deeply nested; database/sql's own *sql.Tx values are not seen.
func (c *Connection) AfterCommit(ctx context.Context, fn func(ctx context.Context)) {
	if fn == nil {
		return
	}
	if st := c.txFor(ctx); st != nil {
		st.addAfterCommit(fn)
		return
	}
	fn(ctx)
}

// AfterTransaction runs fn once no transaction of c that ctx carries is open any more, whether it committed or was
// rolled back, with the context the outermost one was started with. Without such a transaction, fn runs now. It is for
// work that needs a connection of its own and isn't part of the transaction.
func (c *Connection) AfterTransaction(ctx context.Context, fn func(ctx context.Context)) {
	st := c.txFor(ctx)
	if st == nil {
		fn(ctx)
		return
	}
	for outer := st.parent; outer != nil; outer = outer.parent {
		if outer.exec != nil && c.owns(outer) {
			st = outer
		}
	}
	st.mu.Lock()
	st.afterEnd = append(st.afterEnd, fn)
	st.mu.Unlock()
}

// runAfterEnd runs the AfterTransaction callbacks of a transaction that is over.
func runAfterEnd(ctx context.Context, st *txState) {
	st.mu.Lock()
	fns := st.afterEnd
	st.afterEnd = nil
	st.mu.Unlock()
	if len(fns) > 0 {
		ctx = commitbatch.With(ctx)
	}
	for _, fn := range fns {
		fn(ctx)
	}
}

func (c *Connection) withTx(ctx context.Context, exec sqlExecutor, depth int) (context.Context, *txState) {
	parent, _ := ctx.Value(txCtxKey{}).(*txState)
	st := &txState{owner: c, exec: exec, depth: depth, parent: parent}
	return context.WithValue(ctx, txCtxKey{}, st), st
}

// runAfterCommit runs the callbacks of a committed top-level transaction.
func runAfterCommit(ctx context.Context, st *txState) {
	fns := st.takeAfterCommit()
	if len(fns) > 0 {
		ctx = commitbatch.With(ctx)
	}
	for _, fn := range fns {
		fn(ctx)
	}
}

// Transaction executes fn inside a SQL transaction, using SAVEPOINTs for nested transactions.
//
// The transaction (or savepoint) is rolled back when fn returns an error, panics or calls
// runtime.Goexit; panics are re-raised after the rollback. The transaction context is only
// honoured by this connection (or another Connection over the same *sql.DB): queries issued
// with it through an unrelated connection run outside the transaction on that connection.
func (c *Connection) Transaction(ctx context.Context, fn func(ctx context.Context) error) error {
	return c.TransactionWithOptions(ctx, TxOptions{}, fn)
}

// TransactionWithOptions executes fn inside a SQL transaction with dialect-aware options.
// On SQLite, Immediate: true starts top-level transactions with BEGIN IMMEDIATE on a pinned connection.
func (c *Connection) TransactionWithOptions(ctx context.Context, opts TxOptions, fn func(ctx context.Context) error) error {
	if st := c.txFor(ctx); st != nil {
		return c.savepoint(ctx, st, fn)
	}
	if opts.Immediate && c.Dialect == DialectSQLite {
		return c.immediateTx(ctx, fn)
	}

	tx, conn, err := c.begin(ctx)
	if err != nil {
		return err
	}
	txCtx, st := c.withTx(ctx, tx, 0)
	defer runAfterEnd(ctx, st)
	if conn != nil {
		defer conn.Close()
	}
	finished := false
	defer func() {
		if !finished { // panic or runtime.Goexit inside fn
			_ = tx.Rollback()
		}
	}()
	err = fn(txCtx)
	finished = true
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if conn != nil {
		if c.file.moved(conn) {
			return ErrDatabaseReplaced
		}
		c.file.noteLog()
	}
	runAfterCommit(ctx, st)
	return nil
}

// begin starts a transaction. Of a SQLite file, it is on a connection of its own, which the caller closes afterwards.
func (c *Connection) begin(ctx context.Context) (*sql.Tx, *sql.Conn, error) {
	if c.file == nil {
		tx, err := c.DB.BeginTx(ctx, nil)
		return tx, nil, err
	}
	conn, err := c.Conn(ctx)
	if err != nil {
		return nil, nil, err
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	return tx, conn, nil
}

func (c *Connection) savepoint(ctx context.Context, st *txState, fn func(ctx context.Context) error) error {
	sp := fmt.Sprintf("lyn_sp_%d", st.depth+1)
	saveSQL := "SAVEPOINT " + sp
	rollbackSQL := "ROLLBACK TO SAVEPOINT " + sp
	releaseSQL := "RELEASE SAVEPOINT " + sp
	if c.Dialect == DialectSQLServer {
		saveSQL = "SAVE TRANSACTION " + sp
		rollbackSQL = "ROLLBACK TRANSACTION " + sp
		releaseSQL = ""
	}
	if _, err := st.exec.ExecContext(ctx, saveSQL); err != nil {
		return err
	}
	cleanCtx := context.WithoutCancel(ctx)
	finished := false
	defer func() {
		if !finished {
			_, _ = st.exec.ExecContext(cleanCtx, rollbackSQL)
		}
	}()
	spCtx, child := c.withTx(ctx, st.exec, st.depth+1)
	err := fn(spCtx)
	finished = true
	if err != nil {
		_, _ = st.exec.ExecContext(cleanCtx, rollbackSQL)
		return err
	}
	if releaseSQL != "" {
		if _, err := st.exec.ExecContext(ctx, releaseSQL); err != nil {
			return err
		}
	}
	// The savepoint's work now stands or falls with the enclosing transaction, and so do its callbacks.
	st.addAfterCommit(child.takeAfterCommit()...)
	return nil
}

// discardConn makes database/sql drop a pinned connection whose transaction state is unknown
// (failed ROLLBACK) instead of returning it to the pool for the next caller.
func discardConn(conn *sql.Conn) {
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
}

func (c *Connection) immediateTx(ctx context.Context, fn func(ctx context.Context) error) error {
	sqlConn, err := c.immediateConn(ctx)
	if err != nil {
		return err
	}
	txCtx, st := c.withTx(ctx, sqlConn, 0)
	defer runAfterEnd(ctx, st)
	defer sqlConn.Close()
	cleanCtx := context.WithoutCancel(ctx)
	rollback := func() {
		if _, err := sqlConn.ExecContext(cleanCtx, "ROLLBACK"); err != nil {
			discardConn(sqlConn)
		}
	}
	finished := false
	defer func() {
		if !finished { // panic or runtime.Goexit inside fn
			rollback()
		}
	}()
	err = fn(txCtx)
	finished = true
	if err != nil {
		rollback()
		return err
	}
	if _, err := sqlConn.ExecContext(ctx, "COMMIT"); err != nil {
		// A failed COMMIT (e.g. SQLITE_BUSY) leaves the transaction open on the pinned connection.
		rollback()
		return err
	}
	if c.file != nil {
		if c.file.moved(sqlConn) {
			return ErrDatabaseReplaced
		}
		c.file.noteLog()
	}
	runAfterCommit(ctx, st)
	return nil
}

// immediateConn returns a connection on which BEGIN IMMEDIATE has run. When the database's file was replaced while that
// waited for another program's transaction, it begins again in the new file.
func (c *Connection) immediateConn(ctx context.Context) (*sql.Conn, error) {
	for {
		conn, err := c.Conn(ctx)
		if err != nil {
			return nil, err
		}
		_, err = conn.ExecContext(ctx, "BEGIN IMMEDIATE")
		if c.file != nil && c.file.moved(conn) && ctx.Err() == nil {
			_ = conn.Close()
			continue
		}
		if err != nil {
			_ = conn.Close()
			return nil, err
		}
		return conn, nil
	}
}

// Exec runs a write SQL statement with query logging.
func (c *Connection) Exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	start := time.Now()
	var res sql.Result
	err := c.run(ctx, func(on sqlExecutor) (err error) {
		res, err = on.ExecContext(ctx, query, args...)
		return err
	})
	if c.file != nil {
		c.file.noteLog()
	}
	dur := time.Since(start)
	c.recordQuery(ctx, query, args, dur, err)
	affected := -1
	if err == nil && res != nil && lyn.NotingQueries(ctx) {
		if n, e := res.RowsAffected(); e == nil {
			affected = int(n)
		}
	}
	c.noteQuery(ctx, query, args, dur, err, affected)
	return res, err
}

// ExecTyped runs SQL that somebody typed, as Studio's SQL Runner does, on a connection of its own. When it leaves a
// transaction open, that is rolled back: the pool would give the connection to a request, whose writes would be part of
// the transaction and never be stored. leftOpen says so, on SQLite. Another database's connection isn't used again: the
// server rolls back what was open on it, and forgets what the statement set.
func (c *Connection) ExecTyped(ctx context.Context, query string) (res sql.Result, leftOpen bool, err error) {
	conn, err := c.Conn(ctx)
	if err != nil {
		return nil, false, err
	}
	defer conn.Close()
	onConn, _ := c.withTx(ctx, conn, 0)
	res, err = c.Exec(onConn, query)
	if c.Dialect != DialectSQLite {
		discardConn(conn)
		return res, false, err
	}
	if c.file != nil && c.file.moved(conn) {
		if err == nil {
			err = ErrDatabaseReplaced
		}
		return res, false, err
	}
	// SQLite says whether a transaction is open when another one is to begin
	after, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if _, begin := conn.ExecContext(after, "BEGIN"); begin != nil {
		leftOpen = strings.Contains(begin.Error(), "within a transaction")
	}
	if _, rollback := conn.ExecContext(after, "ROLLBACK"); rollback != nil {
		discardConn(conn)
	}
	return res, leftOpen, err
}

// noteQuery tells the profiler of the request ctx belongs to (if any) about a statement: see lyn.NoteQuery.
func (c *Connection) noteQuery(ctx context.Context, query string, args []any, dur time.Duration, err error, rows int) {
	if !lyn.NotingQueries(ctx) {
		return
	}
	bindings := RedactArgs(args)
	if c.LogBindings && len(args) > 0 {
		bindings = append([]any(nil), args...)
	}
	if bindings == nil {
		bindings = []any{}
	}
	note := lyn.QueryNote{
		Connection: c.Name, SQL: query, Bindings: bindings, Rows: rows, DurationMs: float64(dur.Microseconds()) / 1000.0,
		Time: float64(time.Now().UnixMicro()) / 1e6,
	}
	if err != nil {
		note.Error = err.Error()
	}
	lyn.NoteQuery(ctx, note)
}

// QueryRows runs a SELECT SQL statement and returns rows as []map[string]any.
func (c *Connection) QueryRows(ctx context.Context, query string, args ...any) ([]map[string]any, error) {
	start := time.Now()
	var out []map[string]any
	ran := false
	err := c.run(ctx, func(on sqlExecutor) error {
		rows, err := on.QueryContext(ctx, query, args...)
		c.recordQuery(ctx, query, args, time.Since(start), err)
		if err != nil {
			return err
		}
		defer rows.Close()
		ran = true
		out, err = scanRows(rows)
		return err
	})
	if !ran {
		c.noteQuery(ctx, query, args, time.Since(start), err, -1)
		return nil, err
	}
	c.noteQuery(ctx, query, args, time.Since(start), nil, len(out))
	return out, err
}

func scanRows(rows *sql.Rows) (out []map[string]any, err error) {
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		row := make(map[string]any, len(cols))
		for i, col := range cols {
			if b, ok := vals[i].([]byte); ok {
				row[col] = string(b)
			} else {
				row[col] = vals[i]
			}
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// QuoteName quotes the exact name of a table or column that the database itself gave (see Tables and Columns),
// whatever characters it has: `order-items`, quotes, spaces, other alphabets. For names that come from a request or
// from code, QuoteIdent (which the query builder uses) refuses everything but plain identifiers.
func (c *Connection) QuoteName(name string) string {
	switch c.Dialect {
	case DialectMySQL:
		return "`" + strings.ReplaceAll(name, "`", "``") + "`"
	case DialectSQLServer:
		return "[" + strings.ReplaceAll(name, "]", "]]") + "]"
	}
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// QuoteIdent strictly validates and quotes a SQL identifier (table, col, or table.col).
func (c *Connection) QuoteIdent(ident string) (string, error) {
	if ident == "*" {
		return "*", nil
	}
	parts := strings.Split(ident, ".")
	if len(parts) > 2 {
		return "", fmt.Errorf("invalid SQL identifier %q", ident)
	}
	openQ, closeQ := `"`, `"`
	switch c.Dialect {
	case DialectMySQL:
		openQ, closeQ = "`", "`"
	case DialectSQLServer:
		openQ, closeQ = "[", "]"
	}
	out := make([]string, len(parts))
	for i, p := range parts {
		if p == "*" && i == len(parts)-1 {
			out[i] = "*"
			continue
		}
		if !isSafeIdent(p) {
			return "", fmt.Errorf("invalid SQL identifier %q", ident)
		}
		out[i] = openQ + p + closeQ
	}
	return strings.Join(out, "."), nil
}

func isSafeIdent(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i, r := range s {
		if i == 0 {
			if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '_') {
				return false
			}
		} else {
			if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_') {
				return false
			}
		}
	}
	return true
}

func (c *Connection) placeholder(index int) string {
	switch c.Dialect {
	case DialectPostgres:
		return fmt.Sprintf("$%d", index)
	case DialectSQLServer:
		return fmt.Sprintf("@p%d", index)
	default:
		return "?"
	}
}
