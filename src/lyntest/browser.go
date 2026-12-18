package lyntest

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

type fetchMock struct {
	prefix      string
	body        string
	contentType string
	status      int
}

type rpcMock struct {
	match  string
	result any
	ok     bool
	errMsg string
}

type browserStep struct {
	op       string
	selector string
	target   string
	text     string
	tag      string
	value    string
	ms       int
}

type pageSnapshot struct {
	status      int
	contentType string
	body        string
}

type historyEntry struct {
	url     string
	html    string
	title   string
	doc     *domNode
	islands map[string]map[string]any
}

// BrowserSession is a fluent pure-Go headless browser session for testing Lyn SSR pages,
// DOM elements, hydrated island states (data-pe-id / data-pe-state), link navigation,
// Back history, shallow URL updates, mocked/live fetches & RPCs, and UI assertions.
type BrowserSession struct {
	t             testing.TB
	client        *Client
	startPath     string
	pages         map[string]pageSnapshot
	steps         []browserStep
	fetchMocks    []fetchMock
	rpcMocks      []rpcMock
	checkNoErrors bool

	currentURL    string
	currentHTML   string
	title         string
	doc           *domNode
	islands       map[string]map[string]any
	history       []historyEntry
	errors        []string
	lastRPCResult any
	lastFetchBody string
}

// Browser starts a fluent headless browser test session at startPath, optionally pre-rendering extraPaths.
func (c *Client) Browser(startPath string, extraPaths ...string) *BrowserSession {
	c.t.Helper()
	if strings.TrimSpace(startPath) == "" {
		startPath = "/"
	}
	b := &BrowserSession{
		t:         c.t,
		client:    c,
		startPath: startPath,
		pages:     make(map[string]pageSnapshot),
		islands:   make(map[string]map[string]any),
	}
	seen := make(map[string]bool)
	for _, p := range append([]string{startPath}, extraPaths...) {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		resp := c.Get(p)
		if resp.Rec.Code < 300 || resp.Rec.Code >= 400 {
			b.pages[p] = pageSnapshot{
				status:      resp.Rec.Code,
				contentType: resp.Rec.Header().Get("Content-Type"),
				body:        resp.BodyString(),
			}
		}
	}
	return b
}

// MockFetch registers a mocked HTTP response returned when a session fetch matches urlPrefix.
func (b *BrowserSession) MockFetch(urlPrefix, body, contentType string, status int) *BrowserSession {
	if strings.TrimSpace(contentType) == "" {
		contentType = "application/json"
	}
	if status <= 0 {
		status = http.StatusOK
	}
	b.fetchMocks = append(b.fetchMocks, fetchMock{
		prefix:      urlPrefix,
		body:        body,
		contentType: contentType,
		status:      status,
	})
	return b
}

// MockRPC registers a mocked RPC response returned when an RPC function name contains fnContains.
func (b *BrowserSession) MockRPC(fnContains string, result any, ok bool, errMsg string) *BrowserSession {
	b.rpcMocks = append(b.rpcMocks, rpcMock{
		match:  fnContains,
		result: result,
		ok:     ok,
		errMsg: errMsg,
	})
	return b
}

// Wait pauses step execution for ms milliseconds (clamped to >= 0).
func (b *BrowserSession) Wait(ms int) *BrowserSession {
	if ms < 0 {
		ms = 0
	}
	b.steps = append(b.steps, browserStep{op: "wait", ms: ms})
	return b
}

// Navigate pushes the current page onto the history stack and loads path.
func (b *BrowserSession) Navigate(path string) *BrowserSession {
	b.steps = append(b.steps, browserStep{op: "navigate", value: path})
	return b
}

// Back restores the previous page from the browser history stack.
func (b *BrowserSession) Back() *BrowserSession {
	b.steps = append(b.steps, browserStep{op: "back"})
	return b
}

// Click finds the first element matching CSS selector and simulates a click interaction.
func (b *BrowserSession) Click(selector string) *BrowserSession {
	b.steps = append(b.steps, browserStep{op: "click", selector: selector})
	return b
}

// ClickText clicks the first element matching text (exact trimmed match first, then substring).
// When tag is omitted, buttons are searched first followed by links.
func (b *BrowserSession) ClickText(text string, tag ...string) *BrowserSession {
	t := ""
	if len(tag) > 0 {
		t = strings.TrimSpace(tag[0])
	}
	b.steps = append(b.steps, browserStep{op: "clickText", text: text, tag: t})
	return b
}

