package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// textDriver is a stand-in for a SQLite driver: a connection keeps a file open and writes each statement into it, a
// query gives the file's lines back. (integration/sqlite_test.go does the same with SQLite itself.)
type textDriver struct{ mu sync.Mutex }

var (
	textFiles = &textDriver{}
	onText    func(statement string) // runs before each statement
)

func init() { sql.Register("sqlitetext", textFiles) }

func (d *textDriver) Open(dsn string) (driver.Conn, error) {
	path, _, _ := strings.Cut(strings.TrimPrefix(dsn, "file:"), "?")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	return &textConn{f}, nil
}

type textConn struct{ f *os.File }

func (c *textConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *textConn) Close() error                        { return c.f.Close() }
func (c *textConn) Begin() (driver.Tx, error)           { return textTx{}, nil }

type textTx struct{}

func (textTx) Commit() error   { return nil }
func (textTx) Rollback() error { return nil }

func (c *textConn) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	if onText != nil {
		onText(q)
	}
	if q == "FAIL" {
		return nil, errors.New("it failed")
	}
	if strings.HasPrefix(q, "write ") {
		_, err := c.f.WriteString(strings.TrimPrefix(q, "write ") + "\n")
		return driver.RowsAffected(1), err
	}
	return driver.RowsAffected(0), nil
}

func (c *textConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	b, err := io.ReadAll(io.NewSectionReader(c.f, 0, 1<<20))
	return &textRows{strings.Fields(string(b))}, err
}

type textRows struct{ lines []string }

func (r *textRows) Columns() []string { return []string{"line"} }
func (r *textRows) Close() error      { return nil }
func (r *textRows) Next(dest []driver.Value) error {
	if len(r.lines) == 0 {
		return io.EOF
	}
	dest[0], r.lines = r.lines[0], r.lines[1:]
	return nil
}

func textLines(t *testing.T, c *Connection) string {
	t.Helper()
	rows, err := c.QueryRows(context.Background(), "read")
	if err != nil {
		t.Fatal(err)
	}
	var all []string
	for _, r := range rows {
		all = append(all, r["line"].(string))
	}
	return strings.Join(all, " ")
}

func openText(t *testing.T) (c *Connection, path string, replace func(content string)) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "app.sqlite")
	put := func(content string) {
		if err := os.WriteFile(path+".new", []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".new", path); err != nil {
			t.Fatal(err)
		}
	}
	put("old\n")
	Register("sqlitetext", path, t.Name())
	c = Get(t.Name())
	t.Cleanup(func() { onText = nil; _ = c.DB.Close() })
	return c, path, put
}

func TestAReplacedFileIsOpenedAgain(t *testing.T) {
	ctx := context.Background()
	c, path, replace := openText(t)
	if got := textLines(t, c); got != "old" {
		t.Fatal(got)
	}
	replace("copy\n")
	if _, err := c.Exec(ctx, "write one"); err != nil || textLines(t, c) != "copy one" {
		t.Errorf("%v %q", err, textLines(t, c))
	}
	// Replaced while a write waits: it is written into the new file, once
	onText = func(q string) {
		if q == "write two" {
			onText = nil
			replace("third\n")
		}
	}
	if _, err := c.Exec(ctx, "write two"); err != nil || textLines(t, c) != "third two" {
		t.Errorf("%v %q", err, textLines(t, c))
	}
	// ... and so for a transaction that waits to begin
	onText = func(q string) {
		if q == "BEGIN IMMEDIATE" {
			onText = nil
			replace("fourth\n")
		}
	}
	err := c.TransactionWithOptions(ctx, TxOptions{Immediate: true}, func(tx context.Context) error {
		_, err := c.Exec(tx, "write three")
		return err
	})
	if err != nil || textLines(t, c) != "fourth three" {
		t.Errorf("%v %q", err, textLines(t, c))
	}
	// One that ended in the old file is no success, and its callbacks don't run
	for _, immediate := range []bool{false, true} {
		ran := false
		err := c.TransactionWithOptions(ctx, TxOptions{Immediate: immediate}, func(tx context.Context) error {
			c.AfterCommit(tx, func(context.Context) { ran = true })
			_, err := c.Exec(tx, "write lost")
			replace("fifth\n")
			return err
		})
		if !errors.Is(err, ErrDatabaseReplaced) || ran || textLines(t, c) != "fifth" {
			t.Errorf("immediate %v: %v, ran %v, %q", immediate, err, ran, textLines(t, c))
		}
	}
	if err := c.Transaction(ctx, func(tx context.Context) error { _, err := c.Exec(tx, "write six"); return err }); err != nil || textLines(t, c) != "fifth six" {
		t.Errorf("%v %q", err, textLines(t, c))
	}
	// Deleted: a new file
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got := textLines(t, c); got != "" {
		t.Errorf("after the file was deleted: %q", got)
	}
	// Errors of the statement itself stay
	if _, err := c.Exec(ctx, "FAIL"); err == nil || err.Error() != "it failed" {
		t.Error(err)
	}
	done, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c.Exec(done, "write x"); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	for _, immediate := range []bool{false, true} {
		if err := c.TransactionWithOptions(done, TxOptions{Immediate: immediate}, func(context.Context) error { return nil }); !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	}
	// A folder that can't be looked into: the open connections go on
	if os.Getuid() != 0 {
		_ = os.Chmod(filepath.Dir(path), 0)
		_, err = c.Exec(ctx, "write seen")
		_ = os.Chmod(filepath.Dir(path), 0o700)
		if err != nil {
			t.Error(err)
		}
	}
}

