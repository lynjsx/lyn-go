package ui

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testSHA      = "0123456789abcdef0123456789abcdef01234567"
	testSource   = "package anything\n\nimport \"github.com/lynjsx/lyn-go/lyn\"\n\nfunc Badge(label string) lyn.Node {\n\treturn (<span class=\"badge\">{label}</span>)\n}\n"
	commitPath   = "api.github.com/repos/acme/kit/commits/main"
	treePath     = "api.github.com/repos/acme/kit/git/trees/" + testSHA + "?recursive=1"
	registryPath = "raw.githubusercontent.com/acme/kit/" + testSHA + "/registry.json"
	badgePath    = "raw.githubusercontent.com/acme/kit/" + testSHA + "/Badge.lyng"
)

type answer struct {
	status int
	body   string
	header map[string]string
}

// fakeGitHub answers for both of GitHub's hosts from a real HTTP server: answers are keyed by host/path?query, and
// each entry of a list is used once (the last one stays). It returns what was asked, in order.
func fakeGitHub(t *testing.T, answers map[string][]answer) func() []string {
	t.Helper()
	var mu sync.Mutex
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("X-Test-Host") + r.URL.EscapedPath()
		if r.URL.RawQuery != "" {
			key += "?" + r.URL.RawQuery
		}
		mu.Lock()
		asked = append(asked, key)
		list := answers[key]
		if len(list) > 1 {
			answers[key] = list[1:]
		}
		mu.Unlock()
		if len(list) == 0 {
			http.Error(w, "404: Not Found", http.StatusNotFound)
			return
		}
		a := list[0]
		for k, v := range a.header {
			w.Header().Set(k, v)
		}
		if a.status == -1 { // the connection breaks in the middle of the body
			w.Header().Set("Content-Length", "1000")
			_, _ = w.Write([]byte(a.body))
			return
		}
		w.WriteHeader(a.status)
		_, _ = w.Write([]byte(a.body))
	}))
	old := HTTPClient.Transport
	HTTPClient.Transport = r2Transport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" || r.Header.Get("User-Agent") != "lyn-studio" {
			t.Errorf("request to %s as %q", r.URL, r.Header.Get("User-Agent"))
		}
		r2 := r.Clone(r.Context())
		r2.Header.Set("X-Test-Host", r.URL.Host)
		r2.URL.Scheme, r2.URL.Host = "http", strings.TrimPrefix(srv.URL, "http://")
		return http.DefaultTransport.RoundTrip(r2)
	})
	ResetRemote()
	t.Cleanup(func() { HTTPClient.Transport = old; ResetRemote(); srv.Close() })
	return func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(asked) }
}

func okAnswer(body string) []answer { return []answer{{status: 200, body: body}} }

