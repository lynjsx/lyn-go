package dev

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/db"
)

func TestProfilerRingBufferSnapshotClearAndRedaction(t *testing.T) {
	p := NewProfiler()

	// Empty snapshot
	reqs, qs := p.Snapshot()
	if len(reqs) != 0 || len(qs) != 0 {
		t.Fatalf("expected empty snapshot, got reqs=%d qs=%d", len(reqs), len(qs))
	}

	// Record more than maxProfilerEntries (80) requests and queries to test ring buffer eviction
	now := time.Now().UTC()
	for i := 1; i <= maxProfilerEntries+10; i++ {
		h := http.Header{}
		h.Set("Authorization", "Bearer secret-token")
		h.Set("Cookie", "sid=abc")
		h.Set("Set-Cookie", "sid=def")
		h.Set("X-Session-Token", "tok")
		h.Set("X-Webhook-Secret", "sec")
		h.Set("X-Api-Key", "key123")
		h.Add("Accept", "text/html")
		h.Add("Accept", "application/json")

		p.RecordRequest(lyn.RequestRecord{
			Method:     "GET",
			Path:       fmt.Sprintf("/item/%d", i),
			Status:     200,
			DurationMs: float64(i) * 0.5,
			Kind:       "page",
			Timestamp:  now,
			Headers:    h,
		})
		p.RecordQuery(db.QueryLogEntry{
			SQL:        fmt.Sprintf("SELECT %d", i),
			DurationMs: 1.25,
			Timestamp:  now,
		})
	}

	reqs, qs = p.Snapshot()
	if len(reqs) != maxProfilerEntries {
		t.Fatalf("expected %d requests after eviction, got %d", maxProfilerEntries, len(reqs))
	}
	if len(qs) != maxProfilerEntries {
		t.Fatalf("expected %d queries after eviction, got %d", maxProfilerEntries, len(qs))
	}

	// Verify newest-first order
	wantFirstPath := fmt.Sprintf("/item/%d", maxProfilerEntries+10)
	if reqs[0].Path != wantFirstPath {
		t.Fatalf("expected newest request %s first, got %s", wantFirstPath, reqs[0].Path)
	}
	wantFirstSQL := fmt.Sprintf("SELECT %d", maxProfilerEntries+10)
	if qs[0].SQL != wantFirstSQL {
		t.Fatalf("expected newest query %s first, got %s", wantFirstSQL, qs[0].SQL)
	}

	// Verify header redaction
	hdrs := reqs[0].Headers
	for _, sensitive := range []string{"Authorization", "Cookie", "Set-Cookie", "X-Session-Token", "X-Webhook-Secret", "X-Api-Key"} {
		if hdrs[sensitive] != "••••••••" {
			t.Fatalf("expected %s to be redacted, got %q", sensitive, hdrs[sensitive])
		}
	}
	if hdrs["Accept"] != "text/html, application/json" {
		t.Fatalf("unexpected non-sensitive Accept header: %q", hdrs["Accept"])
	}

	// Clear resets both buffers
	p.Clear()
	reqs, qs = p.Snapshot()
	if len(reqs) != 0 || len(qs) != 0 {
		t.Fatalf("expected empty snapshot after Clear, got reqs=%d qs=%d", len(reqs), len(qs))
	}
}

