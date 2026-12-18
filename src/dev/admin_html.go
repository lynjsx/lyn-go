package dev

import (
	_ "embed"
	"encoding/json"
	"html"
	"net/http"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
)

//go:embed admin_ui.html
var adminUIHTML string

//go:embed admin_login.html
var adminLoginHTML string

//go:embed admin_forbidden.html
var adminForbiddenHTML string

func jsonForInlineScript(v any) string {
	b, _ := json.Marshal(v)
	// Escape </script> / HTML tag boundaries safely inside inline <script>
	s := strings.ReplaceAll(string(b), "<", `\u003c`)
	s = strings.ReplaceAll(s, ">", `\u003e`)
	return s
}

func (a *Admin) renderAdminHTML() string {
	repl := strings.NewReplacer(
		"__BASE_JSON__", jsonForInlineScript(lyn.URL(a.prefix)),
		"__ADMIN_TITLE__", html.EscapeString(a.Title),
		"__ADMIN_PREFIX__", html.EscapeString(lyn.URL(a.prefix)),
	)
	return repl.Replace(adminUIHTML)
}

func (a *Admin) renderLoginHTML(r *http.Request) string {
	extSVG := `<svg class="ico" width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M18 13v6a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h6"/><polyline points="15 3 21 3 21 9"/><line x1="10" y1="14" x2="21" y2="3"/></svg>`
	studioLink := ""
	if strings.TrimSpace(a.StudioURL) != "" {
		studioLink = `<a class="pill" href="` + html.EscapeString(lyn.URL(a.StudioURL)) + `"><span>Studio</span>` + extSVG + `</a>`
	}

	devPickerHTML := ""
	if r != nil {
		if accounts := a.devAdminAccounts(r); len(accounts) > 0 {
			shieldSVG := `<svg class="ico" width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z"/></svg>`
			var rows strings.Builder
			for _, acc := range accounts {
				aid := html.EscapeString(acc.ID)
				name := acc.Name
				if name == "" {
					name = acc.Email
				}
				if name == "" {
					name = "#" + acc.ID
				}
				role := acc.Role
				if role == "" {
					role = "admin"
				}
				rows.WriteString(`<button type="button" class="dev-acc" data-dev-id="` + aid + `">`)
				rows.WriteString(`<span class="dev-acc-info"><strong>` + html.EscapeString(name) + `</strong>`)
				if acc.Email != "" {
					rows.WriteString(`<span class="dev-acc-mail">` + html.EscapeString(acc.Email) + `</span>`)
				}
				rows.WriteString(`</span><span class="dev-acc-right"><span class="badge-admin">` + html.EscapeString(role) + `</span><span class="dev-go">Sign In</span></span></button>`)
			}
			devPickerHTML = `<div class="dev-box"><div class="dev-head">` + shieldSVG + `<span>Localhost Dev — Quick Admin Sign-In</span></div><div class="dev-list">` + rows.String() + `</div></div>`
		}
	}

	repl := strings.NewReplacer(
		"__BASE_JSON__", jsonForInlineScript(lyn.URL(a.prefix)),
		"__ADMIN_TITLE__", html.EscapeString(a.Title),
		"__ADMIN_PREFIX__", html.EscapeString(lyn.URL(a.prefix)),
		"__STUDIO_LINK__", studioLink,
		"__DEV_PICKER__", devPickerHTML,
	)
	return repl.Replace(adminLoginHTML)
}

func (a *Admin) renderForbiddenHTML(reason string) string {
	repl := strings.NewReplacer(
		"__BASE_JSON__", jsonForInlineScript(lyn.URL(a.prefix)),
		"__ADMIN_TITLE__", html.EscapeString(a.Title),
		"__REASON__", html.EscapeString(reason),
	)
	return repl.Replace(adminForbiddenHTML)
}