func text(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

// A repository without registry.json is listed from its folders, at one commit.
func TestRemoteListingFromFolders(t *testing.T) {
	node := func(path string) string {
		b, _ := json.Marshal(path)
		return `{"type":"blob","path":` + string(b) + `}`
	}
	paths := []string{
		"components/data-entry/DatePicker/component/date.lyng", "components/data-entry/DatePicker/component/second.lyng",
		"components/data-entry/DatePicker/demo/Demo.lyng", "components/data-entry/DatePicker/docs/README.md",
		"components/data-entry/DatePicker/faq/FAQ.md", "components/data-entry/DatePicker/preview/shot one.png",
		"components/data-entry/OnlyDocs/docs/README.md",
		"Badge/component/badge.lyn-ui.json", "Badge/preview/run.sh",
		"extras/Fancy.lyng", "élan/Ünï.lyng", "Root.lyng",
		"README.md", "a/../../b.lyng", `win\dows.lyng`,
	}
	nodes := []string{`{"type":"tree","path":"components/data-entry/Folder/component/x.lyng"}`}
	for _, p := range paths {
		nodes = append(nodes, node(p))
	}
	asked := fakeGitHub(t, map[string][]answer{
		commitPath: okAnswer(`{"sha":"` + strings.ToUpper(testSHA) + `"}`),
		treePath:   okAnswer(`{"tree":[` + strings.Join(nodes, ",") + `]}`),
	})
	l, err := ListRemoteRegistry(context.Background(), "acme/kit", "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if l.Source != "github-tree" || text(l.Commit) != testSHA || l.Branch != "main" || l.Empty || l.Cached {
		t.Errorf("listing %+v", l)
	}
	by := map[string]RemoteEntry{}
	for _, it := range l.Items {
		by[it.Name] = it
		if it.Author != "acme" || it.Version != "1.0.0" {
			t.Errorf("%s: author %q, version %q", it.Name, it.Author, it.Version)
		}
	}
	if len(l.Items) != 5 {
		t.Errorf("%d items: %+v", len(l.Items), l.Items)
	}
	d := by["DatePicker"]
	if d.File != paths[0] || d.Category != "Data Entry" || text(d.Demo) != paths[2] || text(d.Docs) != paths[3] || text(d.FAQ) != paths[4] ||
		text(d.Image) != paths[5] || text(d.ImageURL) != "https://raw.githubusercontent.com/acme/kit/"+testSHA+"/components/data-entry/DatePicker/preview/shot%20one.png" ||
		!slices.Equal(d.Tags, []string{"data entry", "lyn", "demo", "docs", "faq"}) || text(d.Website) != "https://github.com/acme" {
		t.Errorf("DatePicker = %+v", d)
	}
	if b := by["Badge"]; b.Kind != "bundle" || b.Category != "Components" || b.Image != nil || b.ImageURL != nil || b.Demo != nil {
		t.Errorf("Badge = %+v", b)
	}
	if by["Fancy"].Category != "Extras" || by["Ünï"].Category != "Élan" || by["Root"].Category != "General" {
		t.Errorf("categories of single files: %q %q %q", by["Fancy"].Category, by["Ünï"].Category, by["Root"].Category)
	}
	if !slices.Equal(l.Categories, []string{"Components", "Data Entry", "Extras", "General", "Élan"}) {
		t.Errorf("categories %q", l.Categories)
	}
	if want := []string{commitPath, registryPath, treePath}; !slices.Equal(asked(), want) {
		t.Errorf("asked %q", asked())
	}
}

// registry.json may be {"components"}, {"items"} or a list; entries with a path that can't be installed are left out.
func TestRemoteListingFromRegistryFile(t *testing.T) {
	entry := `{"file":"/ui/Thing.lyng","image":"img/a b.png","docs":"docs/x.md","faq":"../x.md","demo":"demo.exe","tags":["A","a",7],"website":"https://a.example/","date":"2026-01-02"}`
	for name, c := range map[string]struct {
		body  string
		items int
	}{
		"components": {`{"components":[` + entry + `]}`, 1},
		"items":      {`{"items":[` + entry + `,{"file":"x.sh"},{"file":"a/../b.lyng"},{"file":7},{}]}`, 1},
		"list":       {`[` + entry + `]`, 1},
		"empty":      {`{"components":[]}`, 0},
	} {
		t.Run(name, func(t *testing.T) {
			fakeGitHub(t, map[string][]answer{commitPath: okAnswer(`{"sha":"` + testSHA + `"}`), registryPath: okAnswer(c.body)})
			l, err := ListRemoteRegistry(context.Background(), "acme/kit", "main", "", false)
			if err != nil || l.Source != "registry.json" || len(l.Items) != c.items || l.Empty != (c.items == 0) {
				t.Fatalf("%+v %v", l, err)
			}
			if b, _ := json.Marshal(l); strings.Contains(string(b), `"items":null`) || strings.Contains(string(b), `"tags":null`) || strings.Contains(string(b), `"categories":null`) {
				t.Errorf("a list is null: %s", b)
			}
			if c.items == 0 {
				return
			}
			it := l.Items[0]
			if it.Name != "Thing" || it.File != "ui/Thing.lyng" || it.Category != "General" || it.Author != "acme" || it.Version != "1.0.0" ||
				text(it.Website) != "https://a.example/" || it.ContributedAt != "2026-01-02" || text(it.Docs) != "docs/x.md" ||
				it.FAQ != nil || it.Demo != nil || !strings.HasSuffix(text(it.ImageURL), "/img/a%20b.png") {
				t.Errorf("item %+v", it)
			}
			if !slices.Equal(l.Tags, []string{"7", "a"}) {
				t.Errorf("tags %q", l.Tags)
			}
		})
	}
}

// What GitHub answers when it doesn't give what was asked: an error that says why, never an empty listing that is then
// kept for minutes.
func TestRemoteWhenGitHubRefusesOrBreaks(t *testing.T) {
	sha := okAnswer(`{"sha":"` + testSHA + `"}`)
	for name, c := range map[string]struct {
		answers map[string][]answer
		want    string // in the error; "" = an empty listing
	}{
		"rate limited":            {map[string][]answer{commitPath: {{status: 403, body: `{"message":"API rate limit exceeded"}`}}}, "HTTP 403: GitHub answers a limited number of requests per hour; try again later"},
		"rate limited at files":   {map[string][]answer{commitPath: sha, treePath: {{status: 429}}}, "HTTP 429: GitHub answers a limited number"},
		"moved":                   {map[string][]answer{commitPath: {{status: 301, header: map[string]string{"Location": "https://api.github.com/repositories/1/commits/main"}}}}, "acme/kit has moved on GitHub"},
		"server errors":           {map[string][]answer{commitPath: {{status: 502}}}, "HTTP 502"},
		"commit is not JSON":      {map[string][]answer{commitPath: okAnswer("<html>login</html>")}, "could not resolve acme/kit@main to a commit"},
		"commit is junk":          {map[string][]answer{commitPath: okAnswer(`{"sha":"../../x"}`)}, "could not resolve"},
		"files are not JSON":      {map[string][]answer{commitPath: sha, treePath: okAnswer("<html>")}, "is not JSON"},
		"files have another type": {map[string][]answer{commitPath: sha, treePath: okAnswer(`{"tree":"no"}`)}, "is not JSON"},
		"body breaks off":         {map[string][]answer{commitPath: {{status: -1, body: "{"}}}, "unexpected EOF"},
		"body is too large":       {map[string][]answer{commitPath: okAnswer(strings.Repeat("x", remoteMaxBytes+1))}, "is larger than"},
		"no such repository":      {map[string][]answer{}, ""},
		"no commits yet":          {map[string][]answer{commitPath: {{status: 409}}}, ""},
		"no files":                {map[string][]answer{commitPath: sha}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			fakeGitHub(t, c.answers)
			cache := t.TempDir()
			l, err := ListRemoteRegistry(context.Background(), "acme/kit", "main", cache, false)
			if c.want == "" {
				if err != nil || !l.Empty || l.Source != "github" || l.Items == nil {
					t.Fatalf("%+v %v", l, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("listing %+v, error %v, want %q", l, err, c.want)
			}
			if files, _ := os.ReadDir(cache); len(files) != 0 {
				t.Errorf("the failure was cached: %v", files)
			}
		})
	}
}

// Without a network there is an error, and a short outage is waited for.
func TestRemoteRetries(t *testing.T) {
	asked := fakeGitHub(t, map[string][]answer{commitPath: {{status: 503}, {status: 200, body: `{"sha":"` + testSHA + `"}`}}})
	if sha, err := ResolveCommit(context.Background(), "acme/kit", "main"); err != nil || sha != testSHA {
		t.Fatalf("after one 503: %q %v", sha, err)
	}
	if n := len(asked()); n != 2 {
		t.Errorf("%d requests", n)
	}
	// The answer is kept for a minute, and a commit needs no question
	for _, ref := range []string{"main", testSHA, strings.ToUpper(testSHA)} {
		if sha, err := ResolveCommit(context.Background(), "acme/kit", ref); err != nil || sha != testSHA {
			t.Errorf("%s = %q %v", ref, sha, err)
		}
	}
	if n := len(asked()); n != 2 {
		t.Errorf("%d requests: the commit isn't cached", n)
	}

	ResetRemote()
	tries := 0
	HTTPClient.Transport = r2Transport(func(*http.Request) (*http.Response, error) { tries++; return nil, errors.New("no route to host") })
	if _, err := ResolveCommit(context.Background(), "acme/kit", "main"); err == nil || !strings.Contains(err.Error(), "failed to fetch https://api.github.com/") || !strings.Contains(err.Error(), "no route to host") {
		t.Errorf("offline: %v", err)
	}
	if tries != 3 {
		t.Errorf("%d tries", tries)
	}
	// A closed page doesn't wait for more tries
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tries = 0
	if _, err := ResolveCommit(ctx, "acme/kit", "main"); err == nil || tries > 1 {
		t.Errorf("cancelled: %v after %d tries", err, tries)
	}
}

func TestRemoteRefusesOtherAddresses(t *testing.T) {
	asked := fakeGitHub(t, map[string][]answer{})
	ctx := context.Background()
	for _, u := range []string{"http://api.github.com/x", "https://api.github.com.evil.example/x", "https://evil.example/", "file:///etc/passwd"} {
		if _, _, err := fetchGitHub(ctx, u); err == nil {
			t.Errorf("fetched %s", u)
		}
	}
	for _, c := range [][2]string{{"acme", "main"}, {"acme/kit/x", "main"}, {"acme/..", "main"}, {"a b/c", "main"}, {"acme/kit?x", "main"}, {"acme/kit", "../../other"}, {"acme/kit", "a?b"}, {"acme/kit", "a\nb"}, {"é/kit", "main"}} {
		if _, err := ListRemoteRegistry(ctx, c[0], c[1], "", false); err == nil {
			t.Errorf("listed %q", c)
		}
		if _, err := ResolveCommit(ctx, c[0], c[1]); err == nil {
			t.Errorf("resolved %q", c)
		}
		if _, err := PreviewRemote(ctx, "a.lyng", c[0], c[1]); err == nil {
			t.Errorf("previewed %q", c)
		}
	}
	for _, file := range []string{"", "/", "../a.lyng", "a/../b.lyng", `a\b.lyng`, "a.go", "a.lyng\x00", "a\n.lyng", ".env", "registry.json"} {
		if _, err := PreviewRemote(ctx, file, "acme/kit", testSHA); err == nil {
			t.Errorf("previewed %q", file)
		}
		if _, err := InstallRemotePinned(ctx, file, t.TempDir(), "acme/kit", "main", testSHA, false); err == nil {
			t.Errorf("installed %q", file)
		}
	}
	if len(asked()) != 0 {
		t.Errorf("GitHub was asked for %q", asked())
	}
}

func TestRemoteListingCache(t *testing.T) {
	answers := map[string][]answer{commitPath: okAnswer(`{"sha":"` + testSHA + `"}`), registryPath: okAnswer(`[{"file":"A.lyng"}]`)}
	asked := fakeGitHub(t, answers)
	cache := filepath.Join(t.TempDir(), "with space", "cache")
	list := func(refresh bool) *RemoteListing {
		t.Helper()
		l, err := ListRemoteRegistry(context.Background(), "acme/kit", "main", cache, refresh)
		if err != nil || len(l.Items) != 1 || l.Items[0].Name != "A" {
			t.Fatalf("%+v %v", l, err)
		}
		return l
	}
	if list(false).Cached || !list(false).Cached || list(true).Cached {
		t.Error("the second listing comes from the cache, a refresh doesn't")
	}
	files, _ := filepath.Glob(filepath.Join(cache, "*.json"))
	if len(files) != 1 {
		t.Fatalf("cache files %v", files)
	}
	// Five minutes old, or broken: read again
	old := time.Now().Add(-remoteCacheTTL - time.Second)
	if err := os.Chtimes(files[0], old, old); err != nil {
		t.Fatal(err)
	}
	n := len(asked())
	if list(false).Cached || len(asked()) == n {
		t.Error("an old listing was used")
	}
	if err := os.WriteFile(files[0], []byte(`{"items":`), 0o644); err != nil {
		t.Fatal(err)
	}
	if list(false).Cached {
		t.Error("a broken cache file was used")
	}
}

func TestRemotePreviewKinds(t *testing.T) {
	bundle, _ := json.Marshal(Bundle{Schema: BundleSchema, Name: "Badge", Version: "2.0.0", Source: testSource})
	raw := "raw.githubusercontent.com/acme/kit/" + testSHA + "/"
	contents := func(file string) string { return "api.github.com/repos/acme/kit/contents/" + file + "?ref=" + testSHA }
	doc := "# Über </script> & \"x\"\n"
	asked := fakeGitHub(t, map[string][]answer{
		raw + "b/Badge.lyn-ui.json":  okAnswer(string(bundle)),
		raw + "b/Broken.lyn-ui.json": okAnswer("{"),
		raw + "docs/R%20%23.md":      okAnswer(doc),
		raw + "limited.md":           {{status: 429}},
		// The file server is down: the same file at the same commit from the API
		raw + "a%20b/C.lyng":     {{status: 500}},
		contents("a%20b/C.lyng"): okAnswer(`{"content":"` + base64.StdEncoding.EncodeToString([]byte(testSource))[:40] + `\n` + base64.StdEncoding.EncodeToString([]byte(testSource))[40:] + `"}`),
		raw + "down.lyng":        {{status: 500}},
		contents("down.lyng"):    okAnswer(`{"content":"%%%"}`),
	})
	get := func(file string) (*RemotePreview, error) {
		return PreviewRemote(context.Background(), file, "acme/kit", testSHA)
	}
	if p, err := get("b/Badge.lyn-ui.json"); err != nil || p.Kind != "bundle" || p.Source != testSource || p.Bundle["version"] != "2.0.0" || len(p.SHA256) != 64 {
		t.Errorf("bundle %+v %v", p, err)
	}
	if p, err := get("b/Broken.lyn-ui.json"); err != nil || p.Kind != "bundle" || p.Bundle != nil || p.Source != "{" {
		t.Errorf("broken bundle %+v %v", p, err)
	}
	if p, err := get("/docs/R #.md"); err != nil || p.Kind != "markdown" || p.Source != doc || p.File != "docs/R #.md" || p.Commit != testSHA {
		t.Errorf("markdown %+v %v", p, err)
	}
	if p, err := get("a b/C.lyng"); err != nil || p.Kind != "lyn" || p.Source != testSource {
		t.Errorf("from the API: %+v %v", p, err)
	}
	for file, want := range map[string]string{"limited.md": "HTTP 429: GitHub answers a limited", "down.lyng": "HTTP 500", "missing.lyng": "HTTP 404"} {
		if p, err := get(file); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s = %+v %v", file, p, err)
		}
	}
	if p, err := PreviewRemote(context.Background(), "a.lyng", "acme/kit", "gone"); err == nil || !strings.Contains(err.Error(), `no branch or commit "gone"`) {
		t.Errorf("unknown branch: %+v %v", p, err)
	}
	if len(asked()) == 0 {
		t.Error("nothing was asked")
	}
}

func readLockFile(t *testing.T, dir string) (map[string]map[string]any, string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, LockFile))
	if err != nil {
		t.Fatal(err)
	}
	var lock struct {
		LockfileVersion int
		Components      map[string]map[string]any
	}
	if err := json.Unmarshal(b, &lock); err != nil || lock.LockfileVersion != 1 {
		t.Fatalf("lock file %v: %s", err, b)
	}
	return lock.Components, string(b)
}

