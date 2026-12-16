package lyn_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
)

type stubPermEval struct {
	perms []string
}

func (s stubPermEval) IsAllowed(_ context.Context, key string) bool {
	return lyn.MatchPermissionList(s.perms, key)
}

func (s stubPermEval) EffectivePermissions(_ context.Context) []string {
	return s.perms
}

func (s stubPermEval) IsActive() bool {
	return true
}

func TestRenderPageHydratesLynPermissionsMeta(t *testing.T) {
	lyn.SetPermissionEvaluator(stubPermEval{perms: []string{"catalog.*", "orders.view"}})
	defer lyn.SetPermissionEvaluator(nil)

	app := lyn.NewApp()
	app.Routes = lyn.NewRouteTable()
	app.Routes.RegisterPage(lyn.PageRoute{
		Pattern: "/perm-demo",
		Render: func(rc *lyn.RenderContext, _ map[string]string) lyn.Node {
			if rc.IsAllowed("catalog.manage") {
				return lyn.Element("div", nil, lyn.Text("Allowed"))
			}
			return lyn.Element("div", nil, lyn.Text("Denied"))
		},
	})

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/perm-demo", nil)
	app.ServeHTTP(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "Allowed") {
		t.Fatalf("expected Allowed content in SSR HTML, got:\n%s", body)
	}
	if !strings.Contains(body, `<meta name="lyn-permissions"`) || !strings.Contains(body, `catalog.*`) {
		t.Fatalf("expected <meta name=\"lyn-permissions\"> hydration tag in rendered HTML, got:\n%s", body)
	}
}