func TestSQLiteFilePath(t *testing.T) {
	wd, _ := os.Getwd()
	for dsn, want := range map[string]string{
		"/a/b.db": "/a/b.db", "/a/b.db?_pragma=x": "/a/b.db", "file:/a/b.db?cache=shared": "/a/b.db", "file:///a/b%20c.db": "/a/b c.db",
		"file://localhost/a/b.db": "/a/b.db", "file:/a/%zz.db": "/a/%zz.db", "data/app.db": filepath.Join(wd, "data/app.db"), "file:app.db": filepath.Join(wd, "app.db"),
		"": "", ":memory:": "", "file::memory:?cache=shared": "", "file:x?mode=memory&cache=shared": "", "file:x?vfs=mine": "",
	} {
		if got := sqliteFilePath(dsn); got != want {
			t.Errorf("%s: %q, want %q", dsn, got, want)
		}
	}
	if c, err := Connect("sqlitetext", ":memory:", t.Name()); err != nil || c.file != nil {
		t.Errorf("memory: %v %v", c, err)
	} else {
		_ = c.DB.Close()
		_ = os.Remove(":memory:")
	}
	if _, err := Connect("nobody", "/a/b.db"); err == nil {
		t.Error("an unknown driver")
	}
}

// The write-ahead log of the file that is gone is taken away: SQLite would play it into the new one. A log that came with
// the new file, or that another process has begun since, stays.
func TestTheLogOfAReplacedFile(t *testing.T) {
	ctx := context.Background()
	c, path, replace := openText(t)
	log := path + "-wal"
	write := func(name, salts string) {
		t.Helper()
		if err := os.WriteFile(name, []byte("0123456789abcdef"+salts+"rest"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	there := func() bool { _, err := os.Stat(log); return err == nil }

	write(log, "salts--1")
	write(path+"-shm", "")
	if _, err := c.Exec(ctx, "write a"); err != nil {
		t.Fatal(err)
	}
	_ = textLines(t, c)
	if !there() {
		t.Fatal("a log in use was deleted")
	}
	replace("copy\n")
	if got := textLines(t, c); got != "copy" || there() {
		t.Errorf("%q, the old log is there: %v", got, there())
	}
	if _, err := os.Stat(path + "-shm"); err == nil {
		t.Error("its index is there")
	}

	// The same file with another log's numbers in it: another process began it
	write(log, "salts--2")
	_, _ = c.Exec(ctx, "write b")
	replace("copy\n")
	write(log, "salts--3")
	if _ = textLines(t, c); !there() {
		t.Error("another process's log was deleted")
	}
	// A log that came with the new file
	_, _ = c.Exec(ctx, "write c")
	replace("copy\n")
	write(path+".new-wal", "salts--3")
	_ = os.Rename(path+".new-wal", log)
	if _ = textLines(t, c); !there() {
		t.Error("the new file's log was deleted")
	}
	// The next process: what it knows is in the note
	fresh := func() {
		t.Helper()
		again, err := Connect("sqlitetext", path, "fresh_"+t.Name())
		if err != nil {
			t.Fatal(err)
		}
		defer again.DB.Close()
		_ = textLines(t, again)
	}
	write(log, "salts--4")
	_, _ = c.Exec(ctx, "write d")
	if fresh(); !there() {
		t.Error("the log of the file that is there was deleted")
	}
	replace("copy\n")
	write(log, "salts--5")
	if fresh(); !there() {
		t.Error("a log that the note doesn't name was deleted")
	}
	write(log, "salts--4")
	if fresh(); there() {
		t.Error("the replaced file's log was kept")
	}
	if fresh(); there() {
		t.Error("a log out of nothing")
	}
	if walSalts(path+"-none") != "" || walSalts(path) != "" {
		t.Error("numbers of a file without them")
	}
}

type valueConn struct{ driver.Conn }

func TestConnectionsThatCantBeToldApart(t *testing.T) {
	f := &sqliteFile{path: filepath.Join(t.TempDir(), "x"), files: map[uintptr]os.FileInfo{}}
	f.note(valueConn{}, nil)
	if len(f.files) != 0 || !f.has(valueConn{}) {
		t.Error("a connection that is no pointer")
	}
	for i := range maxKnownConns {
		f.files[uintptr(i+1)] = nil
	}
	conn := &textConn{}
	f.note(conn, nil)
	if len(f.files) != 1 || !f.has(conn) {
		t.Errorf("%d kept", len(f.files))
	}
}

// Statements that still run in the old file get a moment to end: they would delete the journal of the new one.
func TestANewFileIsLeftAloneForAMoment(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.sqlite")
	put := func(text string) {
		t.Helper()
		if err := errors.Join(os.WriteFile(path+".next", []byte(text), 0o600), os.Rename(path+".next", path)); err != nil {
			t.Fatal(err)
		}
	}
	f, ctx := &sqliteFile{path: path}, context.Background()
	took := func() time.Duration {
		t.Helper()
		start := time.Now()
		if err := f.settle(ctx); err != nil {
			t.Fatal(err)
		}
		return time.Since(start)
	}
	settled := func() bool { return f.settled.IsZero() }
	if took(); !settled() { // (no file yet)
		t.Error("waited for a file that isn't there")
	}
	put("one")
	if took(); !settled() {
		t.Error("waited for the first file")
	}
	put("two")
	if d := took(); d < settleTime-20*time.Millisecond {
		t.Errorf("another file is opened after %v", d)
	}
	until := f.settled
	if took(); f.settled != until {
		t.Error("waited twice for the same file")
	}
	put("three")
	ended, cancel := context.WithCancel(ctx)
	cancel()
	if err := f.settle(ended); !errors.Is(err, context.Canceled) {
		t.Errorf("a request that went away: %v", err)
	}
}
