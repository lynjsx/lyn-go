package dev

import (
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Every code sample that Studio and the Admin Console show is compiled: the blocks of the Docs tab, the samples in
// the schema's `text`, and the names that inline code mentions.

type docSample struct{ from, code string }

func adminDocSamples(t *testing.T) (blocks []docSample, inline []docSample) {
	t.Helper()
	var docs struct {
		Sections []struct{ ID, HTML string }
	}
	if err := json.Unmarshal(adminDocsJSON, &docs); err != nil {
		t.Fatal(err)
	}
	pre := regexp.MustCompile(`(?s)<pre[^>]*>(.*?)</pre>`)
	code := regexp.MustCompile(`(?s)<code[^>]*>(.*?)</code>`)
	tags := regexp.MustCompile(`<[^>]+>`)
	text := func(s string) string { return html.UnescapeString(tags.ReplaceAllString(s, "")) }
	for _, s := range docs.Sections {
		for i, m := range pre.FindAllStringSubmatch(s.HTML, -1) {
			blocks = append(blocks, docSample{fmt.Sprintf("%s #%d", s.ID, i+1), text(m[1])})
		}
		for _, m := range code.FindAllStringSubmatch(pre.ReplaceAllString(s.HTML, ""), -1) {
			inline = append(inline, docSample{s.ID, text(m[1])})
		}
	}
	return blocks, inline
}

// sampleImports are the packages the samples may use without showing the import.
var sampleImports = map[string]string{
	"context": "context", "http": "net/http", "strings": "strings",
	"lyn": "github.com/lynjsx/lyn-go/lyn", "dev": "github.com/lynjsx/lyn-go/src/dev", "auth": "github.com/lynjsx/lyn-go/src/auth",
	"db": "github.com/lynjsx/lyn-go/src/db", "validate": "github.com/lynjsx/lyn-go/src/validate", "cache": "github.com/lynjsx/lyn-go/src/cache",
	"live": "github.com/lynjsx/lyn-go/src/live", "schedule": "github.com/lynjsx/lyn-go/src/schedule", "mail": "github.com/lynjsx/lyn-go/src/mail",
	"workflow": "github.com/lynjsx/lyn-go/src/workflow", "trace": "github.com/lynjsx/lyn-go/src/trace",
	"config": "github.com/lynjsx/lyn-go/src/config", "queue": "github.com/lynjsx/lyn-go/src/queue", "service": "github.com/lynjsx/lyn-go/src/service",
}

// withImports puts a package clause and the imports in front of code that uses them.
func withImports(pkg, code string) string {
	var paths []string
	for name, path := range sampleImports {
		if regexp.MustCompile(`(^|[^\w."/])` + name + `\.[A-Z]`).MatchString(code) {
			paths = append(paths, "\t\""+path+"\"\n")
		}
	}
	slices.Sort(paths)
	out := "package " + pkg + "\n\n"
	if len(paths) > 0 {
		out += "import (\n" + strings.Join(paths, "") + ")\n\n"
	}
	return out + code
}

func TestDocSamplesCompile(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a Go program")
	}
	dir := t.TempDir()
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module samples\n\ngo 1.24\n\nrequire github.com/lynjsx/lyn-go v0.0.0\n\nreplace github.com/lynjsx/lyn-go => "+repo+"\n")
	write("lyn.json", `{"sources": {"ui": ""}, "pages": "ui/pages"}`)
	write("main.go", "package main\n\nfunc main() {}\n")
	// What the samples take from the reader's own app
	const own = `
var accounts readersAccounts

type readersAccounts struct{}

func (readersAccounts) VerifyAdmin(context.Context, string, string) (*auth.User, bool) { return nil, false }
`
	blocks, inline := adminDocSamples(t)
	if len(blocks) < 15 {
		t.Fatalf("only %d code blocks found in the docs", len(blocks))
	}
	text := adminText()
	name := `Ops "x" & Co` // a group's name comes from the app: the page fills the snippet in like this
	const inBoot = "ctx := context.Background()\n"
	quoted := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	blocks = append(blocks,
		docSample{"text.emptyCode", text["emptyCode"]},
		docSample{"text.groupSnippet", strings.NewReplacer("{name}", name, "{nameJson}", quoted(name), "{iconJson}", `"users"`, "{order}", "3",
			"{descriptionJson}", quoted("What it's for"), "{nextOrder}", "20", "{slug}", "ops-x-co", "{slugIdent}", "ops_x_co").Replace(text["groupSnippet"])},
		docSample{"studioText.servicesEmpty", between(t, studioText()["servicesEmpty"], "<code>", "</code>")},
		docSample{"studioText.liveEmpty", between(t, studioText()["liveEmpty"], "<code>", "</code>")},
		docSample{"studioText.liveEventsEmpty", inBoot + "_, _ = " + between(t, studioText()["liveEventsEmpty"], "<code>", "</code>")},
		docSample{"studioText.schedulesEmpty", "cleanUp := func(context.Context) error { return nil }\n" + between(t, studioText()["schedulesEmpty"], "<code>", "</code>")},
		docSample{"studioText.schedulesNote", inBoot + between(t, studioText()["schedulesNote"], "server itself after <code>", "</code>")},
		docSample{"studioText.mailEmpty", inBoot + "_ = " + strings.Replace(between(t, studioText()["mailEmpty"], "<code>", "</code>"), "AddTo(...)", `AddTo("ann@example.com")`, 1)},
		docSample{"studioText.workflowsEmpty", inBoot + "input := 1\n_, _ = " + between(t, studioText()["workflowsEmpty"], "<code>", "</code>")},
		docSample{"studioText.tracesEmpty", strings.ReplaceAll(between(t, studioText()["tracesEmpty"], "Turn tracing on with <code>", "</code>."), "</code> and <code>", "\n")},
		docSample{"studioText.dbNotConnected", "_, _ = " + between(t, studioText()["dbNotConnected"], "<code>", "</code>")},
	)
	for i, mw := range builtinMiddlewares() {
		usage := mw["usage"].(string)
		if directive, _, _ := strings.Cut(usage, "  or  "); strings.HasPrefix(usage, "//") {
			usage = directive + "\n//lyn:route GET /mw\nfunc Mw() map[string]any { return nil }"
		}
		blocks = append(blocks, docSample{fmt.Sprintf("builtin middleware %d", i+1), usage})
	}

	for i, s := range blocks {
		id := fmt.Sprintf("s%02d", i+1)
		code := strings.ReplaceAll(s.code, "{ ... }", `{ panic("your code") }`)
		statements := ""
		switch {
		case strings.HasPrefix(code, "package app"):
			write("app/"+id+"/boot.go", code)
			continue
		case strings.HasPrefix(code, "package "):
			write("ui/"+id+"/sample.lyng", regexp.MustCompile(`^package \w+`).ReplaceAllString(uniqueRoutes(code, id), "package "+id))
			continue
		case strings.HasPrefix(code, "return "):
			write("app/"+id+"/sample.go", withImports(id, "func sample() any {\n"+code+"\n}\n"))
			continue
		case strings.Contains(code, "<div permission="): // markup on its own
			code = "type task struct{ ID int }\n\nfunc DeleteTask(id int) {}\n\n//lyn:permission analytics.view\nfunc SprintAnalyticsCard(projectID int) lyn.Node {\n\treturn (<p>{projectID}</p>)\n}\n\n" +
				"func Sample(task task, projectID int) lyn.Node {\n\treturn (\n\t\t<>\n" + regexp.MustCompile(`(?m)^//.*$`).ReplaceAllString(code, "") + "\n\t\t</>\n\t)\n}\n"
		case strings.Contains(code, "func TaskHeader("):
			code = "type Task struct{ Title string }\n\nfunc OpenCreate() {}\n\nfunc OpenColumns() {}\n\n" + code
		default:
			// Statements for app/boot.go, functions for a .lyng file, or both
			var fns []string
			depth, inFn := 0, false
			var pending []string
			for _, line := range strings.Split(code, "\n") {
				if depth == 0 && strings.HasPrefix(line, "//") {
					pending = append(pending, line)
					continue
				}
				if depth == 0 {
					inFn = strings.HasPrefix(line, "func ")
				}
				if inFn {
					fns = append(append(fns, pending...), line)
				} else {
					statements += strings.Join(append(pending, line), "\n") + "\n"
				}
				pending = nil
				depth += strings.Count(line, "{") + strings.Count(line, "(") - strings.Count(line, "}") - strings.Count(line, ")")
			}
			statements += strings.Join(pending, "\n")
			code = strings.Join(fns, "\n")
		}
		if strings.TrimSpace(statements) != "" {
			body := "func boot(app *lyn.App) {\n" + statements + "\n}\n"
			if strings.Contains(body, "accounts.") {
				body += own
			}
			write("app/"+id+"/sample.go", withImports(id, body))
		}
		if strings.TrimSpace(code) != "" {
			write("ui/"+id+"/sample.lyng", withImports(id, uniqueRoutes(code, id)+"\n"))
		}
		if strings.TrimSpace(statements) == "" && strings.TrimSpace(code) == "" {
			t.Errorf("%s has no code in it: %s", s.from, s.code)
		}
	}

	res, err := safeCompileProject(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	where := func(file string) string {
		m := regexp.MustCompile(`s(\d\d)[/\\]`).FindStringSubmatch(file)
		var n int
		if m != nil {
			_, _ = fmt.Sscan(strings.TrimPrefix(m[1], "0"), &n)
		}
		if n == 0 || n > len(blocks) {
			return file
		}
		return blocks[n-1].from + "\n" + blocks[n-1].code
	}
	for _, e := range res.Errors {
		t.Errorf("%v\nin the sample %s", e, where(e.File))
	}
	if t.Failed() {
		return
	}
	cmd := exec.Command("go", "vet", "-overlay="+res.OverlayPath, "./...")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("a sample doesn't compile: %v\n%s", err, out)
		for _, m := range regexp.MustCompile(`(?m)^\S*s\d\d[/\\]\S+`).FindAllString(string(out), 3) {
			t.Errorf("that is the sample %s", where(m))
		}
	}

	// Names in inline code, in the texts and in the samples' comments exist
	inline = append(inline, blocks...)
	for k, v := range text {
		inline = append(inline, docSample{"text." + k, v})
	}
	for k, v := range studioText() {
		inline = append(inline, docSample{"studioText." + k, v})
	}
	declared := map[string]map[string]bool{}
	for _, s := range inline {
		for _, m := range regexp.MustCompile(`(?:^|[^\w."/])(lyn|dev|db|auth|validate|cache|config|queue|service|live|schedule|mail|workflow|trace)\.([A-Z]\w*)`).FindAllStringSubmatch(s.code, -1) {
			pkg, id := m[1], m[2]
			if pkg == "mail" && strings.Contains(s.code, `"net/mail"`) {
				continue
			}
			if declared[pkg] == nil {
				declared[pkg] = exportedNames(t, filepath.Join(repo, strings.TrimPrefix(sampleImports[pkg], "github.com/lynjsx/lyn-go/")))
			}
			if !declared[pkg][id] {
				t.Errorf("%s: %q: package %s has no %s", s.from, s.code, pkg, id)
			}
		}
	}
	if len(declared) < 5 {
		t.Errorf("only looked at the packages %v", declared)
	}
}