// A value that a name calls a secret isn't shown under another name or in a text either.
func TestProfilerHidesASecretWhereverItIsRepeated(t *testing.T) {
	s := contractStudio(t)
	s.App.Routes.RegisterPage(lyn.PageRoute{Component: "pages.Reset", Pattern: "/reset/{token}"})
	s.App.Server.Register("pages.SetPassword", lyn.ServerFuncMeta{Params: []lyn.ParamMeta{{Name: "name", Type: "string"}, {Name: "newPassword", Type: "string"}}})
	const token, pass, jwt = "tok/en+4711", `hun"ter<2>`, "eyJhbGciOi.eyJzdWIiOjF9.c2ln"
	for name, rec := range map[string]lyn.RequestRecord{
		"in the path": {Path: "/reset/" + token, URI: "/reset/tok%2Fen+4711", Pattern: "/reset/{token}", RouteParams: map[string]string{"token": token},
			Error: "no such token: " + token, ResponsePreview: "<p>tok/en+4711</p>"},
		"the page it came from": {Path: "/_lyn/rpc", Headers: http.Header{"Referer": {"http://localhost:8080/reset/tok%2Fen+4711"}}},
		"the page it goes to":   {Path: "/x", ResponseHeaders: http.Header{"Location": {"/reset/tok%2Fen+4711?x=1"}, "Link": {"</reset/tok%2Fen+4711>; rel=next"}}},
		"other spellings":       {Path: "/x", URI: "/x?api_key=tok%2Fen%2B4711", Error: token},
		"in URLs of headers": {Path: "/", Headers: http.Header{"Referer": {"https://a.test/?api_key=" + pass}, "X-Forwarded-Uri": {"/x?token=" + token}, "X-Api-Key": {pass}},
			ResponseHeaders: http.Header{"Location": {"https://a.test/cb#access_token=" + token + "&page=2"}, "Refresh": {"0; url=/x?pin=" + pass}}},
		"in the query": {Path: "/x", URI: "/x?token=tok%2Fen%2B4711&note=tok%2Fen%2B4711", ResponsePreview: `{"echo":"tok/en+4711"}`,
			ResponseHeaders: http.Header{"Content-Type": {"application/json"}}},
		"in a form": {Path: "/x", Body: "password=hun%22ter%3C2%3E&again=hun%22ter%3C2%3E", Headers: http.Header{"Content-Type": {"application/x-www-form-urlencoded"}},
			ResponsePreview: "<p>hun&#34;ter&lt;2&gt;</p>"},
		"in a list": {Path: "/x", Body: `[{"password":"hun\"ter<2>"},{"passwords":["hun\"ter<2>"],"old":[["hun\"ter<2>"]]}]`, Error: `insert "hun\"ter<2>": taken`,
			Queries: []lyn.QueryNote{{SQL: "SELECT 'hun\"ter<2>' FROM t WHERE a = ? AND b = ? AND c = ?", Bindings: []any{1, pass, nil}, Error: "near " + pass}}},
		"in JSON of Go's":           {Path: "/x", Body: `{"password":"hun\"ter<2>"}`, Error: `sent {"p":"hun\"ter\u003c2\u003e"}`},
		"in arguments":              {Path: "/_lyn/rpc", RPC: []lyn.RPCNote{{Fn: "pages.SetPassword", Args: json.RawMessage(`["hun\"ter<2>","hun\"ter<2>"]`)}}, Error: pass},
		"in an object of arguments": {Path: "/_lyn/rpc", RPCBatch: true, RPC: []lyn.RPCNote{{Fn: "pages.Gone", Args: json.RawMessage(`{"credentials":{"a":"hun\"ter<2>"},"b":"hun\"ter<2>"}`)}}},
		"by its looks": {Path: "/" + jwt, Error: "bad token " + jwt, ResponsePreview: "$2y$10$abcdefghijklmnopqrstuv $argon2id$v=19$m=65536,t=4,p=1$c2FsdA$aGFzaA",
			Queries: []lyn.QueryNote{{SQL: "SELECT 1 WHERE a = ?", Bindings: []any{"$2a$10$abcdefghijklmnopqrstuv"}}}},
	} {
		s.Profiler.Clear()
		rec.Timestamp, rec.Kind = time.Now(), "page"
		if rec.Headers == nil {
			rec.Headers = http.Header{}
		}
		s.Profiler.RecordRequest(rec)
		_, _, w := callStudio(t, s, "GET", "profiler", "", nil)
		body := w.Body.String()
		for _, secret := range []string{"4711", "ter<2>", "ter%3C2", "u003c2", "ter&lt;2", "ter\\u0026lt;2", "eyJ", "abcdefgh", "c2FsdA"} {
			if strings.Contains(body, secret) {
				t.Errorf("%s: %q is shown: %s", name, secret, body)
			}
		}
		if !strings.Contains(body, redacted) {
			t.Errorf("%s: nothing says that something is hidden: %s", name, body)
		}
	}

	// One secret that is the start of another
	s.Profiler.Clear()
	s.Profiler.RecordRequest(lyn.RequestRecord{Path: "/", Body: `{"password":"hunter","secret":"hunter-22","end":"it is hunter-22\""}`, Error: `hunter-22 hunter`, Timestamp: time.Now()})
	if entries, _ := s.Profiler.Snapshot(); entries[0].Error != redacted+" "+redacted {
		t.Errorf("a longer secret is cut: %v", entries[0].Error)
	}

	// What isn't a secret stays: a sort key, an author, a value under three characters, the page of the token
	s.Profiler.Clear()
	bindings := []any{"Maya", 7}
	s.Profiler.RecordRequest(lyn.RequestRecord{Path: "/posts/abc", URI: "/posts/abc?sort_key=title&author=Maya&token=abc&page=2#top", Timestamp: time.Now(), RouteParams: map[string]string{"slug": "abc"},
		Queries: []lyn.QueryNote{{SQL: "SELECT title FROM posts WHERE name = ? AND n = ?", Bindings: bindings}}, Headers: http.Header{"Referer": {"http://localhost/about#team"}}, ResponsePreview: "title: Maya"})
	entries, _ := s.Profiler.Snapshot()
	e := entries[0]
	if e.Path != "/posts/abc" || e.URI != "/posts/abc?sort_key="+redacted+"&author="+redacted+"&token="+redacted+"&page=2#top" || e.Params.Route["slug"] != "abc" ||
		e.Queries[0].SQL != "SELECT title FROM posts WHERE name = ? AND n = ?" || e.Queries[0].Bindings[0] != "Maya" || e.Headers["Referer"] != "http://localhost/about#team" || e.Response.Preview != "title: Maya" {
		t.Errorf("%+v", e)
	}
	// What was recorded isn't changed for the app
	secret := []any{"hunter2"}
	notes := []lyn.QueryNote{{SQL: "x", Bindings: secret}}
	s.Profiler.RecordRequest(lyn.RequestRecord{Path: "/", URI: "/?password=hunter2", Timestamp: time.Now(), Queries: notes})
	if secret[0] != "hunter2" || notes[0].Bindings[0] != "hunter2" {
		t.Errorf("the app's own values changed: %v", notes)
	}
}

