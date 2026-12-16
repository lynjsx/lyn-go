package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// specEncode is an independent implementation of the SigV4 UriEncode spec used to cross-check.
func specEncode(s string, keepSlash bool) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || strings.IndexByte("-_.~", c) >= 0 || (keepSlash && c == '/') {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// sigV4Server verifies every request's SigV4 signature the way S3 does (canonical URI = path as
// sent, canonical query = re-encoded decoded parameters) and records what it saw.
type sigV4Server struct {
	mu       sync.Mutex
	paths    []string
	queries  []string
	sigOK    []bool
	secret   string
	region   string
	srv      *httptest.Server
	response string
}

func newSigV4Server(t *testing.T) *sigV4Server {
	s := &sigV4Server{secret: "SECRET", region: "us-east-1"}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		var keys []string
		for k := range q {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var parts []string
		for _, k := range keys {
			for _, v := range q[k] {
				parts = append(parts, specEncode(k, false)+"="+specEncode(v, false))
			}
		}
		amzDate := r.Header.Get("X-Amz-Date")
		payloadHash := r.Header.Get("X-Amz-Content-Sha256")
		canonical := strings.Join([]string{
			r.Method, r.URL.EscapedPath(), strings.Join(parts, "&"),
			"host:" + r.Host + "\nx-amz-content-sha256:" + payloadHash + "\nx-amz-date:" + amzDate + "\n",
			"host;x-amz-content-sha256;x-amz-date", payloadHash,
		}, "\n")
		scope := amzDate[:8] + "/" + s.region + "/s3/aws4_request"
		sts := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + sha256Hex([]byte(canonical))
		k := hmacSHA256(hmacSHA256(hmacSHA256(hmacSHA256([]byte("AWS4"+s.secret), amzDate[:8]), s.region), "s3"), "aws4_request")
		ok := strings.HasSuffix(r.Header.Get("Authorization"), "Signature="+fmt.Sprintf("%x", hmacSHA256(k, sts)))
		s.mu.Lock()
		s.paths = append(s.paths, r.URL.EscapedPath())
		s.queries = append(s.queries, r.URL.RawQuery)
		s.sigOK = append(s.sigOK, ok)
		resp := s.response
		s.mu.Unlock()
		_, _ = io.Copy(io.Discard, r.Body)
		if resp != "" {
			_, _ = w.Write([]byte(resp))
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *sigV4Server) last() (string, string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.paths) - 1
	return s.paths[n], s.queries[n], s.sigOK[n]
}

// Finding 7: S3 keys are URI-encoded per segment; query/fragment characters can't alter the request.
func TestS3KeysAreURIEncodedAndSigned(t *testing.T) {
	srv := newSigV4Server(t)
	d := NewS3Disk(S3Config{Endpoint: srv.srv.URL, Bucket: "bkt", AccessKeyID: "AK", SecretAccessKey: "SECRET"})
	ctx := context.Background()

	for _, bad := range []string{"avatars/me.png?acl", "?list-type=2", "x#frag", "a/../b"} {
		if err := d.Put(ctx, bad, []byte("x")); !errors.Is(err, ErrInvalidPath) {
			t.Fatalf("Put(%q) = %v", bad, err)
		}
		if _, err := d.Get(ctx, bad); !errors.Is(err, ErrInvalidPath) {
			t.Fatalf("Get(%q) = %v", bad, err)
		}
		if err := d.Delete(ctx, bad); !errors.Is(err, ErrInvalidPath) {
			t.Fatalf("Delete(%q) = %v", bad, err)
		}
	}

	key := "my docs/a b+c%(1)!*'é.png"
	if err := d.Put(ctx, key, []byte("x")); err != nil {
		t.Fatal(err)
	}
	path, query, ok := srv.last()
	if want := "/bkt/" + specEncode(key, true); path != want || query != "" || !ok {
		t.Fatalf("Put sent path=%q query=%q sigOK=%v, want %q", path, query, ok, want)
	}
	if _, err := d.Get(ctx, key); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := srv.last(); !ok {
		t.Fatal("GET signature mismatch")
	}

	srv.mu.Lock()
	srv.response = `<ListBucketResult><Contents><Key>my docs/x</Key></Contents></ListBucketResult>`
	srv.mu.Unlock()
	if _, err := d.List(ctx, "my docs/a+b~"); err != nil {
		t.Fatal(err)
	}
	_, query, ok = srv.last()
	if query != "list-type=2&prefix=my%20docs%2Fa%2Bb~" || !ok {
		t.Fatalf("List sent query=%q sigOK=%v", query, ok)
	}

	pre, err := d.PresignedURL(key, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(pre, "?") != 1 || strings.Contains(pre, "#") {
		t.Fatalf("presigned URL must have exactly one '?': %s", pre)
	}
	pu, err := url.Parse(pre)
	if err != nil || pu.EscapedPath() != "/bkt/"+specEncode(key, true) {
		t.Fatalf("unexpected presigned path: %v %v", pu, err)
	}
	if got := awsURIEncode("a/b c", true); got != "a%2Fb%20c" {
		t.Fatalf("encodeSlash: %q", got)
	}
	pub := NewS3Disk(S3Config{Endpoint: "http://x", Bucket: "b", PublicBaseURL: "https://cdn.test/"})
	if got := pub.URL("a b/c#d"); got != "" {
		t.Fatalf("invalid key must have no URL, got %q", got)
	}
	if got := pub.URL("a b/c.png"); got != "https://cdn.test/a%20b/c.png" {
		t.Fatalf("unexpected public URL %q", got)
	}
}