// Type sets the value of the input/textarea matched by selector (and updates shallow URL query if data-lyn-query is set).
func (b *BrowserSession) Type(selector, value string) *BrowserSession {
	b.steps = append(b.steps, browserStep{op: "type", selector: selector, value: value})
	return b
}

// DragAndDrop simulates dragging sourceSelector onto targetSelector in the DOM tree.
func (b *BrowserSession) DragAndDrop(sourceSelector, targetSelector string) *BrowserSession {
	b.steps = append(b.steps, browserStep{op: "dragAndDrop", selector: sourceSelector, target: targetSelector})
	return b
}

// AssertExists verifies that at least one DOM element matches selector.
func (b *BrowserSession) AssertExists(selector string) *BrowserSession {
	b.steps = append(b.steps, browserStep{op: "assertExists", selector: selector})
	return b
}

// AssertText verifies that the first element matching selector contains text.
func (b *BrowserSession) AssertText(selector, contains string) *BrowserSession {
	b.steps = append(b.steps, browserStep{op: "assertText", selector: selector, text: contains})
	return b
}

// AssertSee verifies that the visible page body text contains text.
func (b *BrowserSession) AssertSee(text string) *BrowserSession {
	b.steps = append(b.steps, browserStep{op: "assertSee", text: text})
	return b
}

// AssertDontSee verifies that the visible page body text does NOT contain text.
func (b *BrowserSession) AssertDontSee(text string) *BrowserSession {
	b.steps = append(b.steps, browserStep{op: "assertDontSee", text: text})
	return b
}

// AssertTitle verifies that the current document <title> contains substr.
func (b *BrowserSession) AssertTitle(contains string) *BrowserSession {
	b.steps = append(b.steps, browserStep{op: "assertTitle", text: contains})
	return b
}

// AssertURLContains verifies that the current URL (path + query) contains sub.
func (b *BrowserSession) AssertURLContains(sub string) *BrowserSession {
	b.steps = append(b.steps, browserStep{op: "assertURL", text: sub})
	return b
}

// AssertNoErrors verifies that zero runtime/HTTP/RPC/hydration errors occurred in the session.
func (b *BrowserSession) AssertNoErrors() *BrowserSession {
	b.checkNoErrors = true
	b.steps = append(b.steps, browserStep{op: "assertNoErrors"})
	return b
}

