package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/cli"
)

// visitor is one browser: it keeps the session cookie.
type visitor struct {
	s      *server
	cookie string
}

func (v *visitor) call(t *testing.T, fn string, args ...any) (int, string) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"fn": "shop/ui/pages" + fn, "args": args})
	status, header, body := v.s.ask(t, "POST", "/_lyn/rpc", string(b), "Content-Type", "application/json", "X-Lyn-Rpc", "1", "Cookie", v.cookie)
	if c := header.Get("Set-Cookie"); c != "" {
		v.cookie, _, _ = strings.Cut(c, ";")
	}
	return status, body
}

func (v *visitor) get(t *testing.T, path string) (int, string) {
	t.Helper()
	status, header, body := v.s.ask(t, "GET", path, "", "Cookie", v.cookie, "Accept", "text/html")
	return status, header.Get("Location") + body
}

// `lyn new --saas`, as somebody uses it on the first day: every page and function needs the sign-in, and a person sees and
// changes their own projects only. The binary alone, in another folder, is the whole app.
func TestSaasStarterCanBeUsed(t *testing.T) {
	a := newApp(t, nil, "--saas")
	lynCommand(t, "make:crud", "Product", a.dir, "name:string", "price:float")
	lynCommand(t, "make:crud", "Pet", a.dir, "name:string", "--public")
	lynCommand(t, "migrate", "--app="+a.dir)
	if out := lynCommand(t, "make:crud", "User", a.dir); !strings.Contains(out, "Admins can open it.") {
		t.Errorf("who may open the page of the accounts: %s", out)
	}
	if out := lynCommand(t, "schedule:list", "--app="+a.dir); !strings.Contains(out, "No scheduled tasks") {
		t.Error(out)
	}
	if out := lynCommand(t, "queue:failed", "--app="+a.dir); !strings.Contains(out, "No failed jobs") {
		t.Error(out)
	}
	a.build(t)

	// What was rolled back stays rolled back until migrate
	lynCommand(t, "migrate:rollback", "--app="+a.dir)
	if out := lynCommand(t, "migrate:status", "--app="+a.dir); strings.Contains(out, "ran") || strings.Count(out, "pending") != 4 {
		t.Errorf("after a rollback: %s", out)
	}

	// Only the binary goes to the server
	server := t.TempDir()
	bin := filepath.Join(server, "shop.bin")
	if err := os.Rename(a.bin, bin); err != nil {
		t.Fatal(err)
	}
	a.dir, a.bin = server, bin
	s := a.start(t)
	ann, bob := &visitor{s: s}, &visitor{s: s}
	if status, body := ann.get(t, "/site.css"); status != 200 || !strings.Contains(body, "font:") {
		t.Errorf("public/ isn't in the binary: %d %s", status, body)
	}
	if status, body := ann.call(t, ".SignUp", "Ann", "ann@example.com", "password1"); status != 503 {
		t.Errorf("before the migrations: %d %s", status, body)
	}
	if !strings.Contains(s.logged(), "APP_KEY isn't set") {
		t.Errorf("a built app runs in production and says that APP_KEY is missing: %s", s.logged())
	}
	conn := a.database(t)
	for _, name := range []string{"users", "projects", "products", "pets"} {
		if _, err := conn.DB.Exec("SELECT 1 FROM " + name); err == nil {
			t.Errorf("%s is there without lyn migrate", name)
		}
	}
	s2 := a.console(t, "migrate")
	if strings.Count(s2, "Migrated:") != 4 {
		t.Errorf("the binary's own migrate: %s", s2)
	}

	for _, page := range []string{"/dashboard", "/projects", "/settings", "/products", "/users"} {
		if status, body := ann.get(t, page); status != 302 || !strings.HasPrefix(body, "/login") {
			t.Errorf("a guest at %s: %d %s", page, status, body)
		}
	}
	if status, _ := ann.get(t, "/pets"); status != 200 {
		t.Errorf("--public: %d", status)
	}
	for fn, args := range map[string][]any{
		".AddProject": {"x"}, ".DeleteProject": {"1"}, ".SaveSettings": {"x"}, "/products.List": {"", "", "", 1}, "/users.List": {"", "", "", 1},
	} {
		if status, body := ann.call(t, fn, args...); status != 401 {
			t.Errorf("a guest calls %s: %d %s", fn, status, body)
		}
	}

	// Sign-up: what is wrong is refused
	for _, wrong := range [][]any{{"Ann", "ann@example.com", "seven77"}, {"", "ann@example.com", "password1"}, {"Ann", "ann", "password1"}, {"Ann", "Ann <ann@example.com>", "password1"}} {
		if status, body := bob.call(t, ".SignUp", wrong...); status != 422 {
			t.Errorf("%v: %d %s", wrong, status, body)
		}
	}
	other := &visitor{s: a.start(t)} // (another process: five sign-ups in a minute are the limit)
	ann.s, bob.s = other.s, other.s
	if status, body := ann.call(t, ".SignUp", " Ann ", "Ann@Example.com", "password1"); status != 200 {
		t.Fatalf("%d %s", status, body)
	}
	if status, body := bob.call(t, ".SignUp", "Bob", "ann@example.com", "password2"); status != 422 || strings.Contains(body, "UNIQUE") {
		t.Errorf("an address that has an account: %d %s", status, body)
	}
	if status, body := bob.call(t, ".SignUp", "Bob", "bob@example.com", "password2"); status != 200 {
		t.Fatalf("%d %s", status, body)
	}
	if status, body := bob.call(t, ".SignUp", "Bob", "bob3@example.com", "password2"); status != 200 {
		t.Fatalf("%d %s", status, body)
	}

	// Each sees and changes their own projects
	if status, body := ann.call(t, ".AddProject", " Annex "); status != 200 || !strings.Contains(body, `{"id":"1","name":"Annex"}`) {
		t.Errorf("%d %s", status, body)
	}
	if status, _ := ann.call(t, ".AddProject", "  "); status != 422 {
		t.Errorf("a project without a name: %d", status)
	}
	if status, body := bob.call(t, ".DeleteProject", "1"); status != 200 || strings.Contains(body, "Annex") {
		t.Errorf("%d %s", status, body)
	}
	if _, body := bob.get(t, "/projects"); strings.Contains(body, "Annex") || !strings.Contains(body, "No projects yet.") {
		t.Error("Bob sees Ann's project")
	}
	if _, body := ann.get(t, "/projects"); !strings.Contains(body, "Annex") {
		t.Error("Bob deleted Ann's project")
	}
	if status, body := ann.call(t, ".SaveSettings", "Anna"); status != 200 {
		t.Errorf("%d %s", status, body)
	}
	if _, body := ann.get(t, "/dashboard"); !strings.Contains(body, "Welcome, Anna!") || !strings.Contains(body, "ann@example.com") {
		t.Errorf("dashboard: %s", body)
	}
	if status, body := ann.call(t, "/products.Save", map[string]any{"id": 0, "name": "Tea", "price": "2.5"}); status != 200 {
		t.Errorf("a product: %d %s", status, body)
	}
	if status, body := ann.get(t, "/products"); status != 200 || !strings.Contains(body, "Tea") {
		t.Errorf("the products: %d", status)
	}

	// The accounts are for admins: what make:crud says to run makes Ann one
	if status, _ := ann.get(t, "/users"); status != 403 {
		t.Errorf("a member at /users: %d", status)
	}
	run(t, conn, "UPDATE users SET role = 'admin' WHERE email = 'ann@example.com'")
	if status, body := ann.get(t, "/users"); status != 200 || strings.Contains(body, "pbkdf2") {
		t.Errorf("an admin at /users: %d", status)
	}

	// The session is in the database: it is there after a restart, and gone after the sign-out
	ann.s = a.start(t)
	old := *ann
	if status, _ := ann.get(t, "/dashboard"); status != 200 {
		t.Errorf("after a restart: %d", status)
	}
	if status, _ := ann.call(t, ".SignOut"); status != 200 {
		t.Errorf("sign out: %d", status)
	}
	if status, _ := old.get(t, "/dashboard"); status != 302 {
		t.Errorf("the old cookie after the sign-out: %d", status)
	}

	// The same answer for a wrong password and for an unknown address, in the same time
	began := time.Now()
	_, wrongPassword := ann.call(t, ".SignIn", "bob@example.com", "nope")
	first := time.Since(began)
	began = time.Now()
	_, nobody := ann.call(t, ".SignIn", "nobody@example.com", "nope")
	if second := time.Since(began); wrongPassword != nobody || second < first/4 {
		t.Errorf("%s (%s) and %s (%s)", wrongPassword, first, nobody, second)
	}
	status := 0
	for range 11 {
		status, _ = ann.call(t, ".SignIn", "bob@example.com", "nope")
	}
	if status != 429 {
		t.Errorf("many tries: %d", status)
	}
	if hash := ""; conn.DB.QueryRow("SELECT password_hash FROM users WHERE id = 1").Scan(&hash) != nil || !auth.VerifyPassword("password1", hash) {
		t.Errorf("stored: %q", hash)
	}
}

