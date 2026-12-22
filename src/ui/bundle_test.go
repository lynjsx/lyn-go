package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A bundle is JSON from anywhere: what isn't one is refused by name, and nothing is written.
func TestInstallBundleJSON(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "my parts")
	bundle := func(b Bundle) string { raw, _ := json.Marshal(b); return string(raw) }
	for want, raw := range map[string]string{
		"invalid bundle JSON":       "{",
		"cannot unmarshal":          `{"schema": 5}`,
		"unsupported bundle schema": bundle(Bundle{Name: "Badge", Source: validBadgeSrc}),
		"contains empty source":     bundle(Bundle{Schema: BundleSchema, Name: "Badge", Source: " \r\n"}),
		"invalid component name":    bundle(Bundle{Schema: BundleSchema, Name: "../Badge", Source: validBadgeSrc}),
		"failed compilation":        bundle(Bundle{Schema: BundleSchema, Name: "Badge", Source: semanticErrSrc}),
	} {
		if _, err := InstallBundleJSON([]byte(raw), dir, false); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("a refused bundle left %v", left)
	}

	// Without a package line it gets the folder's; Windows line endings stay
	src := strings.ReplaceAll(strings.TrimPrefix(validBadgeSrc, "package components\n"), "\n", "\r\n")
	good := bundle(Bundle{Schema: BundleSchema, Name: "BadgeOfHonour", Source: src})
	path, err := InstallBundleJSON([]byte(good), dir, false)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if filepath.Base(path) != "badge_of_honour.lyng" || !strings.HasPrefix(string(b), "package myparts\n") || !strings.Contains(string(b), "func Badge(label string) lyn.Node {\r\n") {
		t.Errorf("%s:\n%q", path, b)
	}
	if _, err := InstallBundleJSON([]byte(good), dir, false); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("a second time: %v", err)
	}
	if _, err := InstallBundleJSON([]byte(good), dir, true); err != nil {
		t.Errorf("with force: %v", err)
	}
}

func TestExportBundleFieldsAndRefusals(t *testing.T) {
	dir := t.TempDir()
	write := func(name, src string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	b, err := ExportBundle(write("badge.lyng", validBadgeSrc), Bundle{Author: "Zoë \"Z\" 😀", Description: "</script>"})
	if err != nil || b.Name != "badge" || b.Version != "1.0.0" || b.Schema != BundleSchema || b.Source != validBadgeSrc || b.Author != "Zoë \"Z\" 😀" {
		t.Errorf("%+v %v", b, err)
	}
	for want, call := range map[string]func() (*Bundle, error){
		"no-such.lyng":           func() (*Bundle, error) { return ExportBundle(filepath.Join(dir, "no-such.lyng"), Bundle{}) },
		"invalid component name": func() (*Bundle, error) { return ExportBundle(write("a b.lyng", validBadgeSrc), Bundle{}) },
		"blocked by compile error": func() (*Bundle, error) {
			return ExportBundle(write("broken.lyng", syntaxErrSrc), Bundle{Name: "Broken"})
		},
	} {
		if b, err := call(); err == nil || b != nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v %v", want, b, err)
		}
	}
}

// Redirects on the same host are followed, not without end.
func TestRemoteFetchFollowsAFewRedirects(t *testing.T) {
	old := HTTPClient.Transport
	defer func() { HTTPClient.Transport = old }()
	asked, end := 0, 3
	HTTPClient.Transport = r2Transport(func(r *http.Request) (*http.Response, error) {
		if asked++; asked > end {
			return r2Response(r, http.StatusOK, "here", nil), nil
		}
		return r2Response(r, http.StatusFound, "", http.Header{"Location": {"https://raw.githubusercontent.com/a/b/main/next"}}), nil
	})
	if b, err := fetchRemote(context.Background(), "https://raw.githubusercontent.com/a/b/main/x"); err != nil || string(b) != "here" {
		t.Errorf("%q %v", b, err)
	}
	asked, end = 0, 1000
	if _, err := fetchRemote(context.Background(), "https://raw.githubusercontent.com/a/b/main/x"); err == nil || !strings.Contains(err.Error(), "too many redirects") || asked > 6 {
		t.Errorf("after %d requests: %v", asked, err)
	}
}