// Run executes the session from startPath through all queued actions and assertions.
func (b *BrowserSession) Run() *BrowserSession {
	b.t.Helper()
	b.history = nil
	b.errors = nil
	b.lastRPCResult = nil
	b.lastFetchBody = ""
	b.loadPage(b.startPath, false)

	for _, step := range b.steps {
		switch step.op {
		case "wait":
			if step.ms > 0 {
				time.Sleep(time.Duration(step.ms) * time.Millisecond)
			}
		case "navigate":
			b.loadPage(resolveURL(b.currentURL, step.value), true)
		case "back":
			if len(b.history) == 0 {
				b.t.Fatalf("BrowserSession.Back(): history stack is empty at %q", b.currentURL)
			}
			prev := b.history[len(b.history)-1]
			b.history = b.history[:len(b.history)-1]
			b.currentURL = prev.url
			b.currentHTML = prev.html
			b.title = prev.title
			b.doc = prev.doc
			b.islands = prev.islands
		case "click":
			el := b.queryOne(step.selector)
			if el == nil {
				b.t.Fatalf("BrowserSession.Click(%q): element not found on %q", step.selector, b.currentURL)
			}
			b.performClick(el)
		case "clickText":
			el := b.findByText(step.text, step.tag)
			if el == nil {
				b.t.Fatalf("BrowserSession.ClickText(%q, %q): no matching element on %q", step.text, step.tag, b.currentURL)
			}
			b.performClick(el)
		case "type":
			el := b.queryOne(step.selector)
			if el == nil {
				b.t.Fatalf("BrowserSession.Type(%q): element not found on %q", step.selector, b.currentURL)
			}
			el.setAttr("value", step.value)
			if el.tag == "textarea" {
				el.children = []*domNode{{text: step.value, parent: el}}
			}
			if qKey := el.attr("data-lyn-query"); qKey != "" {
				b.pushHistory()
				b.currentURL = setQueryParam(b.currentURL, qKey, step.value)
			}
		case "dragAndDrop":
			src := b.queryOne(step.selector)
			if src == nil {
				b.t.Fatalf("BrowserSession.DragAndDrop: source %q not found on %q", step.selector, b.currentURL)
			}
			dst := b.queryOne(step.target)
			if dst == nil {
				b.t.Fatalf("BrowserSession.DragAndDrop: target %q not found on %q", step.target, b.currentURL)
			}
			if strings.EqualFold(src.attr("draggable"), "false") {
				b.t.Fatalf("BrowserSession.DragAndDrop: source %q is not draggable", step.selector)
			}
			dragID := src.attr("data-drag-id")
			if dragID == "" {
				dragID = src.attr("id")
			}
			if dragID == "" {
				dragID = strings.TrimSpace(src.visibleText())
			}
			dst.setAttr("data-dropped", dragID)
			if src != dst && !isAncestor(src, dst) {
				removeFromParent(src)
				src.parent = dst
				dst.children = append(dst.children, src)
			}
			if rpcFn := dst.attr("data-lyn-rpc"); rpcFn != "" {
				b.execRPC(rpcFn, []any{dragID})
			}
		case "assertExists":
			if b.queryOne(step.selector) == nil {
				b.t.Fatalf("BrowserSession.AssertExists(%q): element not found on %q", step.selector, b.currentURL)
			}
		case "assertText":
			el := b.queryOne(step.selector)
			if el == nil {
				b.t.Fatalf("BrowserSession.AssertText(%q): element not found on %q", step.selector, b.currentURL)
			}
			got := el.visibleText()
			if !strings.Contains(got, step.text) {
				b.t.Fatalf("BrowserSession.AssertText(%q): expected %q in %q", step.selector, step.text, got)
			}
		case "assertSee":
			body := b.BodyText()
			if !strings.Contains(body, step.text) {
				b.t.Fatalf("BrowserSession.AssertSee(%q): not found in page body on %q:\n%s", step.text, b.currentURL, body)
			}
		case "assertDontSee":
			body := b.BodyText()
			if strings.Contains(body, step.text) {
				b.t.Fatalf("BrowserSession.AssertDontSee(%q): unexpectedly found in page body on %q", step.text, b.currentURL)
			}
		case "assertTitle":
			if !strings.Contains(b.title, step.text) {
				b.t.Fatalf("BrowserSession.AssertTitle(%q): got %q on %q", step.text, b.title, b.currentURL)
			}
		case "assertURL":
			if !strings.Contains(b.currentURL, step.text) {
				b.t.Fatalf("BrowserSession.AssertURLContains(%q): got %q", step.text, b.currentURL)
			}
		case "assertNoErrors":
			if len(b.errors) > 0 {
				b.t.Fatalf("BrowserSession.AssertNoErrors(): %s", strings.Join(b.errors, " | "))
			}
		}
	}

	if b.checkNoErrors && len(b.errors) > 0 {
		b.t.Fatalf("BrowserSession.AssertNoErrors(): %s", strings.Join(b.errors, " | "))
	}
	return b
}

// URL returns the session's current URL (path + query).
func (b *BrowserSession) URL() string { return b.currentURL }

// Title returns the current document <title>.
func (b *BrowserSession) Title() string { return b.title }

// BodyText returns the visible text content of <body> (or the document root if no <body> exists).
func (b *BrowserSession) BodyText() string {
	if b.doc == nil {
		return ""
	}
	if body := b.queryOne("body"); body != nil {
		return body.visibleText()
	}
	return b.doc.visibleText()
}

// Errors returns a copy of any runtime/HTTP/RPC/hydration errors recorded during the session.
func (b *BrowserSession) Errors() []string {
	return append([]string(nil), b.errors...)
}

// IslandStates returns a copy of decoded data-pe-state maps keyed by data-pe-id on the current page.
func (b *BrowserSession) IslandStates() map[string]map[string]any {
	out := make(map[string]map[string]any, len(b.islands))
	for k, v := range b.islands {
		out[k] = v
	}
	return out
}

// LastRPCResult returns the decoded result of the most recent RPC executed during the session.
func (b *BrowserSession) LastRPCResult() any { return b.lastRPCResult }

// LastFetchBody returns the response body of the most recent fetch executed during the session.
func (b *BrowserSession) LastFetchBody() string { return b.lastFetchBody }

func (b *BrowserSession) pushHistory() {
	b.history = append(b.history, historyEntry{
		url:     b.currentURL,
		html:    b.currentHTML,
		title:   b.title,
		doc:     b.doc,
		islands: b.islands,
	})
}