// The API starter's list is a list before there is anything in it.
func TestAPIStarter(t *testing.T) {
	a := newApp(t, nil, "--api")
	lynCommand(t, "migrate", "--app="+a.dir)
	a.build(t)
	s := a.start(t)
	if status, _, body := s.ask(t, "GET", "/api/items", ""); status != 200 || strings.TrimSpace(body) != "[]" {
		t.Errorf("%d %s", status, body)
	}
	if status, _, body := s.ask(t, "POST", "/api/items", `{"name":"Tea"}`, "Content-Type", "application/json"); status != 200 {
		t.Errorf("%d %s", status, body)
	}
	if _, _, body := s.ask(t, "GET", "/api/items", ""); !strings.Contains(body, `"name":"Tea"`) {
		t.Error(body)
	}
}

// Before the driver is there, migrate and make:crud say the two commands that add it.
func TestWithoutADriverTheStepsAreNamed(t *testing.T) {
	if testing.Short() {
		t.Skip("builds an app")
	}
	dir := filepath.Join(t.TempDir(), "shop")
	lynCommand(t, "new", dir)
	for _, args := range [][]string{{"migrate", "--app=" + dir}, {"make:crud", "User", dir}} {
		out, code := failing(args...)
		if code != 1 || !strings.Contains(out, `import _ "modernc.org/sqlite"\n' > app/sqlite.go`) || !strings.Contains(out, "go get modernc.org/sqlite") {
			t.Errorf("%v: %d %s", args, code, out)
		}
	}
}

func failing(args ...string) (string, int) {
	var out strings.Builder
	code := cli.Run(args, &out, &out)
	return out.String(), code
}
