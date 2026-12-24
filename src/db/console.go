package db

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/lynjsx/lyn-go/lyn"
)

// MigrationsDir is the folder of `.sql` files that `lyn make:migration` writes to and DefaultMigrator
// reads, relative to the working directory. A folder that doesn't exist holds no migrations.
var MigrationsDir = "database/migrations"

var (
	registeredMu         sync.Mutex
	registeredMigrations []Migration
)

// RegisterMigrations adds migrations written in Go to DefaultMigrator. Call it from an init function; two
// migrations with the same name panic.
func RegisterMigrations(migrations ...Migration) {
	registeredMu.Lock()
	defer registeredMu.Unlock()
	for _, m := range migrations {
		for _, have := range registeredMigrations {
			if have.Name == m.Name {
				panic(fmt.Sprintf("db: migration %q is registered twice", m.Name))
			}
		}
		registeredMigrations = append(registeredMigrations, m)
	}
}

// DefaultMigrator runs the files in MigrationsDir and the migrations given to RegisterMigrations on conn
// (nil: the default connection). `lyn migrate`, `migrate:rollback` and `migrate:status` use it.
func DefaultMigrator(conn *Connection) *Migrator {
	if conn == nil {
		conn = Default()
	}
	registeredMu.Lock()
	defer registeredMu.Unlock()
	return NewMigrator(conn, MigrationsDir, append([]Migration(nil), registeredMigrations...)...)
}

// The commands the app's binary runs as `./app migrate`; `lyn migrate` builds the app and does the same.
func init() {
	lyn.RegisterConsoleCommand("migrate", consoleMigrate)
	lyn.RegisterConsoleCommand("migrate:rollback", consoleRollback)
	lyn.RegisterConsoleCommand("migrate:status", consoleMigrateStatus)
	lyn.RegisterConsoleCommand("db:columns", consoleColumns)
}

// consoleMigrator parses the flags every migrate command takes and finds the connection.
func consoleMigrator(fs *flag.FlagSet, args []string, stderr io.Writer) *Migrator {
	fs.SetOutput(stderr)
	name := fs.String("database", defName, "connection to migrate")
	if fs.Parse(args) != nil {
		return nil
	}
	conn := Get(*name)
	if conn == nil {
		if steps := MissingDriver(); steps != "" && *name == defName {
			fmt.Fprintf(stderr, "Error: %s\nThen run %s again.\n", steps, fs.Name())
			return nil
		}
		fmt.Fprintf(stderr, "Error: the app has no database connection %q. Call db.Connect or db.Register in main, before app.MustRun().\n", *name)
		return nil
	}
	return DefaultMigrator(conn)
}

func consoleMigrate(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	m := consoleMigrator(flag.NewFlagSet("migrate", flag.ContinueOnError), args, stderr)
	if m == nil {
		return 1
	}
	ran, err := m.Migrate(ctx)
	return printMigrated("Migrated:   ", "Nothing to migrate.", ran, err, stdout, stderr)
}

func consoleRollback(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("migrate:rollback", flag.ContinueOnError)
	steps := fs.Int("step", 1, "how many batches to undo")
	m := consoleMigrator(fs, args, stderr)
	if m == nil {
		return 1
	}
	undone, err := m.Rollback(ctx, *steps)
	return printMigrated("Rolled back:", "Nothing to roll back.", undone, err, stdout, stderr)
}

func printMigrated(label, none string, names []string, err error, stdout, stderr io.Writer) int {
	for _, name := range names {
		fmt.Fprintln(stdout, label, name)
	}
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	if len(names) == 0 {
		fmt.Fprintln(stdout, none)
	}
	return 0
}

func consoleMigrateStatus(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("migrate:status", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print JSON")
	m := consoleMigrator(fs, args, stderr)
	if m == nil {
		return 1
	}
	list, err := m.Status(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(list)
		return 0
	}
	if len(list) == 0 {
		fmt.Fprintf(stdout, "No migrations in %s.\n", MigrationsDir)
	}
	for _, s := range list {
		state := "pending"
		if s.Applied {
			state = fmt.Sprintf("ran (%d)", s.Batch)
		}
		fmt.Fprintf(stdout, "  %-10s %s\n", state, s.Name)
	}
	return 0
}

// consoleColumns writes a table's columns as JSON to --out; `lyn make:crud` reads an existing table with it.
func consoleColumns(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("db:columns", flag.ContinueOnError)
	fs.SetOutput(stderr)
	name := fs.String("database", defName, "connection to read")
	out := fs.String("out", "", "file to write (default: standard output)")
	if fs.Parse(args) != nil {
		return 1
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(stderr, "Usage: db:columns [--database=<name>] [--out=<file>] <table>")
		return 1
	}
	conn := Get(*name)
	if conn == nil {
		if steps := MissingDriver(); steps != "" && *name == defName {
			fmt.Fprintf(stderr, "Error: %s\nOr name the columns of a new table: --fields=name:string,price:float\n", steps)
			return 1
		}
		fmt.Fprintf(stderr, "Error: no database connection %q: open it in main, before app.MustRun().\n", *name)
		return 1
	}
	cols, err := conn.Columns(ctx, fs.Arg(0))
	if err == nil && len(cols) == 0 {
		err = fmt.Errorf("the database has no table %q: name the columns to make one, --fields=name:string,price:float", fs.Arg(0))
	}
	if err == nil {
		b, _ := json.Marshal(cols)
		if *out == "" {
			_, err = fmt.Fprintln(stdout, string(b))
		} else {
			err = os.WriteFile(*out, b, 0o600)
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	return 0
}