func (b *BrowserSession) loadPage(path string, recordHistory bool) {
	if recordHistory {
		b.pushHistory()
	}
	snap, finalPath := b.fetchPage(path)
	b.applyDocument(finalPath, snap.body)
	if snap.status >= 400 {
		b.errors = append(b.errors, fmt.Sprintf("HTTP %d on %s", snap.status, finalPath))
	}
}

func (b *BrowserSession) fetchPage(path string) (pageSnapshot, string) {
	cur := path
	for redirects := 0; redirects < 5; redirects++ {
		if m, ok := b.matchFetchMock(cur); ok {
			return pageSnapshot{status: m.status, contentType: m.contentType, body: m.body}, cur
		}
		if snap, ok := b.pages[cur]; ok {
			return snap, cur
		}
		resp := b.client.Get(cur)
		if resp.Rec.Code >= 300 && resp.Rec.Code < 400 {
			if loc := resp.Rec.Header().Get("Location"); loc != "" {
				cur = resolveURL(cur, loc)
				continue
			}
		}
		snap := pageSnapshot{
			status:      resp.Rec.Code,
			contentType: resp.Rec.Header().Get("Content-Type"),
			body:        resp.BodyString(),
		}
		b.pages[cur] = snap
		return snap, cur
	}
	return pageSnapshot{status: http.StatusLoopDetected, body: "too many redirects"}, cur
}

func (b *BrowserSession) applyDocument(path, rawHTML string) {
	b.currentURL = path
	b.currentHTML = rawHTML
	b.doc = parseHTML(rawHTML)
	b.title = ""
	if tNode := b.queryOne("title"); tNode != nil {
		b.title = strings.TrimSpace(tNode.visibleText())
	}
	b.islands = make(map[string]map[string]any)
	// The state of an island is in <script type="application/json" data-pe-state="ID"> next to it
	states := make(map[string]string)
	for _, el := range querySelectorAll(b.doc, "script[data-pe-state]") {
		if len(el.children) > 0 {
			states[el.attr("data-pe-state")] = el.children[0].text
		}
	}
	for _, el := range querySelectorAll(b.doc, "[data-pe-id]") {
		id := el.attr("data-pe-id")
		rawState, hasState := el.attrs["data-pe-state"]
		if !hasState {
			var payload struct {
				State json.RawMessage `json:"state"`
			}
			if raw, ok := states[id]; ok {
				if err := json.Unmarshal([]byte(raw), &payload); err != nil {
					b.errors = append(b.errors, fmt.Sprintf("invalid data-pe-state on island %q: %v", id, err))
				}
				rawState, hasState = string(payload.State), len(payload.State) > 0
			}
		}
		if !hasState || strings.TrimSpace(rawState) == "" {
			b.islands[id] = map[string]any{}
			continue
		}
		var state map[string]any
		if err := json.Unmarshal([]byte(rawState), &state); err != nil {
			b.errors = append(b.errors, fmt.Sprintf("invalid data-pe-state on island %q: %v", id, err))
			continue
		}
		b.islands[id] = state
	}
}

func (b *BrowserSession) matchFetchMock(target string) (fetchMock, bool) {
	for _, m := range b.fetchMocks {
		if strings.HasPrefix(target, m.prefix) {
			return m, true
		}
	}
	return fetchMock{}, false
}

func (b *BrowserSession) execFetch(target string) (int, string, string) {
	if m, ok := b.matchFetchMock(target); ok {
		b.lastFetchBody = m.body
		if m.status >= 400 {
			b.errors = append(b.errors, fmt.Sprintf("fetch %s returned HTTP %d", target, m.status))
		}
		return m.status, m.body, m.contentType
	}
	resp := b.client.Get(target)
	body := resp.BodyString()
	b.lastFetchBody = body
	if resp.Rec.Code >= 400 {
		b.errors = append(b.errors, fmt.Sprintf("fetch %s returned HTTP %d", target, resp.Rec.Code))
	}
	return resp.Rec.Code, body, resp.Rec.Header().Get("Content-Type")
}

