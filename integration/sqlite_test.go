package integration

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/lynjsx/lyn-go/src/db"
)

// openFile opens a SQLite file as an app does.
func openFile(t *testing.T, path, options string) *db.Connection {
	t.Helper()
	conn, err := db.Connect("sqlite", path+options, "sqlite_"+t.Name())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.DB.Close() })
	return conn
}

// noteFile makes a database with one note in it.
func noteFile(t *testing.T, path, text string) {
	t.Helper()
	conn, err := db.Connect("sqlite", path, "maker_"+t.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.DB.Close()
	run(t, conn, "CREATE TABLE notes (id INTEGER PRIMARY KEY, text TEXT)")
	run(t, conn, "INSERT INTO notes (text) VALUES (?)", text)
}

func run(t *testing.T, conn *db.Connection, sql string, args ...any) {
	t.Helper()
	if _, err := conn.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func notes(t *testing.T, conn *db.Connection) string {
	t.Helper()
	rows, err := conn.QueryRows(context.Background(), "SELECT text FROM notes ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	all := ""
	for _, r := range rows {
		all += r["text"].(string) + " "
	}
	return all
}

// A copy put back over the database's file is what the running app reads and writes from then on, without a restart.
func TestSQLiteFileReplacedWhileRunning(t *testing.T) {
	for name, options := range map[string]string{"journal": "?_pragma=busy_timeout(5000)", "wal": "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=wal_autocheckpoint(0)"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			live, backup := filepath.Join(dir, "app.sqlite"), filepath.Join(dir, "backup.sqlite")
			noteFile(t, live, "old")
			noteFile(t, backup, "copy")
			conn := openFile(t, live, options)

			// Several connections of the pool have the old file, one of them busy
			var held sync.WaitGroup
			hold, taken := make(chan struct{}), make(chan struct{}, 3)
			for range 3 {
				held.Add(1)
				go func() {
					defer held.Done()
					c, err := conn.Conn(context.Background())
					if err != nil {
						t.Error(err)
						taken <- struct{}{}
						return
					}
					_, _ = c.ExecContext(context.Background(), "SELECT 1")
					taken <- struct{}{}
					<-hold
					_ = c.Close()
				}()
			}
			for range 3 {
				<-taken
			}
			run(t, conn, "INSERT INTO notes (text) VALUES ('more')")
			if got := notes(t, conn); got != "old more " {
				t.Fatalf("before: %q", got)
			}
			if err := os.Rename(backup, live); err != nil {
				t.Fatal(err)
			}
			if got := notes(t, conn); got != "copy " {
				t.Errorf("after the copy was put back: %q", got)
			}
			close(hold)
			held.Wait()
			for i := range 6 {
				run(t, conn, "INSERT INTO notes (text) VALUES ('new')")
				if got := notes(t, conn); len(got) != len("copy ")+4*(i+1) {
					t.Errorf("write %d: %q", i, got)
				}
			}
			err := conn.Transaction(context.Background(), func(ctx context.Context) error {
				_, err := conn.Exec(ctx, "INSERT INTO notes (text) VALUES ('tx')")
				return err
			})
			if err != nil {
				t.Error(err)
			}
			// Another program sees it all
			other, err := db.Connect("sqlite", live, "other_"+t.Name())
			if err != nil {
				t.Fatal(err)
			}
			defer other.DB.Close()
			if got := notes(t, other); got != "copy new new new new new new tx " {
				t.Errorf("in the file: %q", got)
			}
			if rows, err := other.QueryRows(context.Background(), "PRAGMA integrity_check"); err != nil || rows[0]["integrity_check"] != "ok" {
				t.Errorf("%v %v", rows, err)
			}
		})
	}
}

// A process that opens the copy before the one that wrote to the old file has noticed, or after that one was killed: the log
// that is still there is the old file's. SQLite would play it into the copy.
func TestSQLiteFileReplacedForAnotherProcess(t *testing.T) {
	const options = "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=wal_autocheckpoint(0)"
	for _, known := range []bool{false, true} { // (whether the second one has read the old file)
		dir := t.TempDir()
		live, backup := filepath.Join(dir, "app.sqlite"), filepath.Join(dir, "backup.sqlite")
		noteFile(t, live, "old")
		noteFile(t, backup, "copy")
		writer := openFile(t, live, options)
		run(t, writer, "INSERT INTO notes (text) VALUES ('more')")
		second, err := db.Connect("sqlite", live+options, "second_"+t.Name())
		if err != nil {
			t.Fatal(err)
		}
		defer second.DB.Close()
		if known {
			_ = notes(t, second)
		}
		if err := os.Rename(backup, live); err != nil {
			t.Fatal(err)
		}
		if got := notes(t, second); got != "copy " {
			t.Errorf("known %v: the second process reads %q", known, got)
			continue
		}
		run(t, second, "INSERT INTO notes (text) VALUES ('new')")
		run(t, writer, "INSERT INTO notes (text) VALUES ('newer')")
		if a, b := notes(t, writer), notes(t, second); a != "copy new newer " || b != a {
			t.Errorf("known %v: %q and %q", known, a, b)
		}
		if rows, err := writer.QueryRows(context.Background(), "PRAGMA integrity_check"); err != nil || rows[0]["integrity_check"] != "ok" {
			t.Errorf("known %v: %v %v", known, rows, err)
		}
	}
}

// A folder that is copied with the log in it, or moved, keeps what is in the log.
func TestSQLiteFolderCopiedWithItsLog(t *testing.T) {
	const options = "?_pragma=journal_mode(WAL)&_pragma=wal_autocheckpoint(0)"
	root := t.TempDir()
	from, to, moved := filepath.Join(root, "a"), filepath.Join(root, "b"), filepath.Join(root, "c")
	if err := os.Mkdir(from, 0o755); err != nil {
		t.Fatal(err)
	}
	noteFile(t, filepath.Join(from, "app.sqlite"), "old")
	conn := openFile(t, filepath.Join(from, "app.sqlite"), options)
	run(t, conn, "INSERT INTO notes (text) VALUES ('more')")
	if err := os.CopyFS(to, os.DirFS(from)); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(filepath.Join(root, "d"), os.DirFS(from)); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(root, "d"), moved); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{to, moved} {
		if got := notes(t, openFile(t, filepath.Join(dir, "app.sqlite"), options)); got != "old more " {
			t.Errorf("%s: %q", filepath.Base(dir), got)
		}
	}
}