// The project's extension counts for what is installed, not the repository's.
func TestRemoteInstallWritesTheProjectsExtension(t *testing.T) {
	raw := "raw.githubusercontent.com/acme/kit/" + testSHA + "/"
	fakeGitHub(t, map[string][]answer{raw + "Badge.lyng": okAnswer(testSource), raw + "Chip.lgo": okAnswer(testSource), raw + "Chip.lgo.txt": okAnswer(testSource)})
	for config, ext := range map[string]string{`{}`: ".lyng", `{"extension":"lgo"}`: ".lgo", `{"extension":"php"}`: ".lyng"} {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "lyn.json"), []byte(config), 0o644); err != nil {
			t.Fatal(err)
		}
		dest := filepath.Join(root, "ui", "components")
		for file, name := range map[string]string{"Badge.lyng": "badge", "Chip.lgo": "chip"} {
			inst, err := InstallRemotePinned(context.Background(), file, dest, "acme/kit", "main", testSHA, false)
			if err != nil || inst.Path != filepath.Join(dest, name+ext) || !Installed(dest, name) {
				t.Errorf("%s with %s: %+v %v", file, config, inst, err)
			}
		}
		if _, err := InstallRemotePinned(context.Background(), "Chip.lgo.txt", dest, "acme/kit", "main", testSHA, true); err == nil {
			t.Error("a file that is no source was installed")
		}
	}
}

