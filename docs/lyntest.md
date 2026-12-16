# `src/lyntest`

```go
import "github.com/lyn-framework/lyn-go/src/lyntest"
```

Feature test client, multipart upload & `/_lyn/live` test helpers, fluent HTTP/RPC/HTML assertions, pure-Go headless `BrowserSession` testing, database refresh helper, and one-line subsystem fake isolation.

## Client & Assertions API

```go
func New(t testing.TB, handler http.Handler) *Client
func FakeAll(t testing.TB) *Fakes
func RefreshDatabase(t testing.TB, migrator *db.Migrator)

type Fakes struct {
    Cache    *cache.MemoryStore
    Queue    *queue.Manager
    Mail     *mail.MemoryMailer
    Storage  *storage.MemoryDisk
    Events   *events.Bus
    Workflow *workflow.Engine
}

// Client configuration & requests
func (c *Client) WithAuthManager(m *auth.Manager) *Client
func (c *Client) ActingAs(u *auth.User) *Client
func (c *Client) Guest() *Client // clears ActingAs Bearer token
func (c *Client) WithHeader(k, v string) *Client
func (c *Client) WithCookie(cookie *http.Cookie) *Client
func (c *Client) Get(path string) *Response
func (c *Client) PostJSON(path string, body any) *Response
func (c *Client) PutJSON(path string, body any) *Response
func (c *Client) Delete(path string) *Response
func (c *Client) PostMultipart(path string, files map[string]*lyn.UploadedFile, fields map[string]string) *Response
func (c *Client) Live(channels []string, since int64, stream bool) *Response
func (c *Client) RPC(fn string, args any) *Response
func (c *Client) Browser(startPath string, extraPaths ...string) *BrowserSession

// Response assertions
func (r *Response) AssertOK() *Response
func (r *Response) AssertStatus(code int) *Response
func (r *Response) AssertRedirect(location string) *Response
func (r *Response) AssertForbidden() *Response
func (r *Response) AssertNotFound() *Response
func (r *Response) AssertHeader(key, want string) *Response
func (r *Response) AssertHeaderContains(key, substr string) *Response
func (r *Response) AssertSee(substr string) *Response
func (r *Response) AssertDontSee(substr string) *Response
func (r *Response) AssertJSON(key string, want any) *Response
func (r *Response) AssertRPCOk() *Response
func (r *Response) AssertRPCResult(want any) *Response
func (r *Response) AssertValidationError(field string) *Response
func (r *Response) BodyString() string
```

## Pure-Go `BrowserSession` (`c.Browser(...)`)

Zero-dependency headless browser session for testing SSR pages, CSS selectors, decoded island hydration states (`data-pe-id` / `data-pe-state`), form submissions, link & shallow URL navigation, `Back()` history, drag-and-drop, and mocked or live fetches & RPCs — no Chromium or Node.js required:

```go
// Actions & mocks (fluent, executed in order by Run())
func (b *BrowserSession) MockFetch(urlPrefix, body, contentType string, status int) *BrowserSession
func (b *BrowserSession) MockRPC(fnContains string, result any, ok bool, errMsg string) *BrowserSession
func (b *BrowserSession) Navigate(path string) *BrowserSession
func (b *BrowserSession) Back() *BrowserSession
func (b *BrowserSession) Click(selector string) *BrowserSession
func (b *BrowserSession) ClickText(text string, tag ...string) *BrowserSession
func (b *BrowserSession) Type(selector, value string) *BrowserSession
func (b *BrowserSession) DragAndDrop(sourceSelector, targetSelector string) *BrowserSession
func (b *BrowserSession) Wait(ms int) *BrowserSession

// Assertions & execution
func (b *BrowserSession) AssertExists(selector string) *BrowserSession
func (b *BrowserSession) AssertText(selector, contains string) *BrowserSession
func (b *BrowserSession) AssertSee(text string) *BrowserSession
func (b *BrowserSession) AssertDontSee(text string) *BrowserSession
func (b *BrowserSession) AssertTitle(contains string) *BrowserSession
func (b *BrowserSession) AssertURLContains(sub string) *BrowserSession
func (b *BrowserSession) AssertNoErrors() *BrowserSession
func (b *BrowserSession) Run() *BrowserSession

// Post-run inspection
func (b *BrowserSession) URL() string
func (b *BrowserSession) Title() string
func (b *BrowserSession) BodyText() string
func (b *BrowserSession) Errors() []string
func (b *BrowserSession) IslandStates() map[string]map[string]any
func (b *BrowserSession) LastRPCResult() any
func (b *BrowserSession) LastFetchBody() string
```

## Example

```go
func TestAppFlows(t *testing.T) {
    fakes := lyntest.FakeAll(t)
    c := lyntest.New(t, app).ActingAs(&auth.User{ID: "1", Role: "member"})

    // 1. RPC & Mail assertion
    c.RPC("pages.SubmitOrder", map[string]any{"sku": "LYN-1"}).AssertRPCOk()
    if !fakes.Mail.AssertSent(nil) {
        t.Fatal("expected confirmation email")
    }

    // 2. Multipart file upload test
    avatar := lyn.FakeUploadedFile("photo.png", pngBytes, "image/png")
    c.PostMultipart("/api/avatars", map[string]*lyn.UploadedFile{"file": avatar}, map[string]string{
        "label": "profile",
    }).AssertOK()

    // 3. Realtime /_lyn/live polling & SSE test
    c.Live([]string{"orders"}, 0, false).AssertOK().AssertHeaderContains("Content-Type", "application/json")
    c.Live([]string{"orders"}, 0, true).AssertOK().AssertHeaderContains("Content-Type", "text/event-stream")

    // 4. Pure-Go headless BrowserSession journey
    sess := c.Browser("/", "/orders").
        AssertTitle("Dashboard").
        ClickText("Orders").
        AssertURLContains("/orders").
        AssertExists("[data-pe-id]").
        Back().
        AssertURLContains("/").
        AssertNoErrors().
        Run()
    _ = sess.IslandStates()

    // 5. Switch back to unauthenticated guest
    c.Guest().Get("/admin").AssertRedirect("/login")
}
```
