package dev

import (
	"net/http"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
)

// jsonForInlineScript encodes v as script-safe JSON (see scriptJSON).
func jsonForInlineScript(v any) string { return scriptJSON(v) }

func (a *Admin) basePlaceholders() map[string]string {
	return map[string]string{
		"__BASE_JSON__":    scriptJSON(lyn.URL(a.prefix)),
		"__ADMIN_TITLE__":  htmlText(a.Title),
		"__ADMIN_PREFIX__": htmlText(lyn.URL(a.prefix)),
	}
}

// renderAdminHTML is admin.html, the same file in every Lyn port, with its placeholders filled in.
func (a *Admin) renderAdminHTML() string {
	return fillPlaceholders(adminPageFile, a.basePlaceholders())
}

// renderLoginHTML is admin-login.html with __LOGIN_JSON__: the Studio link and, on localhost in development,
// the administrator accounts of the quick sign-in list.
func (a *Admin) renderLoginHTML(r *http.Request) string {
	var studioURL any
	if strings.TrimSpace(a.StudioURL) != "" {
		studioURL = lyn.URL(a.StudioURL)
	}
	accounts := []map[string]any{}
	if r != nil {
		for _, acc := range a.devAdminAccounts(r) {
			accounts = append(accounts, map[string]any{
				"id":    acc.ID,
				"name":  nullIfEmpty(acc.Name),
				"email": nullIfEmpty(acc.Email),
				"role":  nullIfEmpty(acc.Role),
			})
		}
	}
	values := a.basePlaceholders()
	values["__LOGIN_JSON__"] = scriptJSON(struct {
		StudioURL   any              `json:"studioUrl"`
		DevAccounts []map[string]any `json:"devAccounts"`
	}{studioURL, accounts})
	return fillPlaceholders(adminLoginFile, values)
}

func (a *Admin) renderForbiddenHTML(reason string) string {
	return fillPlaceholders(adminForbiddenFile, map[string]string{
		"__BASE_JSON__":   scriptJSON(lyn.URL(a.prefix)),
		"__ADMIN_TITLE__": htmlText(a.Title),
		"__REASON__":      htmlText(reason),
	})
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