func (b *BrowserSession) execRPC(fn string, args any) {
	for _, m := range b.rpcMocks {
		if strings.Contains(fn, m.match) {
			if !m.ok {
				msg := m.errMsg
				if msg == "" {
					msg = "RPC error"
				}
				b.errors = append(b.errors, fmt.Sprintf("RPC %s failed: %s", fn, msg))
				return
			}
			b.lastRPCResult = m.result
			return
		}
	}
	resp := b.client.RPC(fn, args)
	var env struct {
		OK     bool   `json:"ok"`
		Result any    `json:"result"`
		Error  string `json:"error"`
	}
	if err := json.Unmarshal(resp.Rec.Body.Bytes(), &env); err != nil || !env.OK || resp.Rec.Code >= 400 {
		msg := env.Error
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", resp.Rec.Code)
		}
		b.errors = append(b.errors, fmt.Sprintf("RPC %s failed: %s", fn, msg))
		return
	}
	b.lastRPCResult = env.Result
}

func (b *BrowserSession) performClick(el *domNode) {
	el.setAttr("data-clicked", "true")

	if el.tag == "input" {
		t := strings.ToLower(el.attr("type"))
		if t == "checkbox" || t == "radio" {
			if _, checked := el.attrs["checked"]; checked {
				delete(el.attrs, "checked")
			} else {
				el.setAttr("checked", "")
			}
		}
	}

	if shallow := el.attr("data-lyn-url"); shallow != "" {
		b.pushHistory()
		b.currentURL = resolveURL(b.currentURL, shallow)
	}
	if newTitle := el.attr("data-lyn-title"); newTitle != "" {
		b.title = newTitle
		if tNode := b.queryOne("title"); tNode != nil {
			tNode.children = []*domNode{{text: newTitle, parent: tNode}}
		}
	}
	if rpcFn := el.attr("data-lyn-rpc"); rpcFn != "" {
		var args any = []any{}
		if rawArgs := strings.TrimSpace(el.attr("data-lyn-args")); rawArgs != "" {
			_ = json.Unmarshal([]byte(rawArgs), &args)
		}
		b.execRPC(rpcFn, args)
	}
	if fetchURL := el.attr("data-lyn-fetch"); fetchURL != "" {
		_, body, _ := b.execFetch(fetchURL)
		if targetSel := el.attr("data-lyn-target"); targetSel != "" {
			if tgt := b.queryOne(targetSel); tgt != nil {
				tgt.children = []*domNode{{text: body, parent: tgt}}
			}
		}
	}

	if link := findAncestorOrSelf(el, "a"); link != nil {
		href := strings.TrimSpace(link.attr("href"))
		if href != "" && !strings.HasPrefix(href, "#") && !strings.HasPrefix(strings.ToLower(href), "javascript:") {
			b.loadPage(resolveURL(b.currentURL, href), true)
			return
		}
	}
	if dataHref := strings.TrimSpace(el.attr("data-lyn-href")); dataHref != "" {
		b.loadPage(resolveURL(b.currentURL, dataHref), true)
		return
	}

	isSubmit := (el.tag == "input" && strings.EqualFold(el.attr("type"), "submit")) ||
		(el.tag == "button" && !strings.EqualFold(el.attr("type"), "button") && !strings.EqualFold(el.attr("type"), "reset"))
	if isSubmit {
		if form := findAncestorOrSelf(el, "form"); form != nil {
			b.submitForm(form)
		}
	}
}

func (b *BrowserSession) submitForm(form *domNode) {
	vals := url.Values{}
	walkDOM(form, func(n *domNode) {
		name := n.attr("name")
		if name == "" {
			return
		}
		switch n.tag {
		case "input":
			t := strings.ToLower(n.attr("type"))
			if t == "checkbox" || t == "radio" {
				if _, checked := n.attrs["checked"]; !checked {
					return
				}
			}
			vals.Set(name, n.attr("value"))
		case "textarea":
			vals.Set(name, n.visibleText())
		case "select":
			vals.Set(name, n.attr("value"))
		}
	})
	action := strings.TrimSpace(form.attr("action"))
	if action == "" {
		action = b.currentURL
	}
	resolved := resolveURL(b.currentURL, action)
	method := strings.ToUpper(strings.TrimSpace(form.attr("method")))
	if method == "" || method == http.MethodGet {
		u, err := url.Parse(resolved)
		if err == nil {
			u.RawQuery = vals.Encode()
			resolved = u.RequestURI()
		}
		b.loadPage(resolved, true)
		return
	}
	encoded := vals.Encode()
	resp := b.client.do(method, resolved, []byte(encoded), "application/x-www-form-urlencoded")
	if resp.Rec.Code >= 300 && resp.Rec.Code < 400 {
		if loc := resp.Rec.Header().Get("Location"); loc != "" {
			b.loadPage(resolveURL(resolved, loc), true)
			return
		}
	}
	b.pushHistory()
	b.applyDocument(resolved, resp.BodyString())
	if resp.Rec.Code >= 400 {
		b.errors = append(b.errors, fmt.Sprintf("HTTP %d on %s %s", resp.Rec.Code, method, resolved))
	}
}

