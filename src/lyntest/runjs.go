package lyntest

import (
	"bufio"
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	lynrt "github.com/lynjsx/lyn-go/src/runtime"
)

//go:embed js/*.js
var sessionJS embed.FS

// runJSTimeout bounds a whole RunJS session, next to what its Wait steps ask for.
const runJSTimeout = 60 * time.Second

type jsStep struct {
	Op       string `json:"op"`
	Selector string `json:"selector,omitempty"`
	Target   string `json:"target,omitempty"`
	Text     string `json:"text,omitempty"`
	Tag      string `json:"tag,omitempty"`
	Value    string `json:"value,omitempty"`
	Ms       int    `json:"ms,omitempty"`
}

// jsMessage is one line from the browser: a request to the app ("http") or the end of the session ("done").
type jsMessage struct {
	T       string            `json:"t"`
	ID      int               `json:"id"`
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Body    []byte            `json:"body"`

	Failure string   `json:"failure"`
	Notes   []string `json:"notes"`
	Errors  []string `json:"errors"`
	HTML    string   `json:"html"`
	States  string   `json:"states"`
}

type jsAnswer struct {
	T       string      `json:"t"`
	ID      int         `json:"id"`
	Status  int         `json:"status"`
	Headers [][2]string `json:"headers"`
	Body    []byte      `json:"body"`
}

// RunJS is Run with the page's browser code: onClick and onInput handlers, lyn.State, server function calls and
// page swaps run in Node.js, on Lyn's real browser runtime. The steps and checks are the same; a check waits up to
// 2 seconds for what it expects.
//
// The test is skipped, with a message, when the node command isn't installed.
func (b *BrowserSession) RunJS() *BrowserSession {
	b.t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		b.t.Skip("lyntest: RunJS runs the page's browser code in Node.js, and there is no node command here: test skipped (install Node.js 20 or later to run it)")
		return b
	}
	dir := b.t.TempDir()
	if err := writeSessionFiles(dir); err != nil {
		b.t.Fatalf("BrowserSession.RunJS: %v", err)
	}
	b.history, b.errors, b.lastRPCResult, b.lastFetchBody = nil, nil, nil, ""

	timeout := runJSTimeout
	steps := make([]jsStep, 0, len(b.steps))
	for _, s := range b.steps {
		steps = append(steps, jsStep{s.op, s.selector, s.target, s.text, s.tag, s.value, s.ms})
		timeout += time.Duration(s.ms) * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, filepath.Join(dir, "session.js"))
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "NODE_OPTIONS=")
	var console bytes.Buffer
	cmd.Stderr = &console
	stdin, err := cmd.StdinPipe()
	if err != nil {
		b.t.Fatalf("BrowserSession.RunJS: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		b.t.Fatalf("BrowserSession.RunJS: %v", err)
	}
	if err := cmd.Start(); err != nil {
		b.t.Fatalf("BrowserSession.RunJS: start node: %v", err)
	}
	done, err := b.serveJS(stdout, stdin, map[string]any{"t": "start", "start": b.startPath, "steps": steps, "checkNoErrors": b.checkNoErrors})
	_ = stdin.Close()
	if err != nil {
		cancel()
	}
	waitErr := cmd.Wait()
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			err = fmt.Errorf("no end after %s", timeout)
		}
		b.t.Fatalf("BrowserSession.RunJS: %v (node: %v)\n%s", err, waitErr, lastPart(console.String()))
	}

	b.applyDocument(done.URL, done.HTML)
	b.errors = done.Errors
	_ = json.Unmarshal([]byte(done.States), &b.islands)
	if done.Failure != "" {
		msg := "BrowserSession." + done.Failure
		for _, e := range done.Errors {
			if !strings.Contains(msg, e) {
				msg += "\n  error: " + e
			}
		}
		for _, n := range done.Notes {
			msg += "\n  note: " + n
		}
		if out := strings.TrimSpace(lastPart(console.String())); out != "" {
			msg += "\n  console: " + out
		}
		b.t.Fatal(msg)
	}
	return b
}

func writeSessionFiles(dir string) error {
	files := map[string]string{}
	for _, name := range []string{"page.js", "session.js"} {
		src, err := sessionJS.ReadFile("js/" + name)
		if err != nil {
			return err
		}
		files[name] = string(src)
	}
	for _, name := range []string{"fake-dom.js", "fake-browser.js"} {
		src, err := lynrt.TestBrowser(name)
		if err != nil {
			return err
		}
		files[name] = src
	}
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o600); err != nil {
			return err
		}
	}
	return nil
}