// An install writes the component and its lock entry; the entry says nothing about this machine.
func TestRemoteInstallAndLockFile(t *testing.T) {
	bundle, _ := json.Marshal(Bundle{Schema: BundleSchema, Name: "StatusBadge", Version: "2.0.0", Source: testSource})
	raw := "raw.githubusercontent.com/acme/kit/" + testSHA + "/"
	fakeGitHub(t, map[string][]answer{
		commitPath:            okAnswer(`{"sha":"` + testSHA + `"}`),
		badgePath:             okAnswer(testSource),
		raw + "x.lyn-ui.json": okAnswer(string(bundle)),
		raw + "Broken.lyng":   okAnswer("package x\n\nfunc ("),
		raw + "1bad.lyng":     okAnswer(testSource),
	})
	root := filepath.Join(t.TempDir(), "my shop")
	dest := filepath.Join(root, "ui", "components")
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "lyn.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	inst, err := InstallRemotePinned(ctx, "Badge.lyng", dest, "acme/kit", "main", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if inst.Path != filepath.Join(dest, "badge.lyng") || inst.Branch != "main" || inst.Commit != testSHA {
		t.Errorf("installed %+v", inst)
	}
	if b, _ := os.ReadFile(inst.Path); !strings.HasPrefix(string(b), "package components\n") {
		t.Errorf("package line: %.40s", b)
	}
	// Pinned to the commit that was looked at; the branch is still recorded
	inst, err = InstallRemotePinned(ctx, "x.lyn-ui.json", dest, "acme/kit", "main", testSHA, false)
	if err != nil || filepath.Base(inst.Path) != "status_badge.lyng" || inst.Branch != "main" {
		t.Fatalf("bundle %+v %v", inst, err)
	}
	lock, whole := readLockFile(t, root)
	e := lock["ui/components/badge.lyng"]
	if len(lock) != 2 || lock["ui/components/status_badge.lyng"] == nil || e["repo"] != "acme/kit" || e["commit"] != testSHA || e["branch"] != "main" ||
		e["file"] != "Badge.lyng" || len(e["sha256"].(string)) != 64 || len(e["sourceSha256"].(string)) != 64 || e["sha256"] == e["sourceSha256"] {
		t.Errorf("lock file %s", whole)
	}
	if strings.Contains(whole, root) || strings.Contains(whole, "my shop") {
		t.Errorf("the lock file has a path of this machine:\n%s", whole)
	}

	// Again: only with force, and the entry stays one
	if _, err := InstallRemotePinned(ctx, "Badge.lyng", dest, "acme/kit", "main", "", false); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("installed over a file: %v", err)
	}
	if _, err := InstallRemotePinned(ctx, "Badge.lyng", dest, "acme/kit", "main", "", true); err != nil {
		t.Error(err)
	}
	for file, want := range map[string]string{"Broken.lyng": "failed compilation", "1bad.lyng": "invalid component name", "Gone.lyng": "HTTP 404"} {
		if _, err := InstallRemotePinned(ctx, file, dest, "acme/kit", "main", "", false); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", file, err)
		}
	}
	for _, commit := range []string{"main", "abc", testSHA + "0", "../x"} {
		if _, err := InstallRemotePinned(ctx, "Badge.lyng", dest, "acme/kit", "main", commit, true); err == nil || !strings.Contains(err.Error(), "not a commit SHA") {
			t.Errorf("commit %q: %v", commit, err)
		}
	}
	if _, err := InstallRemotePinned(ctx, "Badge.lyng", dest, "acme/kit", "a b", testSHA, true); err == nil {
		t.Error("an invalid branch was recorded")
	}
	if lock, _ := readLockFile(t, root); len(lock) != 2 {
		t.Errorf("failed installs changed the lock file: %v", lock)
	}
}