func between(t *testing.T, s, from, to string) string {
	t.Helper()
	_, rest, ok := strings.Cut(s, from)
	out, _, ok2 := strings.Cut(rest, to)
	if !ok || !ok2 {
		t.Fatalf("no %s...%s in %s", from, to, s)
	}
	return html.UnescapeString(out)
}

// uniqueRoutes gives each sample paths of its own: several show the same one.
func uniqueRoutes(code, id string) string {
	return regexp.MustCompile(`(//lyn:route \w+ )/`).ReplaceAllString(code, "$1/"+id+"/")
}

func exportedNames(t *testing.T, dir string) map[string]bool {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
	names := map[string]bool{}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for name := range f.Scope.Objects {
			names[name] = true
		}
	}
	return names
}

// What the texts tell the reader is where things are in the standard layout, and what the page does.
func TestDocTextsNameTheStandardLayout(t *testing.T) {
	all := string(adminDocsJSON)
	for _, texts := range []map[string]string{studioText(), adminText()} {
		for _, s := range texts {
			all += "\n" + s
		}
	}
	for _, old := range []string{"main.go", "app/bootstrap", "bootstrap.go", "ui/Pages", "ui/Components", "Lyn-Go", "8 rows"} {
		if strings.Contains(all, old) {
			t.Errorf("the texts still say %s", old)
		}
	}
	for _, now := range []string{"app/boot.go", "/api/admin/", `\"<name> Admin\"`, "first 5 rows", "LYN_ADMIN_HOSTS"} {
		if !strings.Contains(html.UnescapeString(all), now) {
			t.Errorf("the texts don't say %s", now)
		}
	}
	// The page previews as many rows of a CSV file as the docs say
	if !strings.Contains(adminPageFile, "prev.objects.slice(0, 5)") {
		t.Error("admin.html's CSV preview no longer shows 5 rows: correct the docs")
	}
}
