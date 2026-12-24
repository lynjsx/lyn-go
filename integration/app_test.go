package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/src/cli"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/scaffold"
)

// app is an app made with `lyn new`, with SQLite linked, as the tests below run it.
type app struct {
	dir, bin string
}

// lynCommand runs a command of the lyn CLI in this process.
func lynCommand(t *testing.T, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	if code := cli.Run(args, &out, &out); code != 0 {
		t.Fatalf("lyn %s:\n%s", strings.Join(args, " "), out.String())
	}
	return out.String()
}

// newApp makes an app whose files change gives; its go.mod has this module's drivers.
func newApp(t *testing.T, files map[string]string, options ...string) *app {
	t.Helper()
	if testing.Short() {
		t.Skip("builds an app")
	}
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "shop")
	lynCommand(t, append([]string{"new", dir}, options...)...)
	mod, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	sum, err := os.ReadFile("go.sum")
	if err != nil {
		t.Fatal(err)
	}
	all := map[string]string{
		"go.mod":        strings.Replace(strings.Replace(string(mod), "module lyn-integration", "module shop", 1), "lyn-go => ..", "lyn-go => "+root, 1),
		"go.sum":        string(sum),
		"app/sqlite.go": "package app\n\nimport _ \"modernc.org/sqlite\"\n", // what lyn new says to write
	}
	for name, content := range files {
		all[name] = content
	}
	for name, content := range all {
		file := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return &app{dir: dir}
}

func (a *app) build(t *testing.T) {
	t.Helper()
	a.bin = filepath.Join(a.dir, "shop.bin")
	lynCommand(t, "build", a.dir, "--out="+a.bin)
}

// database opens the app's own file from outside, as another program does.
func (a *app) database(t *testing.T) *db.Connection {
	t.Helper()
	conn, err := db.Connect("sqlite", filepath.Join(a.dir, "database/app.sqlite"), fmt.Sprint("outside_", connSeq.Add(1)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.DB.Close() })
	return conn
}

// server is a running app.
type server struct {
	url string
	mu  sync.Mutex
	log bytes.Buffer
}

func (s *server) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.log.Write(b)
}

func (s *server) logged() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.log.String()
}

// start runs the built app until the test ends.
func (a *app) start(t *testing.T, env ...string) *server {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	s := &server{url: "http://" + addr}
	cmd := exec.Command(a.bin)
	cmd.Dir = a.dir
	for _, v := range os.Environ() { // the settings of whoever runs the tests aren't the app's
		if name, _, _ := strings.Cut(v, "="); !strings.HasPrefix(name, "LYN_") && !strings.HasPrefix(name, "DB_") && !strings.HasPrefix(name, "APP_") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	cmd.Env = append(append(cmd.Env, "LYN_ADDR="+addr), env...)
	cmd.Stdout, cmd.Stderr = s, s
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { _ = cmd.Wait(); close(ended) }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-ended
		if t.Failed() {
			t.Logf("the app said:\n%s", s.logged())
		}
	})
	waitFor(t, 20*time.Second, "the app", func() bool {
		select {
		case <-ended:
			t.Fatalf("the app ended:\n%s", s.logged())
		default:
		}
		c, err := net.DialTimeout("tcp", addr, time.Second)
		if err == nil {
			_ = c.Close()
		}
		return err == nil
	})
	return s
}

// console runs a command of the built app and returns what it says.
func (a *app) console(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command(a.bin, args...)
	cmd.Dir = a.dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return string(out)
}

