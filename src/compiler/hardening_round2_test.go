package compiler

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// r2Errors compiles src as ui/<path> of a project and returns its errors.
func r2Errors(t *testing.T, path, src string) []string {
	t.Helper()
	dir := t.TempDir()
	write := func(name, content string) {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module shop\n\ngo 1.24\n")
	write("lyn.json", `{"sources":{"ui":""}}`)
	write("ui/"+path, src)
	res, err := CompileProject(dir, false)
	if err != nil && res == nil {
		return []string{err.Error()}
	}
	var out []string
	for _, e := range res.Errors {
		out = append(out, e.Error())
	}
	return out
}

// H-13: a guard the compiler doesn't understand, or can't apply where it stands, must stop the build.
// Every one of these used to compile into a page or endpoint without the protection its author wrote.
func TestH13GuardsThatWouldBeIgnoredAreErrors(t *testing.T) {
	const page = "package pages\n\nimport \"github.com/lynjsx/lyn-go/lyn\"\n\n"
	for _, tc := range []struct{ name, path, src, want string }{
		{"misspelled directive", "pages/admin.lyng", page + "//lyn:atuh admin\nfunc Admin() lyn.Node {\n\treturn <p>secret</p>\n}\n", "atuh"},
		{"wrong case", "pages/admin.lyng", page + "//Lyn:auth admin\nfunc Admin() lyn.Node {\n\treturn <p>secret</p>\n}\n", "lower case"},
		{"blank line before the function", "pages/admin.lyng", page + "//lyn:auth admin\n\nfunc Admin() lyn.Node {\n\treturn <p>secret</p>\n}\n", "directly above"},
		{"inside the function", "pages/admin.lyng", page + "func Admin() lyn.Node {\n\t//lyn:auth admin\n\treturn <p>secret</p>\n}\n", "directly above"},
		{"on a layout", "pages/layout.lyng", page + "//lyn:auth admin\nfunc Layout(children lyn.Node) lyn.Node {\n\treturn <main>{children}</main>\n}\n\nfunc Index() lyn.Node {\n\treturn <p>secret</p>\n}\n", "Layout"},
		{"on a component that is no page", "panel.lyng", "package ui\n\nimport \"github.com/lynjsx/lyn-go/lyn\"\n\n//lyn:auth admin\nfunc Panel() lyn.Node {\n\treturn <p>secret</p>\n}\n", "Panel"},
		{"permission without a key", "pages/admin.lyng", page + "//lyn:permission label=\"See it\"\nfunc Admin() lyn.Node {\n\treturn <p>secret</p>\n}\n", "key"},
		{"second permission on one line", "pages/admin.lyng", page + "//lyn:permission a.view b.view\nfunc Admin() lyn.Node {\n\treturn <p>secret</p>\n}\n", "b.view"},
		{"second ability", "pages/admin.lyng", page + "//lyn:auth staff admin\nfunc Admin() lyn.Node {\n\treturn <p>secret</p>\n}\n", "admin"},
		{"unreadable rate limit", "pages/admin.lyng", page + "//lyn:ratelimit 5/min\nfunc Admin() lyn.Node {\n\treturn <p>secret</p>\n}\n", "5/min"},
		{"unreadable window", "pages/admin.lyng", page + "//lyn:ratelimit 5 1day\nfunc Admin() lyn.Node {\n\treturn <p>secret</p>\n}\n", "1day"},
		{"middleware without a name", "pages/admin.lyng", page + "//lyn:middleware\nfunc Admin() lyn.Node {\n\treturn <p>secret</p>\n}\n", "middleware"},
		{"method after the path", "api.lyng", "package ui\n\n//lyn:route /api/wipe POST\nfunc Wipe() error {\n\treturn nil\n}\n", "POST"},
		{"misspelled admin ability", "api.lyng", "package ui\n\n//lyn:admin group=Danger abilty=superuser\nfunc Wipe() error {\n\treturn nil\n}\n", "abilty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			errs := strings.Join(r2Errors(t, tc.path, tc.src), "\n")
			if !strings.Contains(errs, tc.want) {
				t.Fatalf("expected an error mentioning %q, got %q", tc.want, errs)
			}
		})
	}
}

// The directives as documented, and comments that only talk about them, still compile.
func TestDocumentedDirectivesCompile(t *testing.T) {
	src := `package pages

import "github.com/lynjsx/lyn-go/lyn"

// Guards: see lyn:auth in the docs.

// Admin shows the totals.
//
//lyn:auth manager redirect=/login
//lyn:ratelimit 5 10m key=totals
//lyn:middleware log, audit
//lyn:permission reports.view label="View reports" group=Reports fallback="<p>No</p>" enforce=true
func Admin() lyn.Node {
	// lyn: the framework
	return <p>ok</p>
}

//lyn:route POST /api/a
//lyn:auth
//lyn:admin group=Users type=form title="Add a user" order=10 ability=users.edit
func Add(name string) (string, error) {
	return name, nil
}
`
	if errs := r2Errors(t, "pages/admin.lyng", src); len(errs) > 0 {
		t.Fatalf("unexpected errors: %q", errs)
	}
}

// H-13: with key= first, the maximum was taken for the window and the limit became 60.
func TestH13RateLimitKeyMayComeFirst(t *testing.T) {
	u, err := ParseUnit("a.lyng", "shop/ui", "package ui\n\n//lyn:route POST /login\n//lyn:ratelimit key=login 5 600\nfunc Login() error {\n\treturn nil\n}\n")
	if err != nil {
		t.Fatal(err)
	}
	if rl := u.Functions[0].Directives.RateLimit; rl == nil || rl.Max != 5 || rl.DecaySeconds != 600 || rl.Key != "login" {
		t.Fatalf("rate limit = %+v, want 5 per 600 s", rl)
	}
}
