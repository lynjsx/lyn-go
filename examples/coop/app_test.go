package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lyn-framework/lyn-go/lyn"
	"github.com/lyn-framework/lyn-go/src/lyntest"

	"coop/data"
)

func TestBayaniCoopHTTPAndRPCStack(t *testing.T) {
	data.SetDataDir(t.TempDir())
	defer data.SetDataDir("")

	app := lyn.FromConfig("lyn.json")
	client := lyntest.New(t, app)

	// 1. Public JSON API endpoints (/api/v1/*)
	client.Get("/api/v1/health").AssertOK().AssertJSON("ok", true)
	client.Get("/api/v1/summary").AssertOK().AssertSee("BayaniCoop Multi-Purpose Cooperative")
	client.Get("/api/v1/loan-configs").AssertOK().AssertSee("Regular Multi-Purpose Loan")
	client.Get("/api/v1/loan-quote?configId=1&principal=20000&termMonths=12").AssertOK().AssertSee("MonthlyPayment")
	client.Get("/api/v1/store/products").AssertOK().AssertSee("Dinorado Premium Rice")
	client.Get("/api/v1/raffles").AssertOK().AssertSee("Annual General Assembly Grand Raffle 2026")

	// 2. Unauthenticated dashboard redirects to /login
	client.Get("/").AssertRedirect("/login")
	client.Get("/login").AssertOK().AssertSee("BayaniCoop Portal").AssertSee("Elena Santos")

	// 3. Sign in via POST /_lyn/rpc and capture HttpOnly coop_sid cookie
	loginBody, _ := json.Marshal(map[string]any{
		"fn":   "coop/ui/lib.SignIn",
		"args": []any{"elena@coop.local", "coop1234"},
	})
	req := httptest.NewRequest(http.MethodPost, "/_lyn/rpc", bytes.NewReader(loginBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Lyn-Rpc", "1")
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("SignIn RPC failed: HTTP %d %s", rec.Code, rec.Body.String())
	}
	var sessionCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "coop_sid" && c.Value != "" {
			sessionCookie = c
			break
		}
	}
	if sessionCookie == nil || !sessionCookie.HttpOnly {
		t.Fatalf("expected HttpOnly coop_sid cookie from SignIn RPC, got %+v", rec.Result().Cookies())
	}

	// 4. Every authenticated portal page renders 200 OK
	pages := map[string]string{
		"/":           "Cooperative Dashboard",
		"/balances":   "Personal Statement of Account",
		"/savings":    "Recent Savings &amp; CBU Ledger",
		"/loans":      "Configurable Loan Application",
		"/appliances": "Appliance Loan Configurator",
		"/store":      "Shopping Cart",
		"/raffles":    "Prize Tiers &amp; Live Raffle Draw",
		"/approvals":  "Pending Membership Signups",
		"/employees":  "Active Loan Configurations",
		"/board":      "Board of Directors Roster",
		"/petty-cash": "Petty Cash Vouchers",
	}
	for path, want := range pages {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.AddCookie(sessionCookie)
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Errorf("GET %s: expected 200, got %d", path, w.Code)
			continue
		}
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("GET %s: expected body to contain %q", path, want)
		}
	}

	// 5. CSV ledger export
	csvReq := httptest.NewRequest(http.MethodGet, "/export/ledger.csv", nil)
	csvReq.AddCookie(sessionCookie)
	csvRec := httptest.NewRecorder()
	app.ServeHTTP(csvRec, csvReq)
	if csvRec.Code != http.StatusOK || !strings.Contains(csvRec.Header().Get("Content-Type"), "text/csv") {
		t.Fatalf("GET /export/ledger.csv failed: HTTP %d ct=%q", csvRec.Code, csvRec.Header().Get("Content-Type"))
	}
	if !strings.Contains(csvRec.Body.String(), "CBU-2026") {
		t.Fatalf("expected CBU-2026 row in CSV export, got:\n%s", csvRec.Body.String())
	}

	// 6. Authenticated SavingsDeposit RPC mutates state
	depBody, _ := json.Marshal(map[string]any{
		"fn":   "coop/ui/components.SavingsDeposit",
		"args": []any{1, "regular_savings", 2000.0, "Integration test deposit"},
	})
	depReq := httptest.NewRequest(http.MethodPost, "/_lyn/rpc", bytes.NewReader(depBody))
	depReq.Header.Set("Content-Type", "application/json")
	depReq.Header.Set("X-Lyn-Rpc", "1")
	depReq.AddCookie(sessionCookie)
	depRec := httptest.NewRecorder()
	app.ServeHTTP(depRec, depReq)
	if depRec.Code != http.StatusOK || !strings.Contains(depRec.Body.String(), `"RegularSavings":44000`) {
		t.Fatalf("SavingsDeposit RPC failed: HTTP %d %s", depRec.Code, depRec.Body.String())
	}
}
