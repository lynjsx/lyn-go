package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lyn-framework/lyn-go/src/broadcast"
	"github.com/lyn-framework/lyn-go/src/lyntest"
	"github.com/lyn-framework/lyn-go/src/mail"
	"github.com/lyn-framework/lyn-go/src/trace"
	"github.com/lyn-framework/lyn-go/src/workflow"

	"bank/core"
)

func rpcCall(t *testing.T, h http.Handler, cookie *http.Cookie, fn string, args []any) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"fn": fn, "args": args})
	req := httptest.NewRequest(http.MethodPost, "/_lyn/rpc", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Lyn-Rpc", "1")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var parsed map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &parsed)
	return rec, parsed
}

func signInAs(t *testing.T, h http.Handler, email string) *http.Cookie {
	t.Helper()
	rec, _ := rpcCall(t, h, nil, "bank/ui/lib.SignIn", []any{email, "bank1234"})
	if rec.Code != http.StatusOK {
		t.Fatalf("SignIn(%s) failed: HTTP %d %s", email, rec.Code, rec.Body.String())
	}
	var last *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "lyn_session" && c.Value != "" {
			last = c
		}
	}
	if last == nil {
		t.Fatalf("SignIn(%s) did not set lyn_session cookie", email)
	}
	return last
}

func TestMeridianBankMultiRoleEndToEnd(t *testing.T) {
	// Studio is disabled outside Hot/Debug mode; this test exercises its DB API, so force it on.
	t.Setenv("LYN_STUDIO", "1")
	app, handler, err := BuildApp(t.TempDir())
	if err != nil {
		t.Fatalf("BuildApp failed: %v", err)
	}
	defer core.Shutdown()

	client := lyntest.New(t, handler)

	// 1. Public health & anonymous redirects
	client.Get("/api/v1/health").AssertOK().AssertJSON("ok", true).AssertSee("Meridian Core Bank")
	client.Get("/").AssertRedirect("/login")
	client.Get("/accounts").AssertRedirect("/login")
	client.Get("/clerk").AssertRedirect("/login")
	client.Get("/manager").AssertRedirect("/login")
	client.Get("/login").AssertOK().AssertSee("Meridian Core Bank").AssertSee("Alice Santos")
	client.Get("/no-such-page").AssertNotFound().AssertSee("404")

	// 2. Customer Alice signs in -> renders / and /accounts -> tests RBAC blocks on Clerk/Manager
	aliceCookie := signInAs(t, handler, "alice@meridian.bank")
	for _, p := range []string{"/", "/accounts"} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		req.AddCookie(aliceCookie)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s as Alice: got %d", p, rec.Code)
		}
	}

	// Customer cannot access manager API or clerk/manager RPCs
	unauthRec, _ := rpcCall(t, handler, aliceCookie, "bank/ui/components.ManagerRunSchedulesRPC", []any{})
	if unauthRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for customer calling ManagerRunSchedulesRPC, got %d", unauthRec.Code)
	}
	unauthClerk, _ := rpcCall(t, handler, aliceCookie, "bank/ui/components.ClerkCashRPC", []any{"deposit", "acc-1001", 100, "hack"})
	if unauthClerk.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for customer calling ClerkCashRPC, got %d", unauthClerk.Code)
	}

	// 3. Fraud Scoring via RPC + Transparent Service Mesh Forwarding (fraud.*)
	riskRec, riskOut := rpcCall(t, handler, aliceCookie, "bank/ui/components.PreviewTransferRiskRPC", []any{8500.0, "Vendor equipment wire"})
	if riskRec.Code != http.StatusOK {
		t.Fatalf("PreviewTransferRiskRPC failed: %d %s", riskRec.Code, riskRec.Body.String())
	}
	if !strings.Contains(riskRec.Body.String(), "fraud-engine (signed by meridian-bank)") {
		t.Fatalf("expected signed fraud-engine evaluation, got %v", riskOut)
	}
	fwdRec, _ := rpcCall(t, handler, aliceCookie, "fraud.CheckSanctions", []any{"Acme Offshore Holdings"})
	if fwdRec.Code != http.StatusOK || !strings.Contains(fwdRec.Body.String(), `"Match":true`) {
		t.Fatalf("transparent fraud.* forwarder failed: HTTP %d %s", fwdRec.Code, fwdRec.Body.String())
	}

	// 4. Instant Customer Transfer ($750) -> settles immediately, sends .lyng HTML receipt email, SQL ledger + audit + notifications
	trfRec, _ := rpcCall(t, handler, aliceCookie, "bank/ui/components.SubmitTransferRPC", []any{"acc-1001", "MCB-2001-CHK", 750.0, "Monthly retainer"})
	if trfRec.Code != http.StatusOK {
		t.Fatalf("instant SubmitTransferRPC failed: %d %s", trfRec.Code, trfRec.Body.String())
	}
	if !strings.Contains(trfRec.Body.String(), "17750") {
		t.Fatalf("expected Alice checking balance updated to 17750, got %s", trfRec.Body.String())
	}
	// Verify .lyng ReceiptEmailNode rendered HTML email via src/mail
	mails := mail.SentHistory()
	hasLynHTML := false
	for _, m := range mails {
		if strings.Contains(m.HTML, "Meridian Core Bank") && strings.Contains(m.HTML, "Transaction Confirmation") {
			hasLynHTML = true
			break
		}
	}
	if !hasLynHTML {
		t.Fatalf("expected .lyng ReceiptEmailNode HTML email in mail.SentHistory(), got %+v", mails)
	}

	// 5. Validation HTTP 422 via src/validate on invalid transfer amount
	badTrfRec, _ := rpcCall(t, handler, aliceCookie, "bank/ui/components.SubmitTransferRPC", []any{"acc-1001", "MCB-2001-CHK", 0.0, "x"})
	if badTrfRec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected HTTP 422 for invalid transfer, got %d %s", badTrfRec.Code, badTrfRec.Body.String())
	}

	// 6. High-Value Wire ($8,500) -> Customer -> Clerk -> Manager durable wire_approval workflow
	wireRec, _ := rpcCall(t, handler, aliceCookie, "bank/ui/components.SubmitTransferRPC", []any{"acc-1001", "MCB-3001-CHK", 8500.0, "Equipment purchase wire"})
	if wireRec.Code != http.StatusOK {
		t.Fatalf("high-value wire RPC failed: %d %s", wireRec.Code, wireRec.Body.String())
	}
	aliceDash := core.Default().GetCustomerDashboard(context.Background(), "u-alice")
	if len(aliceDash.Wires) != 1 || aliceDash.Wires[0].Status != "awaiting_clerk" {
		t.Fatalf("expected 1 wire awaiting_clerk, got %+v", aliceDash.Wires)
	}
	wireID := aliceDash.Wires[0].ID

	// Clerk Marco signs in, accesses /clerk, verifies wire -> escalates to manager
	marcoCookie := signInAs(t, handler, "marco@meridian.bank")
	clerkPageReq := httptest.NewRequest(http.MethodGet, "/clerk", nil)
	clerkPageReq.AddCookie(marcoCookie)
	clerkPageRec := httptest.NewRecorder()
	handler.ServeHTTP(clerkPageRec, clerkPageReq)
	if clerkPageRec.Code != http.StatusOK || !strings.Contains(clerkPageRec.Body.String(), "Clerk &amp; Teller Operations Desk") {
		t.Fatalf("GET /clerk failed: %d", clerkPageRec.Code)
	}
	cWireRec, _ := rpcCall(t, handler, marcoCookie, "bank/ui/components.ClerkReviewWireRPC", []any{wireID, true, "Callback verified"})
	if cWireRec.Code != http.StatusOK {
		t.Fatalf("ClerkReviewWireRPC failed: %d %s", cWireRec.Code, cWireRec.Body.String())
	}

	// Clerk still cannot perform Manager stage-2 approval
	clerkBlocked, _ := rpcCall(t, handler, marcoCookie, "bank/ui/components.ManagerDecideWireRPC", []any{wireID, true, "unauthorized"})
	if clerkBlocked.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for clerk calling ManagerDecideWireRPC, got %d", clerkBlocked.Code)
	}

	// Manager Elena signs in, accesses /manager, approves & settles wire!
	elenaCookie := signInAs(t, handler, "elena@meridian.bank")
	mgrPageReq := httptest.NewRequest(http.MethodGet, "/manager", nil)
	mgrPageReq.AddCookie(elenaCookie)
	mgrPageRec := httptest.NewRecorder()
	handler.ServeHTTP(mgrPageRec, mgrPageReq)
	if mgrPageRec.Code != http.StatusOK || !strings.Contains(mgrPageRec.Body.String(), "Branch Manager &amp; Risk Console") {
		t.Fatalf("GET /manager failed: %d", mgrPageRec.Code)
	}
	mWireRec, _ := rpcCall(t, handler, elenaCookie, "bank/ui/components.ManagerDecideWireRPC", []any{wireID, true, "Dual-control settled"})
	if mWireRec.Code != http.StatusOK {
		t.Fatalf("ManagerDecideWireRPC failed: %d %s", mWireRec.Code, mWireRec.Body.String())
	}
	aliceAfter := core.Default().GetCustomerDashboard(context.Background(), "u-alice")
	if aliceAfter.Wires[0].Status != "settled" || aliceAfter.Accounts[0].HeldAmount != 0 {
		t.Fatalf("expected wire settled & hold released, got wire=%+v acc=%+v", aliceAfter.Wires[0], aliceAfter.Accounts[0])
	}

	// 7. Loan Origination Durable Workflow: Customer Bob -> Clerk Nina -> Manager Elena
	bobCookie := signInAs(t, handler, "bob@meridian.bank")
	loanRec, _ := rpcCall(t, handler, bobCookie, "bank/ui/components.ApplyLoanRPC", []any{"acc-2001", "Clinic equipment", 10000.0, 24})
	if loanRec.Code != http.StatusOK {
		t.Fatalf("ApplyLoanRPC failed: %d %s", loanRec.Code, loanRec.Body.String())
	}
	bobDash := core.Default().GetCustomerDashboard(context.Background(), "u-bob")
	if len(bobDash.Loans) != 1 || bobDash.Loans[0].Status != "awaiting_clerk" {
		t.Fatalf("expected loan awaiting_clerk, got %+v", bobDash.Loans)
	}
	loanID := bobDash.Loans[0].ID

	ninaCookie := signInAs(t, handler, "nina@meridian.bank")
	if r, _ := rpcCall(t, handler, ninaCookie, "bank/ui/components.ClerkUnderwriteLoanRPC", []any{loanID, true, "Verified payslips"}); r.Code != http.StatusOK {
		t.Fatalf("ClerkUnderwriteLoanRPC failed: %d %s", r.Code, r.Body.String())
	}
	if r, _ := rpcCall(t, handler, elenaCookie, "bank/ui/components.ManagerDecideLoanRPC", []any{loanID, true, "Approved"}); r.Code != http.StatusOK {
		t.Fatalf("ManagerDecideLoanRPC failed: %d %s", r.Code, r.Body.String())
	}
	bobAfter := core.Default().GetCustomerDashboard(context.Background(), "u-bob")
	if bobAfter.Loans[0].Status != "disbursed" || bobAfter.Accounts[0].Balance < 16000 {
		t.Fatalf("expected loan disbursed into Bob checking, got loan=%+v acc=%+v", bobAfter.Loans[0], bobAfter.Accounts[0])
	}

	// 8. KYC Signed Storage URL + Tamper 403 + Statement Queue CSV Download
	if r, _ := rpcCall(t, handler, bobCookie, "bank/ui/components.SubmitKYCRPC", []any{"passport", "P-7771234", "Verified passport scan"}); r.Code != http.StatusOK {
		t.Fatalf("SubmitKYCRPC failed: %d %s", r.Code, r.Body.String())
	}
	bobDash = core.Default().GetCustomerDashboard(context.Background(), "u-bob")
	signedKYC := bobDash.KYCDocs[0].SignedURL
	client.Get(signedKYC).AssertOK().AssertSee("P-7771234")
	client.Get(signedKYC + "tampered").AssertStatus(http.StatusForbidden)

	if r, _ := rpcCall(t, handler, aliceCookie, "bank/ui/components.RequestStatementRPC", []any{"acc-1001"}); r.Code != http.StatusOK {
		t.Fatalf("RequestStatementRPC failed: %d %s", r.Code, r.Body.String())
	}
	aliceDash = core.Default().GetCustomerDashboard(context.Background(), "u-alice")
	if len(aliceDash.Exports) == 0 || aliceDash.Exports[0].Status != "ready" {
		t.Fatalf("expected ready statement export, got %+v", aliceDash.Exports)
	}
	csvResp := client.Get(aliceDash.Exports[0].SignedURL).AssertOK().AssertSee("EntryID,Timestamp,AccountNo")
	if !strings.Contains(csvResp.BodyString(), "MCB-1001-CHK") {
		t.Fatalf("unexpected CSV content: %s", csvResp.BodyString())
	}

	// 9. Programmatic REST API with Stateless HMAC Bearer Token + Validation 422
	tokResp := client.PostJSON("/api/v1/tokens", map[string]any{
		"email":    "claire@meridian.bank",
		"password": "bank1234",
	}).AssertOK()
	var tokPayload struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal([]byte(tokResp.BodyString()), &tokPayload)
	if tokPayload.Token == "" {
		t.Fatalf("expected bearer token, got %s", tokResp.BodyString())
	}

	bearerReq := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	bearerReq.Header.Set("Authorization", "Bearer "+tokPayload.Token)
	bearerRec := httptest.NewRecorder()
	handler.ServeHTTP(bearerRec, bearerReq)
	if bearerRec.Code != http.StatusOK || !strings.Contains(bearerRec.Body.String(), "Claire Lim") {
		t.Fatalf("Bearer GET /api/v1/me failed: %d %s", bearerRec.Code, bearerRec.Body.String())
	}

	apiTrfBody, _ := json.Marshal(map[string]any{
		"fromAccountId": "acc-3001", "toAccountNo": "MCB-1001-CHK", "amount": 450.0, "memo": "API settlement",
	})
	apiTrfReq := httptest.NewRequest(http.MethodPost, "/api/v1/transfers", bytes.NewReader(apiTrfBody))
	apiTrfReq.Header.Set("Content-Type", "application/json")
	apiTrfReq.Header.Set("Authorization", "Bearer "+tokPayload.Token)
	apiTrfRec := httptest.NewRecorder()
	handler.ServeHTTP(apiTrfRec, apiTrfReq)
	if apiTrfRec.Code != http.StatusOK || !strings.Contains(apiTrfRec.Body.String(), `"Settled":true`) {
		t.Fatalf("Bearer POST /api/v1/transfers failed: %d %s", apiTrfRec.Code, apiTrfRec.Body.String())
	}

	// 10. Manager Ops: Schedules, DLQ Retry, Policy Update, Freeze/Unfreeze, Impersonate
	if r, _ := rpcCall(t, handler, elenaCookie, "bank/ui/components.ManagerRunSchedulesRPC", []any{}); r.Code != http.StatusOK {
		t.Fatalf("ManagerRunSchedulesRPC failed: %d %s", r.Code, r.Body.String())
	}
	if r, _ := rpcCall(t, handler, elenaCookie, "bank/ui/components.ManagerSimulateDLQRPC", []any{}); r.Code != http.StatusOK {
		t.Fatalf("ManagerSimulateDLQRPC failed: %d %s", r.Code, r.Body.String())
	}
	if r, _ := rpcCall(t, handler, elenaCookie, "bank/ui/components.ManagerUpdatePolicyRPC", []any{6000.0, 4.75}); r.Code != http.StatusOK {
		t.Fatalf("ManagerUpdatePolicyRPC failed: %d %s", r.Code, r.Body.String())
	}

	// Verify workflows, traces, and Studio DB API
	runs, err := workflow.Default.Store.ListRuns(context.Background())
	if err != nil || len(runs) < 2 {
		t.Fatalf("expected >= 2 workflow runs, got %d (err=%v)", len(runs), err)
	}
	if len(trace.RecentSpans()) == 0 {
		t.Fatal("expected OpenTelemetry spans in trace.RecentSpans()")
	}
	studioReq := httptest.NewRequest(http.MethodGet, "/_lyn/studio/api/db/tables", nil)
	studioReq.RemoteAddr = "127.0.0.1:54321"
	studioReq.Host = "localhost:8080"         // Studio accepts loopback Host names only (DNS-rebinding guard)
	studioReq.Header.Set("X-Lyn-Studio", "1") // Studio API requests must carry its header
	studioRec := httptest.NewRecorder()
	handler.ServeHTTP(studioRec, studioReq)
	if studioRec.Code != http.StatusOK || !strings.Contains(studioRec.Body.String(), "ledger_entries") {
		t.Fatalf("Studio DB tables API failed: %d %s", studioRec.Code, studioRec.Body.String())
	}

	// 11. Live SSE Broadcast works on outer handler (and verify F1-01 repro on raw lyn.App!)
	srv := httptest.NewServer(handler)
	defer srv.Close()
	sseCtx, sseCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer sseCancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, srv.URL+"/_lyn/events?channel=bank-feed", nil)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil || sseResp.StatusCode != http.StatusOK {
		t.Fatalf("SSE /_lyn/events failed: err=%v resp=%v", err, sseResp)
	}
	defer sseResp.Body.Close()
	rd := bufio.NewReader(sseResp.Body)
	firstLine, _ := rd.ReadString('\n')
	if !strings.Contains(firstLine, ": connected") {
		t.Fatalf("expected SSE connected comment, got %q", firstLine)
	}
	broadcast.Publish("bank-feed", "test.ping", map[string]any{"ok": true})
	var gotEvent bool
	for i := 0; i < 6; i++ {
		line, rErr := rd.ReadString('\n')
		if strings.Contains(line, `"test.ping"`) {
			gotEvent = true
			break
		}
		if rErr == io.EOF {
			break
		}
	}
	if !gotEvent {
		t.Fatal("did not receive live SSE broadcast event on /_lyn/events")
	}

	// Regression verification for F1-01 (now fixed): routing /_lyn/events directly through lyn.App
	// (with statusRecorder + trace.Middleware) preserves http.Flusher and streams SSE cleanly.
	rawAppSrv := httptest.NewServer(app)
	defer rawAppSrv.Close()
	rawCtx, rawCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer rawCancel()
	rawReq, _ := http.NewRequestWithContext(rawCtx, http.MethodGet, rawAppSrv.URL+"/_lyn/events?channel=bank-feed", nil)
	f101Resp, err := http.DefaultClient.Do(rawReq)
	if err != nil {
		t.Fatalf("raw app SSE request error: %v", err)
	}
	defer f101Resp.Body.Close()
	if f101Resp.StatusCode != http.StatusOK {
		f101Body, _ := io.ReadAll(f101Resp.Body)
		t.Fatalf("expected HTTP 200 SSE through lyn.App (F1-01 fixed), got %d %q", f101Resp.StatusCode, string(f101Body))
	}
	rawFirst, _ := bufio.NewReader(f101Resp.Body).ReadString('\n')
	if !strings.Contains(rawFirst, ": connected") {
		t.Fatalf("expected SSE connected comment through lyn.App, got %q", rawFirst)
	}
}
