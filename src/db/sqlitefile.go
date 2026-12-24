package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"
)

// A pooled SQLite connection keeps the file it opened. When that file is replaced (a copy is put back with mv) or
// deleted, the connection would go on reading and writing a file nobody sees any more, until the app is restarted.
// sqliteFile notices it before each statement and lets the pool open the new file.
type sqliteFile struct {
	path string

	mu    sync.Mutex
	files map[uintptr]os.FileInfo // the file each driver connection has open, by the connection's address
	wal   os.FileInfo             // the write-ahead log as this process last saw it, with its salts
	salts string
	noted string // what this process wrote last to the note about the log (logNote)

	last    os.FileInfo // the file at the path when a connection was opened last
	settled time.Time   // from when on a file that was put there is opened
}

// maxKnownConns bounds files: closed connections stay in it until their address is used again.
const maxKnownConns = 1000

// sqliteFilePath returns the file that a SQLite DSN names, or "" for a database in memory.
func sqliteFilePath(dsn string) string {
	path, query, _ := strings.Cut(dsn, "?")
	if rest, ok := strings.CutPrefix(path, "file:"); ok {
		if q, err := url.ParseQuery(query); err == nil && (q.Get("mode") == "memory" || q.Get("vfs") != "") {
			return ""
		}
		if strings.HasPrefix(rest, "//") { // file://localhost/a.db, file:///a.db
			_, after, _ := strings.Cut(rest[2:], "/")
			rest = "/" + after
		}
		path = rest
		if p, err := url.PathUnescape(rest); err == nil {
			path = p
		}
	}
	if path == "" || strings.HasPrefix(path, ":memory:") {
		return ""
	}
	if abs, err := filepath.Abs(path); err == nil {
		return abs // the app may change its working folder later
	}
	return path
}

// openPool is sql.Open. For a SQLite file it also returns what keeps the pool on the file its path names.
func openPool(driverName, dsn string) (*sql.DB, *sqliteFile, error) {
	pool, err := sql.Open(driverName, dsn)
	if err != nil {
		return nil, nil, err
	}
	path := ""
	if detectDialect(driverName) == DialectSQLite {
		path = sqliteFilePath(dsn)
	}
	if path == "" {
		return pool, nil, nil
	}
	var open driver.Connector = dsnConnector{pool.Driver(), dsn}
	if d, ok := pool.Driver().(driver.DriverContext); ok {
		if open, err = d.OpenConnector(dsn); err != nil {
			return nil, nil, err
		}
	}
	_ = pool.Close() // (it opened nothing yet)
	f := &sqliteFile{path: path, files: map[uintptr]os.FileInfo{}}
	return sql.OpenDB(&fileConnector{open, f, !strings.Contains(strings.ToLower(dsn), "busy_timeout")}), f, nil
}

type dsnConnector struct {
	driver driver.Driver
	dsn    string
}

func (c dsnConnector) Connect(context.Context) (driver.Conn, error) { return c.driver.Open(c.dsn) }
func (c dsnConnector) Driver() driver.Driver                        { return c.driver }

type fileConnector struct {
	driver.Connector
	file *sqliteFile
	wait bool // the DSN doesn't say how long to wait for another writer
}

// Connect opens a connection, notes which file it has, and says what SQLite wants to hear per connection: to wait up to
// 5 seconds while another process (a queue worker, say) writes, where it would fail at once, and to enforce foreign keys.
func (c *fileConnector) Connect(ctx context.Context) (driver.Conn, error) {
	if err := c.file.settle(ctx); err != nil {
		return nil, err
	}
	c.file.dropOldLog()
	before, _ := os.Stat(c.file.path)
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	if x, ok := conn.(driver.ExecerContext); ok {
		if c.wait {
			_, _ = x.ExecContext(ctx, "PRAGMA busy_timeout = 5000", nil)
		}
		_, _ = x.ExecContext(ctx, "PRAGMA foreign_keys = ON", nil)
	}
	after, _ := os.Stat(c.file.path)
	if before != nil && !os.SameFile(before, after) {
		after = nil // replaced at this very moment: which one it has isn't known
	}
	c.file.note(conn, after)
	return conn, nil
}

func (f *sqliteFile) note(conn driver.Conn, info os.FileInfo) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.files) >= maxKnownConns {
		clear(f.files)
	}
	if v := reflect.ValueOf(conn); v.Kind() == reflect.Pointer {
		f.files[v.Pointer()] = info
	}
}

