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
	if err == nil && (b.License != "MIT" || len(b.Tags) != 1 || len(b.Components) != 1 || b.Components[0] != "Badge" || b.Requires != nil || b.Description != "</script>") {
		t.Errorf("%+v", b)
	}
	if err != nil || b.Name != "badge" || b.Version != "1.0.0" || b.Schema != BundleSchema || b.Source != validBadgeSrc || b.Author != "Zoë \"Z\" 😀" {
		t.Errorf("%+v %v", b, err)
	}
	for want, call := range map[string]func() (*Bundle, error){
		"there is no component in": func() (*Bundle, error) {
			return ExportBundle(write("funcs.lyng", "package components\n\nfunc Save(x string) string { return x }\n"), Bundle{})
		},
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

// A component that uses others of its project says so, and only goes into a project that has them: with one missing the
// app wouldn't build any more.
func TestBundlesNameWhatTheyNeed(t *testing.T) {
	project := func(files map[string]string) string {
		root := t.TempDir()
		files["go.mod"] = "module shop\n\ngo 1.24\n"
		for name, src := range files {
			p := filepath.Join(root, name)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return root
	}
	head := "package %s\n\nimport \"github.com/lynjsx/lyn-go/lyn\"\n\n"
	part := func(pkg, name, body string) string {
		return strings.Replace(head, "%s", pkg, 1) + "func " + name + "() lyn.Node {\n\treturn (" + body + ")\n}\n"
	}
	from := project(map[string]string{
		"ui/parts/pill.lyng":       part("parts", "Pill", "<i>pill</i>"),
		"ui/components/badge.lyng": part("components", "Badge", "<b>new</b>"),
		"ui/components/card.lyng":  part("components", "Card", "<div><Title /><Badge /><p><Pill /><Badge /></p></div>") + "\nfunc Title() lyn.Node {\n\treturn (<h1>hi</h1>)\n}\n",
	})
	b, err := ExportBundle(filepath.Join(from, "ui/components/card.lyng"), Bundle{Name: "Card"})
	if err != nil || strings.Join(b.Requires, ",") != "Badge,Pill" || strings.Join(b.Components, ",") != "Card,Title" {
		t.Fatalf("%+v %v", b, err)
	}
	raw, _ := json.Marshal(b)
	file := filepath.Join(t.TempDir(), "card.lyn-ui.json")
	if err := Export(filepath.Join(from, "ui/components/card.lyng"), file); err != nil {
		t.Fatal(err)
	}

	to := project(map[string]string{"ui/components/badge.lyng": part("components", "Badge", "<b>theirs</b>")})
	target := filepath.Join(to, "ui", "components")
	fakeGitHub(t, map[string][]answer{"raw.githubusercontent.com/acme/kit/" + testSHA + "/b/Card.lyn-ui.json": {okAnswer(string(raw))[0], okAnswer(string(raw))[0]}})
	installs := map[string]func() error{
		"from Studio": func() error { _, err := InstallBundleJSON(raw, target, true); return err },
		"by lyn":      func() error { _, err := Install(file, to, InstallOptions{Force: true}); return err },
		"from GitHub": func() error {
			_, err := InstallRemotePinned(context.Background(), "b/Card.lyn-ui.json", target, "acme/kit", "main", testSHA, true)
			return err
		},
	}
	for name, install := range installs {
		if err := install(); err == nil || !strings.HasSuffix(err.Error(), "needs Pill, which this project doesn't have: install that first") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(target, "card*")); len(left) != 0 {
		t.Errorf("a refused component is there: %v", left)
	}
	if err := os.WriteFile(filepath.Join(target, "pill.lyng"), []byte(part("components", "Pill", "<i>theirs</i>")), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, install := range installs {
		if err := install(); err != nil {
			t.Errorf("%s, with everything there: %v", name, err)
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
