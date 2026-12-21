package compiler

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// The graph Lyn Studio draws: props, what renders what (with the props passed), pages, layouts and contexts.
func TestComponentGraph(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, content string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module pg\n\ngo 1.24\n")
	write("lyn.json", `{"sources": {"ui": ""}, "cache": ".lyn-cache"}`)
	write("ui/components/card.lyng", `package components

import "github.com/lynjsx/lyn-go/lyn"

//lyn:optional count
func Card(title string, count int, onPick lyn.Handler, children lyn.Node) lyn.Node {
	return <div><h2>{title}</h2>{children}</div>
}

func Unused() lyn.Node { return <p>x</p> }
`)
	write("ui/pages/layout.lyng", `package pages

import . "github.com/lynjsx/lyn-go/lyn"

func Layout(children Node) Node {
	cart := Context("cart", []int{})
	return <main><span>{len(cart)}</span>{children}</main>
}
`)
	write("ui/pages/index.lyng", `package pages

import (
	"github.com/lynjsx/lyn-go/lyn"
	"pg/ui/components"
)

func Index() lyn.Node {
	cart := lyn.Context("cart", []int{})
	return (
		<section>
			<components.Card title="Cart" count={len(cart)}>
				<button onClick={func() { cart = append(cart, 1) }}>Add</button>
			</components.Card>
			{lyn.Map([]string{"a", "b"}, func(i string) lyn.Node { return <Card title={i} /> })}
		</section>
	)
}
`)
	write("main.go", `package main

import (
	"context"

	"github.com/lynjsx/lyn-go/lyn"
)

func main() {
	lyn.DefineContext("cart", func(ctx context.Context) any { return []int{7} })
}
`)

	res, err := CompileProject(dir, false)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	g := res.Graph()
	if len(g.Problems) != 0 {
		t.Fatalf("problems: %+v", g.Problems)
	}
	byID := map[string]GraphComponent{}
	var ids []string
	for _, c := range g.Components {
		byID[c.ID] = c
		ids = append(ids, c.ID)
	}
	// sorted by file, then line
	want := []string{"pg/ui/components.Card", "pg/ui/components.Unused", "pg/ui/pages.Index", "pg/ui/pages.Layout"}
	if !reflect.DeepEqual(ids, want) {
		t.Fatalf("components = %v, want %v", ids, want)
	}

	card := byID["pg/ui/components.Card"]
	if card.Kind != "component" || card.File != "ui/components/card.lyng" || card.Line != 6 || card.Route != nil || len(card.Layouts) != 0 {
		t.Fatalf("card = %+v", card)
	}
	wantProps := []GraphProp{
		{Name: "title", Type: "string", Required: true},
		{Name: "count", Type: "int", Required: false},
		{Name: "onPick", Type: "lyn.Handler", Required: false},
		{Name: "children", Type: "lyn.Node", Required: false},
	}
	if !reflect.DeepEqual(card.Props, wantProps) {
		t.Fatalf("card props = %+v", card.Props)
	}

	index := byID["pg/ui/pages.Index"]
	if index.Kind != "page" || index.Route == nil || *index.Route != "/" || !reflect.DeepEqual(index.Layouts, []string{"pg/ui/pages.Layout"}) {
		t.Fatalf("index = %+v", index)
	}
	cardID := "pg/ui/components.Card"
	wantRenders := []GraphRender{
		{Component: &cardID, Tag: "components.Card", Props: []string{"title", "count", "children"}, Line: 12},
		{Component: &cardID, Tag: "Card", Props: []string{"title"}, Line: 15}, // inside {...}, a plain tag of another package
	}
	if !reflect.DeepEqual(index.Renders, wantRenders) {
		t.Fatalf("index renders = %+v", index.Renders)
	}
	if !reflect.DeepEqual(index.Contexts, []GraphContextUse{{ID: "client:cart", Key: "cart", Kind: "client", Access: "write", Variable: "cart"}}) {
		t.Fatalf("index contexts = %+v (a handler assigns to it)", index.Contexts)
	}
	layout := byID["pg/ui/pages.Layout"]
	if layout.Kind != "layout" || layout.Line != 5 || len(layout.Contexts) != 1 || layout.Contexts[0].Access != "read" {
		t.Fatalf("layout = %+v (dot import of lyn)", layout)
	}
	if !reflect.DeepEqual(layout.Props, []GraphProp{{Name: "children", Type: "Node", Required: false}}) {
		t.Fatalf("layout props = %+v", layout.Props)
	}

	if len(g.Contexts) != 1 {
		t.Fatalf("contexts = %+v", g.Contexts)
	}
	cart := g.Contexts[0]
	if cart.ID != "client:cart" || cart.Default == nil || *cart.Default != "[]int{}" {
		t.Fatalf("cart = %+v", cart)
	}
	if !reflect.DeepEqual(cart.Readers, []string{"pg/ui/pages.Index", "pg/ui/pages.Layout"}) {
		t.Fatalf("cart readers = %v", cart.Readers)
	}
	if !reflect.DeepEqual(cart.Writers, []string{"pg/ui/pages.Index", "main.go"}) {
		t.Fatalf("cart writers = %v (the handler, and lyn.DefineContext in main.go)", cart.Writers)
	}

	// A broken file is reported and the rest is still drawn
	write("ui/components/broken.lyng", "package components\n\nimport \"github.com/lynjsx/lyn-go/lyn\"\n\nfunc Broken() lyn.Node { return <div> }\n")
	res, _ = CompileProject(dir, false)
	g = res.Graph()
	if len(g.Problems) != 1 || g.Problems[0].File != "ui/components/broken.lyng" || g.Problems[0].Line == 0 || g.Problems[0].Message == "" {
		t.Fatalf("problems = %+v", g.Problems)
	}
	if len(g.Components) != 4 {
		t.Fatalf("components with a broken file = %d", len(g.Components))
	}
}