// A file that is deleted is made anew; nothing is written into the one that is gone.
func TestSQLiteFileDeletedWhileRunning(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.sqlite")
	noteFile(t, path, "old")
	conn := openFile(t, path, "")
	_ = notes(t, conn)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(context.Background(), "INSERT INTO notes (text) VALUES ('lost')"); err == nil {
		t.Error("written into a file that is gone")
	}
	run(t, conn, "CREATE TABLE notes (id INTEGER PRIMARY KEY, text TEXT)")
	run(t, conn, "INSERT INTO notes (text) VALUES ('kept')")
	if got := notes(t, conn); got != "kept " {
		t.Errorf("%q", got)
	}
}

// A damaged file answers with its error, and the app goes on as soon as a good copy is there.
func TestSQLiteFileDamaged(t *testing.T) {
	dir := t.TempDir()
	live, backup, broken := filepath.Join(dir, "app.sqlite"), filepath.Join(dir, "backup.sqlite"), filepath.Join(dir, "broken.sqlite")
	noteFile(t, live, "old")
	noteFile(t, backup, "copy")
	if err := os.WriteFile(broken, []byte("this is no database, whatever its name says, and it is long enough to be read as one"), 0o600); err != nil {
		t.Fatal(err)
	}
	conn := openFile(t, live, "")
	_ = notes(t, conn)
	if err := os.Rename(broken, live); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.QueryRows(context.Background(), "SELECT text FROM notes"); err == nil {
		t.Error("a damaged file was read")
	}
	if err := os.Rename(backup, live); err != nil {
		t.Fatal(err)
	}
	if got := notes(t, conn); got != "copy " {
		t.Errorf("%q", got)
	}
}