func (b *BrowserSession) queryOne(selector string) *domNode {
	matches := querySelectorAll(b.doc, selector)
	if len(matches) == 0 {
		return nil
	}
	return matches[0]
}

func (b *BrowserSession) findByText(needle, tag string) *domNode {
	tags := []string{"button", "a"}
	if tag != "" {
		tags = []string{strings.ToLower(tag)}
	}
	for _, t := range tags {
		els := querySelectorAll(b.doc, t)
		for _, el := range els {
			if strings.TrimSpace(el.visibleText()) == needle {
				return el
			}
		}
		for _, el := range els {
			if strings.Contains(el.visibleText(), needle) {
				return el
			}
		}
	}
	return nil
}

func resolveURL(base, ref string) string {
	bURL, err := url.Parse(base)
	if err != nil || bURL.Path == "" {
		bURL = &url.URL{Path: "/"}
	}
	rURL, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	res := bURL.ResolveReference(rURL)
	if res.Path == "" {
		res.Path = "/"
	}
	return res.RequestURI()
}

func setQueryParam(rawURL, key, value string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	q := u.Query()
	if value == "" {
		q.Del(key)
	} else {
		q.Set(key, value)
	}
	u.RawQuery = q.Encode()
	if u.Path == "" {
		u.Path = "/"
	}
	return u.RequestURI()
}

// -----------------------------------------------------------------------------
// Zero-dependency Pure-Go HTML Parser & CSS Selector Engine

type domNode struct {
	tag      string
	text     string
	attrs    map[string]string
	children []*domNode
	parent   *domNode
}

func (n *domNode) attr(name string) string {
	return n.attrs[strings.ToLower(name)]
}

func (n *domNode) setAttr(name, val string) {
	n.attrs[strings.ToLower(name)] = val
}

func (n *domNode) visibleText() string {
	var sb strings.Builder
	var walk func(cur *domNode)
	walk = func(cur *domNode) {
		if cur.tag == "" {
			sb.WriteString(cur.text)
			return
		}
		if cur.tag == "script" || cur.tag == "style" {
			return
		}
		for _, ch := range cur.children {
			walk(ch)
		}
	}
	walk(n)
	return sb.String()
}

func isVoidTag(tag string) bool {
	switch tag {
	case "area", "base", "br", "col", "embed", "hr", "img", "input", "link", "meta", "param", "source", "track", "wbr":
		return true
	}
	return false
}

