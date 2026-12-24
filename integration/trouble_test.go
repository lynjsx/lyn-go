package integration

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const statusPage = `package pages

import (
	"context"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/db"
)

// Settings tells the test how the app read its .env.
//
//lyn:route GET /settings
func Settings() map[string]any {
	return map[string]any{"production": lyn.IsProduction(), "name": config.Env("APP_NAME"), "other": config.Env("OTHER")}
}

//lyn:route GET /broken
func Broken(ctx context.Context) (map[string]any, error) {
	rows, err := db.Default().QueryRows(ctx, "SELECT * FROM nothing_here")
	return map[string]any{"rows": rows}, err
}

//lyn:route /plain
func Plain() lyn.Node {
	return (<p>needs no database</p>)
}

//lyn:route /secret
//lyn:auth
func Secret() lyn.Node {
	return (<p>for members</p>)
}
`

// withConsole is an app that has the Admin Console in production too.
const withConsole = `package main

import (
	"github.com/lynjsx/lyn-go/src/dev"

	"shop/app"
)

func main() {
	a := app.Boot()
	dev.MustNewAdmin(".", a, dev.AdminOptions{})
	a.MustRun()
}
`

// What people write in .env, as the running app understands it.
func TestEnvFileOfARunningApp(t *testing.T) {
	a := newApp(t, map[string]string{"ui/pages/status.lyng": statusPage})
	a.build(t)
	env := filepath.Join(a.dir, ".env")
	for name, c := range map[string]struct {
		file []byte
		want string
		log  string
	}{
		"quotes and a comment": {[]byte("APP_ENV=\"production\" # live\nAPP_NAME='My # shop' # its name\nOTHER=a#b\n"), `{"name":"My # shop","other":"a#b","production":true}`, ""},
		"a tab before #":       {[]byte("APP_ENV=production\t# live\nAPP_NAME=Shop\t# its name\n"), `{"name":"Shop","other":"","production":true}`, ""},
		"a byte order mark":    {[]byte("\xef\xbb\xbfAPP_ENV=production\r\nAPP_NAME=Shop\r\n"), `{"name":"Shop","other":"","production":true}`, ""},
		"a Latin-1 letter":     {[]byte("APP_NAME=Caf\xe9\nAPP_ENV=production\n"), `{"name":"Café","other":"","production":true}`, ""},
		"an unknown name":      {[]byte("APP_ENV=staging\nAPP_NAME=Shop\n"), `{"name":"Shop","other":"","production":true}`, "staging"},
		"local":                {[]byte("APP_ENV=local\nAPP_NAME=Shop\n"), `{"name":"Shop","other":"","production":false}`, ""},
		"unreadable":           {nil, `{"name":"","other":"","production":true}`, ".env"},
	} {
		t.Run(name, func(t *testing.T) {
			_ = os.Remove(env)
			if c.file == nil {
				if os.Getuid() == 0 {
					t.Skip("root reads every file")
				}
				if err := os.WriteFile(env, []byte("APP_ENV=local\n"), 0); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(env, c.file, 0o600); err != nil {
				t.Fatal(err)
			}
			s := a.start(t)
			if _, _, body := s.ask(t, "GET", "/settings", ""); strings.TrimSpace(body) != c.want {
				t.Errorf("%s, want %s", body, c.want)
			}
			// (its log comes through a pipe, maybe after the answer)
			waitFor(t, 10*time.Second, "the terminal to name "+c.log, func() bool { return strings.Contains(s.logged(), c.log) })
		})
	}
}

// While the database can't be read, pages that need none go on, with and without a session, and the Admin Console and
// guarded pages stay closed. No answer has the driver's message.
func TestARunningAppWithoutItsDatabase(t *testing.T) {
	a := newApp(t, map[string]string{"ui/pages/status.lyng": statusPage, "main.go": withConsole})
	a.build(t)
	conn := a.database(t)
	run(t, conn, `CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT, email TEXT, password_hash TEXT, role TEXT)`)
	run(t, conn, `INSERT INTO users (name, email, role) VALUES ('Ann', 'ann@example.com', 'admin')`)
	s := a.start(t)
	check := func(when string, admin, api int) {
		t.Helper()
		for _, headers := range [][]string{nil, {"Cookie", "lyn_session=abcdefghijklmnopqrstuvwxyz0123456789; other=1"}} {
			for path, want := range map[string]int{"/": 200, "/plain": 200, "/login": 200, "/dashboard": 302, "/nothing": 404} {
				if status, _, body := s.ask(t, "GET", path, "", headers...); status != want || strings.Contains(body, "SQLITE") || strings.Contains(body, "not a database") {
					t.Errorf("%s: %s = %d, want %d: %s", when, path, status, want, body)
				}
			}
			if status, _, body := s.ask(t, "GET", "/secret", "", headers...); status == 200 || strings.Contains(body, "for members") {
				t.Errorf("%s: the guarded page = %d %s", when, status, body)
			}
		}
		status, _, body := s.ask(t, "GET", "/_lyn/admin", "")
		if status != admin || strings.Contains(body, "not a database") {
			t.Errorf("%s: the console = %d, want %d: %.400s", when, status, admin, body)
		}
		status, _, body = s.ask(t, "GET", "/_lyn/admin/api/schema", "")
		if status != api || strings.Contains(body, "not a database") {
			t.Errorf("%s: its API = %d, want %d: %.400s", when, status, api, body)
		}
	}
	check("before", http.StatusOK, http.StatusUnauthorized)

	file := filepath.Join(a.dir, "database/app.sqlite")
	broken := file + ".broken"
	if err := os.WriteFile(broken, []byte(strings.Repeat("no database ", 200)), 0o600); err != nil {
		t.Fatal(err)
	}
	copied, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(broken, file); err != nil {
		t.Fatal(err)
	}
	check("damaged", http.StatusForbidden, http.StatusServiceUnavailable)
	if status, _, body := s.ask(t, "GET", "/broken", ""); status != 500 {
		t.Errorf("an endpoint that needs it: %d %s", status, body)
	}
	if err := os.WriteFile(broken, copied, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(broken, file); err != nil {
		t.Fatal(err)
	}
	check("put back", http.StatusOK, http.StatusUnauthorized)
}