// A write that waits for another program's transaction while the file is replaced goes to the new file; a transaction
// that ends in the old one says so.
func TestSQLiteWriteThatWaitsWhileTheFileIsReplaced(t *testing.T) {
	dir := t.TempDir()
	live, backup := filepath.Join(dir, "app.sqlite"), filepath.Join(dir, "backup.sqlite")
	noteFile(t, live, "old")
	noteFile(t, backup, "copy")
	conn := openFile(t, live, "?_pragma=busy_timeout(5000)")
	_ = notes(t, conn)
	other, err := db.Connect("sqlite", live, "blocker")
	if err != nil {
		t.Fatal(err)
	}
	defer other.DB.Close()
	block, err := other.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer block.Close()
	if _, err := block.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 2)
	go func() {
		_, err := conn.Exec(context.Background(), "INSERT INTO notes (text) VALUES ('waited')")
		done <- err
	}()
	go func() {
		done <- conn.TransactionWithOptions(context.Background(), db.TxOptions{Immediate: true}, func(ctx context.Context) error {
			_, err := conn.Exec(ctx, "INSERT INTO notes (text) VALUES ('waited')")
			return err
		})
	}()
	time.Sleep(300 * time.Millisecond)
	if err := os.Rename(backup, live); err != nil {
		t.Fatal(err)
	}
	if _, err := block.ExecContext(context.Background(), "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	if got := notes(t, conn); got != "copy waited waited " {
		t.Errorf("%q", got)
	}

	noteFile(t, backup, "third")
	for _, immediate := range []bool{false, true} {
		err = conn.TransactionWithOptions(context.Background(), db.TxOptions{Immediate: immediate}, func(ctx context.Context) error {
			_, err := conn.Exec(ctx, "UPDATE notes SET text = 'lost'")
			if err == nil && immediate {
				noteFile(t, backup, "fourth")
			}
			return errors.Join(err, os.Rename(backup, live))
		})
		if err == nil {
			t.Error("a transaction in the file that is gone was reported as done")
		}
	}
	if got := notes(t, conn); got != "fourth " {
		t.Errorf("%q", got)
	}
}

// SQLite checks foreign keys per connection: each of the pool's must have it on, not only the first.
func TestSQLiteForeignKeysOnEveryConnection(t *testing.T) {
	conn := openFile(t, filepath.Join(t.TempDir(), "app.sqlite"), "")
	for range 3 {
		c, err := conn.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		var on int
		if err := c.QueryRowContext(context.Background(), "PRAGMA foreign_keys").Scan(&on); err != nil || on != 1 {
			t.Errorf("foreign keys %d %v", on, err)
		}
	}
}

// Two processes write to the same file, a web server and a queue worker say: the second one waits for the first, also when
// the DSN is just the file's path, as lyn.json's "database" is.
func TestSQLiteWaitsForAnotherWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.sqlite")
	ctx := ctxT(t, time.Minute)
	conn := openFile(t, path, "")
	if _, err := conn.Exec(ctx, "CREATE TABLE notes (id INTEGER PRIMARY KEY, title TEXT)"); err != nil {
		t.Fatal(err)
	}
	other, err := sql.Open("sqlite", path) // as another process has it
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	other.SetMaxOpenConns(1)
	if _, err := other.Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() {
		time.Sleep(300 * time.Millisecond)
		_, err := other.Exec("COMMIT")
		ended <- err
	}()
	if _, err := conn.Exec(ctx, "INSERT INTO notes (title) VALUES ('waited')"); err != nil {
		t.Errorf("a write while another process writes: %v", err)
	}
	if err := <-ended; err != nil {
		t.Fatal(err)
	}

	// What the DSN says stays
	var ms int
	if err := openFile(t, path, "?_pragma=busy_timeout(1234)").DB.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&ms); err != nil || ms != 1234 {
		t.Errorf("busy_timeout from the DSN: %d, %v", ms, err)
	}
}

// Limit(1) then Delete once removed every row that matched.
func TestALimitNeverTurnsIntoADeleteOfAll(t *testing.T) {
	conn := openFile(t, filepath.Join(t.TempDir(), "app.db"), "")
	ctx := context.Background()
	run(t, conn, "CREATE TABLE notes (id INTEGER PRIMARY KEY, text TEXT)")
	run(t, conn, "INSERT INTO notes (text) VALUES ('a'), ('b'), ('c')")
	q := conn.Table("notes").Where("id", ">", 0)
	for part, query := range map[string]*db.Query{
		"limit": q.Limit(1), "offset": q.Offset(1), "join": q.Join("notes", "notes.id", "notes.id"), "group": q.GroupBy("text"),
	} {
		if _, err := query.Delete(ctx); err == nil {
			t.Errorf("delete after %s: no error", part)
		}
		if _, err := query.Update(ctx, map[string]any{"text": "x"}); err == nil {
			t.Errorf("update after %s: no error", part)
		}
	}
	if got := notes(t, conn); got != "a b c " {
		t.Fatalf("notes: %q", got)
	}
	ids, err := q.OrderBy("id", "ASC").Limit(1).Pluck(ctx, "id")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Table("notes").WhereIn("id", ids).Delete(ctx); err != nil {
		t.Fatal(err)
	}
	if got := notes(t, conn); got != "b c " {
		t.Fatalf("notes: %q", got)
	}
}
