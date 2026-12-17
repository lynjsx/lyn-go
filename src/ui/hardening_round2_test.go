package ui

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type r2Transport func(*http.Request) (*http.Response, error)

func (f r2Transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func r2Response(r *http.Request, status int, body string, header http.Header) *http.Response {
	if header == nil {
		header = http.Header{}
	}
	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: r}
}

// H-43: the registry must not be able to send the CLI to another host.
func TestH43RemoteFetchStaysOnItsHost(t *testing.T) {
	old := HTTPClient.Transport
	defer func() { HTTPClient.Transport = old }()
	var hosts []string
	HTTPClient.Transport = r2Transport(func(r *http.Request) (*http.Response, error) {
		hosts = append(hosts, r.URL.Scheme+"://"+r.URL.Host)
		if r.URL.Host == "raw.githubusercontent.com" {
			return r2Response(r, http.StatusFound, "", http.Header{"Location": {"http://169.254.169.254/latest/meta-data"}}), nil
		}
		return r2Response(r, http.StatusOK, `{"items":[]}`, nil), nil
	})
	if _, err := ListRemote(context.Background(), "", ""); err == nil {
		t.Error("a redirect to another host was followed")
	}
	if len(hosts) != 1 {
		t.Errorf("requests went to %v", hosts)
	}
}

// H-43: a file over the limit is an error, not a silently cut-off component.
func TestH43OversizedRemoteFileIsAnError(t *testing.T) {
	old := HTTPClient.Transport
	defer func() { HTTPClient.Transport = old }()
	HTTPClient.Transport = r2Transport(func(r *http.Request) (*http.Response, error) {
		return r2Response(r, http.StatusOK, strings.Repeat("x", 3<<20), nil), nil
	})
	if b, err := fetchRemote(context.Background(), "https://raw.githubusercontent.com/a/b/main/x"); err == nil {
		t.Fatalf("got %d bytes of a 3 MiB file and no error", len(b))
	}
}

// H-43: --force replaces the component's file, never the file a symbolic link in its place points to.
func TestH43ForceDoesNotWriteThroughASymlink(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "precious.txt")
	if err := os.WriteFile(outside, []byte("precious"), 0o600); err != nil {
		t.Fatal(err)
	}
	name := Catalog()[0].Name
	dest, err := Add(name, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dest); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, dest); err != nil {
		t.Skip(err)
	}
	if _, err := Add(name, dir, InstallOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(outside); string(b) != "precious" {
		t.Fatal("--force overwrote a file outside the project")
	}
	if fi, err := os.Lstat(dest); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("component not installed: %v %v", fi, err)
	}
}
