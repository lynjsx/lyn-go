package scaffold

import (
	"strings"
	"testing"
)

func TestParseCrudFields(t *testing.T) {
	fields, err := ParseCrudFields("title, price:number:nullable ,status:enum(open|in progress),done:bool")
	if err != nil || len(fields) != 4 {
		t.Fatalf("%v %v", fields, err)
	}
	if f := fields[0]; f.Type != "string" || !f.Required {
		t.Errorf("a name alone is a required string: %+v", f)
	}
	if f := fields[1]; f.Type != "float" || f.Required {
		t.Errorf("%+v", f)
	}
	if f := fields[2]; f.Type != "enum" || len(f.Options) != 2 || f.Options[1] != "in progress" {
		t.Errorf("%+v", f)
	}
	for spec, want := range map[string]string{
		"Title:string":              "must be lowercase",
		"a`+evil()+`:string":        "must be lowercase",
		"a:string:nullable:x":       "too many parts",
		"a:strng":                   "unknown type",
		"a:string:optional":         "only nullable",
		"id:integer":                "set by Lyn",
		"created_at:datetime":       "set by Lyn",
		"a:enum":                    "needs its options",
		"a:enum()":                  "enum options are",
		"a:enum(x|\"}<script>)":     "enum options are",
		"a:string,a:text":           "listed twice",
		"due_on:date,title,due_on":  "listed twice",
		"a:enum(one`|two)":          "enum options are",
		"a:enum(one{lyn.Str(1)}|b)": "enum options are",
	} {
		if _, err := ParseCrudFields(spec); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", spec, err, want)
		}
	}
}

func TestTableName(t *testing.T) {
	for model, want := range map[string]string{
		"Task": "tasks", "BlogPost": "blog_posts", "Category": "categories", "Day": "days", "Box": "boxes", "Branch": "branches", "Address": "addresses",
	} {
		if got := TableName(model); got != want {
			t.Errorf("%s: %s, want %s", model, got, want)
		}
	}
}