// serveJS starts the session and answers the browser's requests with the app, until the session is over.
func (b *BrowserSession) serveJS(from io.Reader, to io.Writer, start any) (*jsMessage, error) {
	out := json.NewEncoder(to)
	if err := out.Encode(start); err != nil {
		return nil, err
	}
	jar := map[string]*http.Cookie{}
	in := json.NewDecoder(bufio.NewReader(from))
	for {
		var m jsMessage
		if err := in.Decode(&m); err != nil {
			return nil, fmt.Errorf("the browser stopped: %w", err)
		}
		if m.T == "done" {
			return &m, nil
		}
		a := b.answerJS(&m, jar)
		a.T, a.ID = "http", m.ID
		if err := out.Encode(a); err != nil {
			return nil, err
		}
	}
}

// answerJS answers one request of the browser: from the mocks, else from the app. The browser keeps the cookies the
// app sets, for this session only.
func (b *BrowserSession) answerJS(m *jsMessage, jar map[string]*http.Cookie) jsAnswer {
	if f, ok := b.matchFetchMock(m.URL); ok {
		b.lastFetchBody = f.body
		return jsAnswer{Status: f.status, Headers: [][2]string{{"Content-Type", f.contentType}}, Body: []byte(f.body)}
	}
	if !strings.HasPrefix(m.URL, "/") {
		return jsAnswer{} // another site
	}
	path := m.URL
	if u, err := url.Parse(m.URL); err == nil {
		path = u.Path
	}
	isRPC := strings.HasSuffix(path, "/_lyn/rpc")
	if isRPC {
		var call struct {
			Fn string `json:"fn"`
		}
		_ = json.Unmarshal(m.Body, &call)
		for _, r := range b.rpcMocks {
			if !strings.Contains(call.Fn, r.match) {
				continue
			}
			status, env := http.StatusOK, map[string]any{"ok": true, "result": r.result}
			if r.ok {
				b.lastRPCResult = r.result
			} else {
				msg := r.errMsg
				if msg == "" {
					msg = "RPC error"
				}
				status, env = http.StatusInternalServerError, map[string]any{"ok": false, "error": msg}
			}
			body, err := json.Marshal(env)
			if err != nil {
				b.t.Fatalf("BrowserSession.MockRPC(%q): %v", r.match, err)
			}
			return jsAnswer{Status: status, Headers: [][2]string{{"Content-Type", "application/json"}}, Body: body}
		}
	}

	req := httptest.NewRequest(m.Method, "http://example.test"+m.URL, bytes.NewReader(m.Body))
	req.Host = "example.test"
	if len(m.Body) == 0 {
		req.Body, req.ContentLength = http.NoBody, 0
	}
	for k, v := range m.Headers {
		req.Header.Set(k, v)
	}
	b.client.applyHeaders(req)
	names := make([]string, 0, len(jar))
	for name := range jar {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if c := jar[name]; c.Path == "" || strings.HasPrefix(path, strings.TrimSuffix(c.Path, "/")+"/") || path == c.Path {
			req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
		}
	}
	w := httptest.NewRecorder()
	b.client.handler.ServeHTTP(w, req)
	res := w.Result()
	for _, c := range res.Cookies() {
		if c.MaxAge < 0 || (!c.Expires.IsZero() && c.Expires.Before(time.Now())) {
			delete(jar, c.Name)
		} else {
			jar[c.Name] = c
		}
	}
	a := jsAnswer{Status: w.Code, Body: w.Body.Bytes()}
	for k, vs := range res.Header {
		for _, v := range vs {
			a.Headers = append(a.Headers, [2]string{k, v})
		}
	}
	switch {
	case isRPC:
		var env struct {
			OK     bool `json:"ok"`
			Result any  `json:"result"`
		}
		if json.Unmarshal(a.Body, &env) == nil && env.OK {
			b.lastRPCResult = env.Result
		}
	case !strings.Contains(path, "/_lyn/"):
		if h := m.Headers["accept"]; !strings.Contains(h, "text/html") {
			b.lastFetchBody = string(a.Body)
		}
	}
	return a
}

// lastPart is the end of what the page wrote to its console.
func lastPart(s string) string {
	const most = 2000
	if len(s) > most {
		return "..." + s[len(s)-most:]
	}
	return s
}