// ask sends a request and returns the answer's status, headers and body. Redirects are answers too.
func (s *server) ask(t *testing.T, method, path, body string, headers ...string) (int, http.Header, string) {
	t.Helper()
	r, err := http.NewRequestWithContext(context.Background(), method, s.url+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, res.Header, string(b)
}

// call runs a server function as the page does and returns the whole answer.
func (s *server) call(t *testing.T, fn string, args ...any) (int, string) {
	t.Helper()
	b, err := json.Marshal(map[string]any{"fn": fn, "args": args})
	if err != nil {
		t.Fatal(err)
	}
	status, _, body := s.ask(t, "POST", "/_lyn/rpc", string(b), "Content-Type", "application/json", "X-Lyn-Rpc", "1")
	return status, body
}

// A page made by make:crud from a table with secrets in it: they are in no answer of the page or its functions, and what
// is typed is stored as it was typed.
func TestGeneratedCrudPage(t *testing.T) {
	a := newApp(t, nil)
	conn := a.database(t)
	run(t, conn, `CREATE TABLE members (id INTEGER PRIMARY KEY, name TEXT NOT NULL, code TEXT, price DECIMAL(20,2), visits INTEGER, active BOOLEAN,
		password_hash TEXT NOT NULL DEFAULT 'none', remember_token TEXT, role TEXT NOT NULL DEFAULT 'member', is_admin INTEGER)`)
	run(t, conn, `INSERT INTO members (name, password_hash, remember_token, role, is_admin) VALUES ('Ann', 'HASH-OF-ANN', 'TOKEN-OF-ANN', 'ROLE-OF-ANN', 1)`)
	columns, err := conn.Columns(context.Background(), "members")
	if err != nil {
		t.Fatal(err)
	}
	made, err := scaffold.Crud(a.dir, "Member", scaffold.CrudOptions{Columns: columns, Public: true})
	if err != nil {
		t.Fatal(err)
	}
	a.build(t)
	s := a.start(t)
	pkg := strings.TrimSuffix(made.Component, ".Index")
	noSecrets := func(what, body string) {
		t.Helper()
		for _, secret := range []string{"-OF-ANN", "password_hash", "remember_token", "is_admin"} {
			if strings.Contains(body, secret) {
				t.Errorf("%s has %s: %s", what, secret, body)
			}
		}
	}
	status, _, page := s.ask(t, "GET", "/members", "")
	if status != http.StatusOK || !strings.Contains(page, "Members") {
		t.Fatalf("%d %s", status, page)
	}
	noSecrets("the page", page)
	list := func() (rows []map[string]any) {
		t.Helper()
		status, body := s.call(t, pkg+".List", "", "id", "asc", 1)
		noSecrets("the list", body)
		var answer struct {
			Result struct {
				Rows []map[string]any `json:"rows"`
			} `json:"result"`
		}
		if err := json.Unmarshal([]byte(body), &answer); err != nil || status != http.StatusOK {
			t.Fatalf("%d %v %s", status, err, body)
		}
		return answer.Result.Rows
	}
	if rows := list(); len(rows) != 1 || rows[0]["name"] != "Ann" || rows[0]["code"] != "" || rows[0]["price"] != "" || rows[0]["active"] != false {
		t.Errorf("%v", rows)
	}
	save := func(row map[string]any) string {
		t.Helper()
		status, body := s.call(t, pkg+".Save", row)
		noSecrets("saving", body)
		if status != http.StatusOK {
			t.Fatalf("%v: %d %s", row, status, body)
		}
		return body
	}
	// As text: what looks like a number stays as it was typed
	id := 2
	for _, code := range []string{"007", "0123", "1.50", "+63917", "1e5", "0x1F", "true", "null", "çé 😀", ""} {
		save(map[string]any{"id": 0, "name": code + "x", "code": code, "price": "19.90", "visits": "12", "active": true})
		rows := list()
		if got := rows[len(rows)-1]; got["code"] != code || got["price"] != "19.9" || got["visits"] != "12" || got["active"] != true {
			t.Errorf("%q came back as %v", code, got)
		}
		stored, err := conn.QueryRows(context.Background(), "SELECT code, typeof(code) AS kind FROM members WHERE id = ?", id)
		if want := map[bool]string{true: "null", false: "text"}[code == ""]; err != nil || len(stored) != 1 || stored[0]["kind"] != want {
			t.Errorf("%q is stored as %v %v", code, stored, err)
		}
		id++
	}
	// Emptied fields are NULL again, and what the page leaves out is as it was
	save(map[string]any{"id": 1, "name": "Ann B", "code": "", "price": "", "visits": "", "active": false, "password_hash": "x", "role": "admin", "is_admin": true})
	stored, err := conn.QueryRows(context.Background(), "SELECT * FROM members WHERE id = 1")
	if err != nil || len(stored) != 1 {
		t.Fatal(stored, err)
	}
	if r := stored[0]; r["name"] != "Ann B" || r["code"] != nil || r["price"] != nil || r["visits"] != nil || r["password_hash"] != "HASH-OF-ANN" || r["role"] != "ROLE-OF-ANN" || fmt.Sprint(r["is_admin"]) != "1" {
		t.Errorf("stored: %v", r)
	}
	// A wrong value is named and nothing stored
	if body := save(map[string]any{"id": 1, "name": "", "visits": "many", "price": "a"}); !strings.Contains(body, `"name"`) || !strings.Contains(body, `"visits"`) || !strings.Contains(body, `"price"`) {
		t.Errorf("wrong values: %s", body)
	}
}