// What the app says of its own settings: an address with a password in an error, a value of .env in an answer.
func TestProfilerHidesTheAppsOwnSecrets(t *testing.T) {
	s := contractStudio(t)
	env := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(env, []byte("PROFILER_TEST_SECRET='from \"env\" 4711'\nPROFILER_TEST_PASSWORD=wxyz\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Unsetenv("PROFILER_TEST_SECRET"); _ = os.Unsetenv("PROFILER_TEST_PASSWORD") })
	if err := config.LoadEnv(env); err != nil {
		t.Fatal(err)
	}
	s.Profiler.Clear()
	s.Profiler.RecordRequest(lyn.RequestRecord{Path: "/", Timestamp: time.Now(), Error: "dial app:S3cr/et@1@db.internal: refused", ResponsePreview: `{"key":"from \"env\" 4711","user":"wxyz","to":"ann@x.example"}`,
		ResponseHeaders: http.Header{"X-Debug": {`from "env" 4711`}, "Content-Type": {"application/json"}},
		Queries:         []lyn.QueryNote{{SQL: "SELECT 1", Error: "redis://app:S3cr/et@1@cache.internal is down"}}})
	_, _, w := callStudio(t, s, "GET", "profiler", "", nil)
	body := w.Body.String()
	if strings.Contains(body, "S3cr") || strings.Contains(body, "4711") || !strings.Contains(body, redacted+"@db.internal: refused") || !strings.Contains(body, redacted+"@cache.internal is down") {
		t.Errorf("a secret of the app: %s", body)
	}
	if !strings.Contains(body, "wxyz") || !strings.Contains(body, "ann@x.example") { // too short, and no secret
		t.Errorf("too much is hidden: %s", body)
	}
}

// The values of a query: those of a secret column are hidden, and texts whose column the statement doesn't tell.
func TestProfilerHidesTheValuesOfSecretColumns(t *testing.T) {
	const secret = "hunter2-Zoë"
	text := "shown"
	for _, c := range []struct {
		sql  string
		in   []any
		want []any
	}{
		{"INSERT INTO t (a, secret, b) VALUES (1, ?, ?)", []any{secret, "shown"}, []any{redacted, "shown"}},
		{"INSERT INTO `t` (`a`, `password`, `b`) VALUES (?, ?, ?), (?, ?, 'x')", []any{"a", secret, "b", "c", secret}, []any{"a", redacted, "b", "c", redacted}},
		{"INSERT INTO users VALUES (?, ?, ?)", []any{7, "Ann", secret}, []any{int64(7), redacted, redacted}},
		{"UPDATE users SET api_token = $2 WHERE id = $1", []any{7, secret}, []any{int64(7), redacted}},
		{"UPDATE users SET pin = ?, otp = ? WHERE id = ?", []any{1234, nil, 7}, []any{redacted, nil, int64(7)}},
		{"INSERT INTO t (secret, n) VALUES (:v, :n)", []any{sql.Named("v", secret), sql.Named("n", "shown")}, []any{redacted, "shown"}},
		{"UPDATE t SET n = @password WHERE id = ?", []any{sql.Named("password", secret), 3}, []any{redacted, int64(3)}},
		{"SELECT 1", []any{secret, 3}, []any{redacted, int64(3)}},
		{"SELECT 1", []any{sql.Named("v", secret), 3}, []any{redacted, int64(3)}},
		// What database/sql takes is shown as the text it stores
		{"UPDATE t SET a = ?, b = ?, c = ?, secret = ?, e = ?", []any{[]byte("shown"), sql.NullString{String: "shown", Valid: true}, &text, []byte(secret), struct{}{}},
			[]any{"shown", "shown", "shown", redacted, "<struct {}>"}},
		{"SELECT 1", nil, nil},
	} {
		p := NewProfiler()
		p.RecordRequest(lyn.RequestRecord{Path: "/", Timestamp: time.Now(), Queries: []lyn.QueryNote{{SQL: c.sql, Bindings: c.in}}})
		entries, _ := p.Snapshot()
		if got := entries[0].Queries[0].Bindings; !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %#v", c.sql, got)
		}
	}
}