func parseHTML(src string) *domNode {
	root := &domNode{tag: "#doc"}
	cur := root
	n := len(src)
	i := 0
	for i < n {
		lt := strings.IndexByte(src[i:], '<')
		if lt < 0 {
			cur.children = append(cur.children, &domNode{text: html.UnescapeString(src[i:]), parent: cur})
			break
		}
		if lt > 0 {
			cur.children = append(cur.children, &domNode{text: html.UnescapeString(src[i : i+lt]), parent: cur})
			i += lt
		}
		// Comment
		if strings.HasPrefix(src[i:], "<!--") {
			end := strings.Index(src[i+4:], "-->")
			if end < 0 {
				break
			}
			i += 4 + end + 3
			continue
		}
		// DOCTYPE or processing instruction
		if i+1 < n && (src[i+1] == '!' || src[i+1] == '?') {
			gt := strings.IndexByte(src[i:], '>')
			if gt < 0 {
				break
			}
			i += gt + 1
			continue
		}
		// Closing tag
		if i+1 < n && src[i+1] == '/' {
			gt := strings.IndexByte(src[i:], '>')
			if gt < 0 {
				break
			}
			closeTag := strings.ToLower(strings.TrimSpace(src[i+2 : i+gt]))
			i += gt + 1
			for p := cur; p != nil && p != root; p = p.parent {
				if p.tag == closeTag {
					cur = p.parent
					break
				}
			}
			continue
		}
		// Opening tag name
		j := i + 1
		for j < n && isTagNameByte(src[j]) {
			j++
		}
		if j == i+1 {
			cur.children = append(cur.children, &domNode{text: "<", parent: cur})
			i++
			continue
		}
		tag := strings.ToLower(src[i+1 : j])
		i = j
		attrs := make(map[string]string)
		selfClosing := false

		for i < n {
			for i < n && isSpaceByte(src[i]) {
				i++
			}
			if i >= n {
				break
			}
			if src[i] == '>' {
				i++
				break
			}
			if src[i] == '/' && i+1 < n && src[i+1] == '>' {
				selfClosing = true
				i += 2
				break
			}
			nameStart := i
			for i < n && !isSpaceByte(src[i]) && src[i] != '=' && src[i] != '>' && src[i] != '/' {
				i++
			}
			attrName := strings.ToLower(src[nameStart:i])
			for i < n && isSpaceByte(src[i]) {
				i++
			}
			val := ""
			if i < n && src[i] == '=' {
				i++
				for i < n && isSpaceByte(src[i]) {
					i++
				}
				if i < n && (src[i] == '"' || src[i] == '\'') {
					quote := src[i]
					i++
					vStart := i
					for i < n && src[i] != quote {
						i++
					}
					val = html.UnescapeString(src[vStart:i])
					if i < n {
						i++
					}
				} else {
					vStart := i
					for i < n && !isSpaceByte(src[i]) && src[i] != '>' && !(src[i] == '/' && i+1 < n && src[i+1] == '>') {
						i++
					}
					val = html.UnescapeString(src[vStart:i])
				}
			}
			if attrName != "" {
				attrs[attrName] = val
			}
		}

		el := &domNode{tag: tag, attrs: attrs, parent: cur}
		cur.children = append(cur.children, el)

		if (tag == "script" || tag == "style") && !selfClosing {
			closeNeedle := "</" + tag
			lowerRest := strings.ToLower(src[i:])
			idx := strings.Index(lowerRest, closeNeedle)
			if idx < 0 {
				el.children = append(el.children, &domNode{text: src[i:], parent: el})
				break
			}
			el.children = append(el.children, &domNode{text: src[i : i+idx], parent: el})
			i += idx + len(closeNeedle)
			if gt := strings.IndexByte(src[i:], '>'); gt >= 0 {
				i += gt + 1
			}
			continue
		}
		if !selfClosing && !isVoidTag(tag) {
			cur = el
		}
	}
	return root
}

func isTagNameByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == ':'
}

func isSpaceByte(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f'
}

func walkDOM(n *domNode, fn func(*domNode)) {
	if n.tag != "" && n.tag != "#doc" {
		fn(n)
	}
	for _, ch := range n.children {
		walkDOM(ch, fn)
	}
}

func findAncestorOrSelf(el *domNode, tag string) *domNode {
	for cur := el; cur != nil && cur.tag != "#doc"; cur = cur.parent {
		if cur.tag == tag {
			return cur
		}
	}
	return nil
}

func isAncestor(anc, node *domNode) bool {
	for cur := node; cur != nil; cur = cur.parent {
		if cur == anc {
			return true
		}
	}
	return false
}

func removeFromParent(el *domNode) {
	siblings := el.parent.children
	for i, s := range siblings {
		if s == el {
			el.parent.children = append(siblings[:i], siblings[i+1:]...)
			break
		}
	}
	el.parent = nil
}

type attrCond struct {
	name string
	op   string // "", "=", "^=", "$=", "*="
	val  string
}

type simpleSelector struct {
	tag     string
	id      string
	classes []string
	attrs   []attrCond
}

type selectorStep struct {
	combinator byte // 0, ' ', '>'
	simple     simpleSelector
}

func querySelectorAll(root *domNode, selector string) []*domNode {
	if root == nil || strings.TrimSpace(selector) == "" {
		return nil
	}
	groups := splitSelectorGroups(selector)
	chains := make([][]selectorStep, 0, len(groups))
	for _, g := range groups {
		if ch := parseSelectorChain(g); len(ch) > 0 {
			chains = append(chains, ch)
		}
	}
	var out []*domNode
	walkDOM(root, func(el *domNode) {
		for _, ch := range chains {
			if matchesChain(el, ch) {
				out = append(out, el)
				return
			}
		}
	})
	return out
}

