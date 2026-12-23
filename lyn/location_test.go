package lyn_test

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
)

// A redirect's address goes out in ASCII over a real connection, whoever made the redirect: cut to one byte, U+012F would
// be a slash (another site's address) and U+010A a line break (another header).
func TestRedirectAddressesAreASCII(t *testing.T) {
	app, rt, _ := newBaselineApp(t)
	rt.RegisterPage(lyn.PageRoute{Component: "p.Go", Pattern: "/go", Render: func(rc *lyn.RenderContext, _ map[string]string) lyn.Node {
		rc.PageRedirect(rc.Session.Page.Query.Get("next"))
		return nil
	}})
	app.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/by-hand":
				w.Header().Set("Location", r.URL.Query().Get("next"))
				w.Header().Set("X-City", r.URL.Query().Get("next"))
				w.WriteHeader(http.StatusSeeOther)
			case "/std":
				http.Redirect(w, r, r.URL.Query().Get("next"), http.StatusSeeOther)
			default:
				next.ServeHTTP(w, r)
			}
		})
	})
	srv := httptest.NewServer(app)
	defer srv.Close()
	get := func(path string) (textproto.MIMEHeader, string) {
		t.Helper()
		c, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		_, _ = io.WriteString(c, "GET "+path+" HTTP/1.1\r\nHost: shop.example\r\nConnection: close\r\n\r\n")
		raw, _ := io.ReadAll(c)
		head, _, _ := strings.Cut(string(raw), "\r\n\r\n")
		r := textproto.NewReader(bufio.NewReader(strings.NewReader(head + "\r\n\r\n")))
		_, _ = r.ReadLine()
		h, err := r.ReadMIMEHeader()
		if err != nil {
			t.Fatalf("%s: %v\n%s", path, err, head)
		}
		return h, head
	}
	for next, want := range map[string]string{
		"/%C4%AF/other.example": "/%C4%AF/other.example", "/%C4%8D%C4%8ASet-Cookie:%20a=b": "/%C4%8D%C4%8ASet-Cookie:%20a=b", "/caf%C3%A9?q=%E2%82%AC": "/caf%C3%A9?q=%E2%82%AC",
	} {
		for _, path := range []string{"/go", "/by-hand", "/std"} {
			h, head := get(path + "?next=" + strings.ReplaceAll(next, "?", "%3F"))
			if got := h["Location"]; len(got) != 1 || !strings.EqualFold(got[0], want) || h.Get("Set-Cookie") != "" {
				t.Errorf("%s to %s: %q\n%s", path, next, got, head)
			}
		}
	}
	// Other headers keep whole UTF-8 characters
	if h, _ := get("/by-hand?next=/%C4%8D%C4%8A"); h.Get("X-City") != "/\u010d\u010a" {
		t.Errorf("%q", h.Get("X-City"))
	}
	if h, _ := get("/caf%C3%A9/"); h.Get("Location") != "/caf%C3%A9" {
		t.Errorf("without its slash: %q", h.Get("Location"))
	}
}

func TestEncodeLocation(t *testing.T) {
	for in, want := range map[string]string{
		"": "", "/a?b=c&d=%20#x": "/a?b=c&d=%20#x", "/č": "/%C4%8D", "/a b\tc": "/a%20b%09c", "/a\r\nX: y\x00": "/aX:%20y", "/\xff\x7f": "/%FF%7F", "https://ex.example/€": "https://ex.example/%E2%82%AC",
	} {
		if got := lyn.EncodeLocation(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
