package dev

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
)

// An address inside an address keeps its secret too, however often it is encoded: in an address, a header, a form and JSON.
func TestAnAddressInAnAddressIsMasked(t *testing.T) {
	inner := "/reset?user=1&token=abc123"
	for _, value := range []string{inner, url.QueryEscape(inner), url.QueryEscape(url.QueryEscape(inner)), "https://shop.example" + inner, "/a%zz?token=abc123"} {
		address := "/login?page=2&next=" + value + "#top"
		if got := RedactURL(address); strings.Contains(got, "abc123") || !strings.HasPrefix(got, "/login?page=2&next=") || !strings.HasSuffix(got, "#top") {
			t.Errorf("%s: %s", address, got)
		}
		if got := RedactHeaders(http.Header{"Referer": {address}})["Referer"]; strings.Contains(got, "abc123") {
			t.Errorf("a header: %s", got)
		}
		b, _ := json.Marshal(redactedBody("page=2&next="+value, "application/x-www-form-urlencoded"))
		if strings.Contains(string(b), "abc123") || !strings.Contains(string(b), `"page":"2"`) {
			t.Errorf("a form: %s", b)
		}
		b, _ = json.Marshal(RedactValue(map[string]any{"next": value, "page": 2.0}))
		if strings.Contains(string(b), "abc123") {
			t.Errorf("JSON: %s", b)
		}
	}
	for _, plain := range []string{"/list?page=2&next=/orders?page=3", "/search?q=50%25", "/a?b=%zz", "/x?next=what%3F"} {
		if got := RedactURL(plain); got != plain {
			t.Errorf("%s has no secret, shown as %s", plain, got)
		}
	}
	if v := RedactValue("Is it a=b? See ?token=1 there"); v != "Is it a=b? See ?token=1 there" {
		t.Errorf("a text: %v", v)
	}
	if !holdsSecret("a%2525252525253Db") {
		t.Error("encoded more often than any program does")
	}
	if got := RedactHeaders(http.Header{"X-Store": {"redis://app:hunter2pass@host"}})["X-Store"]; strings.Contains(got, "hunter2pass") {
		t.Errorf("a header with an address: %s", got)
	}
}

// Masking takes about as long as reading: a big form, or a page full of quotes and colons, doesn't hold the server.
func TestMaskingIsLinear(t *testing.T) {
	texts := map[string]string{
		"quotes": strings.Repeat(`a:"`, 80_000), "colons": strings.Repeat("a:", 100_000) + "@x", "at": strings.Repeat("a:@", 80_000),
		"params": strings.Repeat("?a=b&", 40_000), "percent": strings.Repeat("%25", 80_000), "json": strings.Repeat(`{"a":"b"},`, 20_000),
	}
	start := time.Now()
	for name, text := range texts {
		one := time.Now()
		p := NewProfiler()
		p.RecordRequest(lyn.RequestRecord{Method: "POST", Path: "/", URI: "/?" + text, Body: text, Headers: http.Header{"Content-Type": {"application/x-www-form-urlencoded"}, "Referer": {text}},
			ResponsePreview: text, Error: text, Timestamp: time.Now()})
		_ = p.Entries()
		t.Logf("%s: %v", name, time.Since(one))
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Errorf("masking took %v", took)
	}
}

func TestALongStatementIsShownInPart(t *testing.T) {
	x := func(n int) string { return strings.Repeat("x", n) }
	for _, c := range [][2]string{
		{"é" + x(99_999), "é" + x(99_999)},
		{"é" + x(100_000), "é" + x(99_999) + "… (cut at 100,000 characters)"},
		{x(99_995) + "hunter2pass" + x(20), x(99_995) + strings.Repeat("•", 5) + "… (cut at 100,000 characters)"},
	} {
		p := NewProfiler()
		p.RecordRequest(lyn.RequestRecord{Method: "POST", Path: "/", URI: "/", Body: `{"password":"hunter2pass"}`, Headers: http.Header{"Content-Type": {"application/json"}},
			Queries: []lyn.QueryNote{{SQL: c[0]}}, QueryCount: 1, Timestamp: time.Now()})
		if got := p.Entries()[0].Queries[0].SQL; got != c[1] {
			t.Errorf("%d bytes ending with %q, want %d with %q", len(got), got[len(got)-60:], len(c[1]), c[1][len(c[1])-60:])
		}
	}
}

func TestAParameterNameThatCannotBeDecoded(t *testing.T) {
	if !holdsSecret("/reset?%zz_token=abc") || holdsSecret("/list?%zz_page=2") {
		t.Error("the name is read as it is written")
	}
}
