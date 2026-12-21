package compiler

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A component of another package of the project is written <Badge />, as in its own package: the compiler finds the
// package and imports it.
func bareTagProject(t *testing.T, files map[string]string) *ProjectResult {
	t.Helper()
	tmp := t.TempDir()
	files["go.mod"] = "module demoapp\n\ngo 1.24\n"
	for rel, content := range files {
		p := filepath.Join(tmp, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	res, err := CompileProject(tmp, false)
	if res == nil {
		t.Fatalf("CompileProject: %v", err)
	}
	return res
}

func compiledGo(t *testing.T, res *ProjectResult, file string) string {
	t.Helper()
	for _, cf := range res.Compiled {
		if strings.HasSuffix(filepath.ToSlash(cf.SourceFile), file) {
			return cf.GoCode
		}
	}
	t.Fatalf("%s wasn't compiled", file)
	return ""
}

const bareTagComponents = `package components

import "github.com/lynjsx/lyn-go/lyn"

func Badge(label string, count int) lyn.Node {
	return <span class="badge">{label}: {count}</span>
}

func Panel(title string, children lyn.Node) lyn.Node {
	return <section><h2>{title}</h2>{children}</section>
}

func Icon(name string) lyn.Node {
	return <i>{name}</i>
}
`

func TestBareTagOfAnotherPackage(t *testing.T) {
	res := bareTagProject(t, map[string]string{
		"ui/components/components.lyng": bareTagComponents,
		// no import of the components package at all
		"ui/pages/index.lyng": `package pages

import "github.com/lynjsx/lyn-go/lyn"

func Index() lyn.Node {
	count := lyn.State(0)
	return (
		<main>
			<Badge label="Count" count={count} />
			<Panel title="Hello"><p>inside</p></Panel>
			<button onClick={() => count++}>+</button>
		</main>
	)
}
`,
		// imports it under a name of its own, and uses both forms
		"ui/pages/about.lyng": `package pages

import (
	"github.com/lynjsx/lyn-go/lyn"

	ui "demoapp/ui/components"
)

func About() lyn.Node {
	return <div><Badge label="a" count={1} /><ui.Badge label="b" count={2} /></div>
}
`,
	})
	if len(res.Errors) > 0 {
		t.Fatalf("errors: %v", res.Errors[0])
	}

	index := compiledGo(t, res, "ui/pages/index.lyng")
	for _, want := range []string{
		`lyntag0_components "demoapp/ui/components"`,
		`lyntag0_components.Badge__lyn(__lyn.Child("demoapp/ui/components.Badge")`,
		`lyntag0_components.Panel__lyn(__lyn.Child("demoapp/ui/components.Panel")`,
	} {
		if !strings.Contains(index, want) {
			t.Errorf("index: no %s in\n%s", want, index)
		}
	}

	about := compiledGo(t, res, "ui/pages/about.lyng")
	if strings.Contains(about, "lyntag") {
		t.Errorf("about imports the package already, but got another import:\n%s", about)
	}
	if n := strings.Count(about, `ui.Badge__lyn(__lyn.Child("demoapp/ui/components.Badge")`); n != 2 {
		t.Errorf("about: <Badge> and <ui.Badge> should both call ui.Badge__lyn, got %d:\n%s", n, about)
	}
}

func TestBareTagPrefersItsOwnPackage(t *testing.T) {
	res := bareTagProject(t, map[string]string{
		"ui/components/components.lyng": bareTagComponents,
		// a second package with the same names must not make the page's own ones ambiguous
		"ui/widgets/widgets.lyng": `package widgets

import "github.com/lynjsx/lyn-go/lyn"

func Badge(label string) lyn.Node {
	return <i>{label}</i>
}

func Icon(name string) lyn.Node {
	return <i>{name}</i>
}
`,
		// a function of the page's own package, in a plain .go file, has the name of a component elsewhere
		"ui/pages/icon.go": `package pages

import "github.com/lynjsx/lyn-go/lyn"

func Icon(name string) lyn.Node { return lyn.Text(name) }
`,
		"ui/pages/index.lyng": `package pages

import "github.com/lynjsx/lyn-go/lyn"

func Badge(label string, count int) lyn.Node {
	return <b>{label}</b>
}

func Index() lyn.Node {
	return <main><Badge label="mine" count={1} /><Icon name="star" /></main>
}
`,
	})
	if len(res.Errors) > 0 {
		t.Fatalf("errors: %v", res.Errors[0])
	}
	index := compiledGo(t, res, "ui/pages/index.lyng")
	if strings.Contains(index, "demoapp/ui/components") || strings.Contains(index, "demoapp/ui/widgets") {
		t.Errorf("the page's own Badge and Icon should be used:\n%s", index)
	}
	if !strings.Contains(index, `Badge__lyn(__lyn.Child("demoapp/ui/pages.Badge")`) || !strings.Contains(index, `Icon("star")`) {
		t.Errorf("index:\n%s", index)
	}
}

func TestBareTagInSeveralPackagesAsksWhichOne(t *testing.T) {
	res := bareTagProject(t, map[string]string{
		"ui/components/components.lyng": bareTagComponents,
		"ui/widgets/widgets.lyng": `package widgets

import "github.com/lynjsx/lyn-go/lyn"

func Badge(label string, count int) lyn.Node {
	return <em>{label}</em>
}
`,
		"ui/pages/index.lyng": `package pages

import "github.com/lynjsx/lyn-go/lyn"

func Index() lyn.Node {
	return <main><Badge label="x" count={1} /></main>
}
`,
	})
	var msg string
	for _, e := range res.Errors {
		msg += e.Message + " " + e.Suggestion + "\n"
	}
	for _, want := range []string{
		"<Badge> is a component in 2 packages: demoapp/ui/components, demoapp/ui/widgets",
		"Say which one: <components.Badge> or <widgets.Badge>.",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("want %q in the errors, got:\n%s", want, msg)
		}
	}
}