// The content of a commit never changes: another hash for it means that the download was changed on the way.
func TestRemoteInstallRefusesAChangedDownload(t *testing.T) {
	fakeGitHub(t, map[string][]answer{badgePath: {{status: 200, body: testSource}, {status: 200, body: strings.Replace(testSource, "badge", "evil", 1)}}})
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	inst, err := InstallRemotePinned(context.Background(), "Badge.lyng", root, "acme/kit", "main", testSHA, true)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(inst.Path)
	if _, err := InstallRemotePinned(context.Background(), "Badge.lyng", root, "acme/kit", "main", testSHA, true); err == nil || !strings.Contains(err.Error(), "doesn't match the sha256") {
		t.Errorf("a changed download was installed: %v", err)
	}
	if after, _ := os.ReadFile(inst.Path); string(after) != string(before) {
		t.Error("the installed file was changed")
	}
}

// A lock file that can't be read or written is never replaced, and says so.
func TestRemoteInstallWithABrokenLockFile(t *testing.T) {
	fakeGitHub(t, map[string][]answer{badgePath: okAnswer(testSource)})
	for name, content := range map[string]string{"not JSON": "<<<<<<< HEAD\n", "other JSON": `{"components":null}`, "a list": `[1]`} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			for f, c := range map[string]string{"lyn.json": "{}", LockFile: content} {
				if err := os.WriteFile(filepath.Join(root, f), []byte(c), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			dest := filepath.Join(root, "ui")
			if _, err := InstallRemotePinned(context.Background(), "Badge.lyng", dest, "acme/kit", "main", testSHA, true); err == nil || !strings.Contains(err.Error(), "is not a Lyn UI lock file") {
				t.Errorf("error %v", err)
			}
			if b, _ := os.ReadFile(filepath.Join(root, LockFile)); string(b) != content {
				t.Errorf("the lock file was replaced: %s", b)
			}
			if _, err := os.Stat(filepath.Join(dest, "badge.lyng")); err == nil {
				t.Error("installed without a record of it")
			}
		})
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "lyn.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, LockFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallRemotePinned(context.Background(), "Badge.lyng", root, "acme/kit", "main", testSHA, true); err == nil {
		t.Error("a folder in the lock file's place was accepted")
	}
}

