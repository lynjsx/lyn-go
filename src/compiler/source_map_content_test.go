package compiler

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

// The source map of a page in development has the lines that run in the browser, and no server code.
func TestSourceMapHasNoServerCode(t *testing.T) {
	src := `package pages

import "github.com/lynjsx/lyn-go/lyn"

const apiToken = "token-in-a-const"

func SaveName(name string) string {
	return store("server-function", name)
}

func Index() lyn.Node {
	rows := loadRows("body-query")
	count := lyn.State(0)
	label := "low"
	if count > 2 {
		label = "high"
	}
	add := func() {
		count = count + 1
	}
	return (
		<section>
			<p>{len(rows)} {label}</p>
			<button onClick={add}>{count}</button>
		</section>
	)
}
`
	cf, err := CompileSingleFile("ui/pages/index.lyng", "app/ui/pages", src)
	if err != nil || len(cf.Errors) > 0 {
		t.Fatal(err, cf)
	}
	_, after, ok := strings.Cut(cf.DebugJS["app/ui/pages.Index"], "base64,")
	if !ok {
		t.Fatal("no source map")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(after))
	if err != nil {
		t.Fatal(err)
	}
	var m struct{ SourcesContent []string }
	if err := json.Unmarshal(raw, &m); err != nil || len(m.SourcesContent) != 1 {
		t.Fatalf("source map: %v %+v", err, m)
	}
	content := m.SourcesContent[0]
	for _, secret := range []string{"token-in-a-const", "server-function", "body-query", "func SaveName"} {
		if strings.Contains(content, secret) {
			t.Errorf("the source map has server code: %q", secret)
		}
	}
	want, got := strings.Split(src, "\n"), strings.Split(content, "\n")
	if len(want) != len(got) {
		t.Fatalf("%d lines instead of %d", len(got), len(want))
	}
	for i, line := range want {
		if strings.Contains(line, "count = count + 1") || strings.Contains(line, "if count > 2") || strings.Contains(line, `label = "high"`) {
			if got[i] != line {
				t.Errorf("line %d is %q, want %q", i+1, got[i], line)
			}
		}
	}
}