// has reports whether conn has the file open that is at the path now. A driver whose connections can't be told apart is
// left alone.
func (f *sqliteFile) has(conn any) bool {
	v := reflect.ValueOf(conn)
	if v.Kind() != reflect.Pointer {
		return true
	}
	now, err := os.Stat(f.path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return true // it can't be told (a folder without the right to look): SQLite says what is wrong
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	info := f.files[v.Pointer()]
	if info == nil && now == nil {
		return true // no file so far
	}
	return info != nil && now != nil && os.SameFile(info, now)
}

// noteLog remembers the write-ahead log that belongs to the file this process uses.
func (f *sqliteFile) noteLog() {
	info, err := os.Stat(f.path + "-wal")
	if err != nil {
		return // no log, the usual case
	}
	salts := walSalts(f.path + "-wal")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.wal, f.salts = info, salts
	if now, err := os.Stat(f.path); err != nil || f.last == nil || !os.SameFile(f.last, now) {
		return // replaced since the statement: the log isn't of the file that is there now
	}
	if note := logNote(f.last, info, salts); note != "" && note != f.noted && os.WriteFile(f.path+noteEnding, []byte(note), 0o600) == nil {
		f.noted = note
	}
}

// noteEnding is the ending of a small file next to a database with a write-ahead log. It says which file the log belongs
// to, for a process that opens the database after a copy was moved to its place, and before the others noticed or after they
// were killed: SQLite finds the log by its name alone and would play it into the copy.
const noteEnding = "-lyn"

// logNote is the content of that file, "" where files have no number (Windows, which doesn't replace an open file).
func logNote(file, log os.FileInfo, salts string) string {
	of, its := fileNumber(file), fileNumber(log)
	if of == "" || its == "" || salts == "" {
		return ""
	}
	return fmt.Sprintf("%s\n%s %x\n", of, its, salts)
}

// foreignLog reports whether the log next to now, the file at the path, is noted as another file's. A log or a database that
// was copied has a number of its own: then nothing is known.
func (f *sqliteFile) foreignLog(now os.FileInfo) bool {
	text, err := os.ReadFile(f.path + noteEnding)
	if err != nil {
		return false
	}
	log, err := os.Stat(f.path + "-wal")
	if err != nil {
		return false
	}
	of, its, _ := strings.Cut(string(text), "\n")
	own, itsNow, ok := strings.Cut(logNote(now, log, walSalts(f.path+"-wal")), "\n")
	return ok && its == itsNow && of != own
}

// settleTime is how long nobody opens a file that took the place of another one. SQLite's journal has a name made of the
// file's: a statement that still runs in the old file, in this process or another, deletes the journal of the new one.
const settleTime = 150 * time.Millisecond

func (f *sqliteFile) settle(ctx context.Context) error {
	now, err := os.Stat(f.path)
	f.mu.Lock()
	if err == nil {
		if f.last != nil && !os.SameFile(f.last, now) {
			f.settled = time.Now().Add(settleTime)
		}
		f.last = now
	}
	wait := time.Until(f.settled)
	f.mu.Unlock()
	if wait <= 0 {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(wait):
		return nil
	}
}

// dropOldLog deletes the log that a replaced file left behind: SQLite would play it into the new file. It must be the
// very log that this process or, by the note, another one wrote to; one that came with the new file, or that another process
// has begun since, stays.
func (f *sqliteFile) dropOldLog() {
	f.mu.Lock()
	defer f.mu.Unlock()
	now, err := os.Stat(f.path)
	if err == nil && f.foreignLog(now) {
		_ = os.Remove(f.path + "-shm") // (first: a log without it is read from its beginning)
		_ = os.Remove(f.path + "-wal")
	}
	if f.wal == nil {
		return
	}
	for _, info := range f.files {
		if err == nil && info != nil && os.SameFile(info, now) {
			return // the file is the one the log belongs to
		}
	}
	log := f.path + "-wal"
	if info, err := os.Stat(log); err == nil && os.SameFile(info, f.wal) && f.salts != "" && walSalts(log) == f.salts {
		_ = os.Remove(log)
		_ = os.Remove(f.path + "-shm")
	}
	f.wal, f.salts = nil, ""
	clear(f.files)
}

// walSalts returns the random numbers in the head of a write-ahead log, which tell one log from the next.
func walSalts(path string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	b := make([]byte, 8)
	if _, err := file.ReadAt(b, 16); err != nil {
		return ""
	}
	return string(b)
}

// Conn takes one connection out of the pool, for statements that must run on the same one. Close gives it back. For a
// SQLite file it has the file open that is at the database's path now.
func (c *Connection) Conn(ctx context.Context) (*sql.Conn, error) {
	for try := 1; ; try++ {
		conn, err := c.DB.Conn(ctx)
		if err != nil || c.file == nil || !c.file.moved(conn) || try == maxKnownConns {
			return conn, err
		}
		_ = conn.Close()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
}

// moved reports whether conn has another file open than the one at the path. Such a connection is closed for good.
func (f *sqliteFile) moved(conn *sql.Conn) bool {
	moved := false
	_ = conn.Raw(func(c any) error {
		if moved = !f.has(c); moved {
			return driver.ErrBadConn
		}
		return nil
	})
	return moved
}

// run gives do the transaction of ctx, or else the pool. A statement that ended in a SQLite file which was replaced
// meanwhile (it may have waited for a lock) runs again in the new one: what it did in the old one is gone.
func (c *Connection) run(ctx context.Context, do func(sqlExecutor) error) error {
	if st := c.txFor(ctx); st != nil {
		return do(st.exec)
	}
	if c.file == nil {
		return do(c.DB)
	}
	for try := 1; ; try++ {
		conn, err := c.Conn(ctx)
		if err != nil {
			return err
		}
		err = do(conn)
		moved := c.file.moved(conn)
		_ = conn.Close()
		if !moved || try == 3 || ctx.Err() != nil {
			return err
		}
	}
}

// ErrDatabaseReplaced is what a transaction returns when its SQLite file was replaced before it ended: what it wrote is
// in the old file, which is gone. Running the transaction again writes it to the new one.
var ErrDatabaseReplaced = errors.New("db: the database file was replaced during the transaction, which must run again")