// Installs at the same moment (two tabs, a double click) all end up in the lock file.
func TestRemoteInstallsAtOnce(t *testing.T) {
	answers := map[string][]answer{}
	const n = 8
	for i := range n {
		answers[fmt.Sprintf("raw.githubusercontent.com/acme/kit/%s/C%d.lyng", testSHA, i)] = okAnswer(strings.ReplaceAll(testSource, "Badge", fmt.Sprintf("C%d", i)))
	}
	fakeGitHub(t, answers)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "lyn.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make([]error, 2*n)
	for i := range 2 * n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = InstallRemotePinned(context.Background(), fmt.Sprintf("C%d.lyng", i%n), filepath.Join(root, "ui"), "acme/kit", "main", testSHA, false)
		}()
	}
	wg.Wait()
	failed := 0
	for _, err := range errs {
		if err != nil {
			failed++
			if !strings.Contains(err.Error(), "already exists") {
				t.Error(err)
			}
		}
	}
	if lock, _ := readLockFile(t, root); len(lock) != n || failed != n {
		t.Errorf("%d of %d components in the lock file, %d refused", len(lock), n, failed)
	}
}

func TestProjectRoot(t *testing.T) {
	root := t.TempDir()
	deep := filepath.Join(root, "a", "b", "c")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := projectRoot(deep); got != deep {
		t.Errorf("without a project: %s", got)
	}
	if err := os.Mkdir(filepath.Join(root, "a", "lyn.json"), 0o755); err != nil { // a folder of that name is no project
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := projectRoot(deep); got != root {
		t.Errorf("project folder %s", got)
	}
}
