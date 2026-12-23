package integration

import (
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
	"github.com/lynjsx/lyn-go/src/db"
	"github.com/lynjsx/lyn-go/src/dev"
)

// The administrator comes after a thousand customers: the console's sign-in page still offers the account, and Studio
// still finds it, by its address and by its id.
func TestAnAdministratorBehindAThousandCustomers(t *testing.T) {
	check := func(t *testing.T, conn *db.Connection) {
		reset(t, conn, "users")
		ctx := ctxT(t, time.Minute)
		if _, err := conn.DB.ExecContext(ctx, "CREATE TABLE users (id INT PRIMARY KEY, name VARCHAR(50), email VARCHAR(80), role VARCHAR(20))"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { reset(t, conn, "users") })
		var rows []string
		for i := 1; i <= 1100; i++ {
			rows = append(rows, fmt.Sprintf("(%d, 'Customer', 'c%d@example.com', 'member')", i, i))
		}
		rows = append(rows, "(1101, 'Boss', 'boss@example.com', 'Admin')")
		if _, err := conn.DB.ExecContext(ctx, "INSERT INTO users (id, name, email, role) VALUES "+strings.Join(rows, ", ")); err != nil {
			t.Fatal(err)
		}
		app := lyn.NewApp()
		app.Hot = true
		post := func(path, body string) *httptest.ResponseRecorder {
			r := httptest.NewRequest("POST", "http://localhost"+path, strings.NewReader(body))
			r.RemoteAddr = "127.0.0.1:1"
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-Lyn-Studio", "1")
			r.Header.Set("X-Lyn-Admin", "1")
			w := httptest.NewRecorder()
			if strings.HasPrefix(path, "/_lyn/admin") {
				a, err := dev.NewAdmin(t.TempDir(), app)
				if err != nil {
					t.Fatal(err)
				}
				a.DB = conn
				a.ServeHTTP(w, r)
				return w
			}
			st := dev.NewStudio(t.TempDir(), app)
			st.DB = conn
			st.Auth = auth.NewManager(nil)
			st.ServeHTTP(w, r)
			return w
		}
		for _, who := range []string{`{"email":"boss@example.com"}`, `{"id":1101}`} {
			if w := post("/_lyn/studio/api/impersonation/start", who); w.Code != 200 || !strings.Contains(w.Body.String(), "Boss") {
				t.Errorf("impersonation of %s: %d %s", who, w.Code, w.Body)
			}
		}
		if w := post("/_lyn/admin/api/dev-login", `{"id":1101}`); w.Code != 200 {
			t.Errorf("one-click sign-in of the administrator: %d %s", w.Code, w.Body)
		}
		if w := post("/_lyn/admin/api/dev-login", `{"id":7}`); w.Code != 403 {
			t.Errorf("one-click sign-in of a customer: %d %s", w.Code, w.Body)
		}
	}
	t.Run("sqlite", func(t *testing.T) { check(t, openFile(t, filepath.Join(t.TempDir(), "app.sqlite"), "")) })
	if os.Getenv("LYN_TEST_POSTGRES_DSN")+os.Getenv("LYN_TEST_MYSQL_DSN") != "" {
		forEachEngine(t, func(t *testing.T, e engine) { check(t, e.open(t)) })
	}
}