func splitSelectorGroups(sel string) []string {
	var groups []string
	depth := 0
	var quote byte
	start := 0
	for i := 0; i < len(sel); i++ {
		c := sel[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
		case '[':
			depth++
		case ']':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				groups = append(groups, strings.TrimSpace(sel[start:i]))
				start = i + 1
			}
		}
	}
	groups = append(groups, strings.TrimSpace(sel[start:]))
	return groups
}

func parseSelectorChain(group string) []selectorStep {
	var steps []selectorStep
	i := 0
	n := len(group)
	var comb byte
	for i < n {
		for i < n && isSpaceByte(group[i]) {
			i++
		}
		if i >= n {
			break
		}
		if group[i] == '>' {
			comb = '>'
			i++
			continue
		}
		start := i
		depth := 0
		var quote byte
		for i < n {
			c := group[i]
			if quote != 0 {
				if c == quote {
					quote = 0
				}
				i++
				continue
			}
			if c == '"' || c == '\'' {
				quote = c
			} else if c == '[' {
				depth++
			} else if c == ']' && depth > 0 {
				depth--
			} else if depth == 0 && (isSpaceByte(c) || c == '>') {
				break
			}
			i++
		}
		tok := group[start:i]
		steps = append(steps, selectorStep{
			combinator: comb,
			simple:     parseSimpleSelector(tok),
		})
		comb = ' '
	}
	return steps
}

func parseSimpleSelector(tok string) simpleSelector {
	var s simpleSelector
	i := 0
	n := len(tok)
	if i < n && tok[i] != '#' && tok[i] != '.' && tok[i] != '[' {
		start := i
		for i < n && tok[i] != '#' && tok[i] != '.' && tok[i] != '[' {
			i++
		}
		s.tag = strings.ToLower(tok[start:i])
	}
	for i < n {
		switch tok[i] {
		case '#':
			i++
			start := i
			for i < n && tok[i] != '#' && tok[i] != '.' && tok[i] != '[' {
				i++
			}
			s.id = tok[start:i]
		case '.':
			i++
			start := i
			for i < n && tok[i] != '#' && tok[i] != '.' && tok[i] != '[' {
				i++
			}
			s.classes = append(s.classes, tok[start:i])
		case '[':
			i++
			start := i
			for i < n && tok[i] != ']' {
				i++
			}
			expr := strings.TrimSpace(tok[start:i])
			if i < n {
				i++
			}
			s.attrs = append(s.attrs, parseAttrCond(expr))
		}
	}
	return s
}

func parseAttrCond(expr string) attrCond {
	for _, op := range []string{"^=", "$=", "*=", "="} {
		if k, v, ok := strings.Cut(expr, op); ok {
			v = strings.TrimSpace(v)
			if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
				v = v[1 : len(v)-1]
			}
			return attrCond{name: strings.ToLower(strings.TrimSpace(k)), op: op, val: v}
		}
	}
	return attrCond{name: strings.ToLower(expr)}
}

func matchesChain(el *domNode, chain []selectorStep) bool {
	idx := len(chain) - 1
	if !matchesSimple(el, chain[idx].simple) {
		return false
	}
	cur := el
	for idx > 0 {
		comb := chain[idx].combinator
		idx--
		target := chain[idx].simple
		if comb == '>' {
			if cur.parent == nil || cur.parent.tag == "#doc" || !matchesSimple(cur.parent, target) {
				return false
			}
			cur = cur.parent
		} else {
			found := false
			for p := cur.parent; p != nil && p.tag != "#doc"; p = p.parent {
				if matchesSimple(p, target) {
					cur = p
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
	}
	return true
}

func matchesSimple(el *domNode, s simpleSelector) bool {
	if s.tag != "" && s.tag != "*" && el.tag != s.tag {
		return false
	}
	if s.id != "" && el.attr("id") != s.id {
		return false
	}
	if len(s.classes) > 0 {
		classList := strings.Fields(el.attr("class"))
		for _, want := range s.classes {
			matched := false
			for _, have := range classList {
				if have == want {
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
		}
	}
	for _, ac := range s.attrs {
		val, exists := el.attrs[ac.name]
		if !exists {
			return false
		}
		switch ac.op {
		case "=":
			if val != ac.val {
				return false
			}
		case "^=":
			if !strings.HasPrefix(val, ac.val) {
				return false
			}
		case "$=":
			if !strings.HasSuffix(val, ac.val) {
				return false
			}
		case "*=":
			if !strings.Contains(val, ac.val) {
				return false
			}
		}
	}
	return true
}
