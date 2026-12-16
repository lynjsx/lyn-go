package core

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lyn-framework/lyn-go/lyn"
	"github.com/lyn-framework/lyn-go/src/auth"
	"github.com/lyn-framework/lyn-go/src/broadcast"
	"github.com/lyn-framework/lyn-go/src/config"
	"github.com/lyn-framework/lyn-go/src/notify"
	"github.com/lyn-framework/lyn-go/src/queue"
	"github.com/lyn-framework/lyn-go/src/service"
	"github.com/lyn-framework/lyn-go/src/storage"
	"github.com/lyn-framework/lyn-go/src/workflow"
)

func setupTestEngine(t *testing.T) *BankEngine {
	t.Helper()
	eng, err := Bootstrap(t.TempDir())
	if err != nil {
		t.Fatalf("Bootstrap failed: %v", err)
	}
	t.Cleanup(func() {
		Shutdown()
	})
	return eng
}

func TestBootstrapPersistenceAndUserProvider(t *testing.T) {
	dir := t.TempDir()
	eng, err := Bootstrap(dir)
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	if Default() != eng {
		t.Fatal("Default() mismatch")
	}
	if eng.Migrator() == nil || eng.DB() == nil || eng.FraudServiceURL() == "" {
		t.Fatal("expected migrator, DB, and fraud service URL")
	}

	// Custom email renderer hook
	SetEmailRenderer(func(toName, headline, ref, detail string, amount float64) lyn.Node {
		return lyn.Element("p", nil, lyn.Text(toName+":"+ref))
	})

	// auth.UserProvider lookups
	u, err := eng.FindByEmail("ALICE@meridian.bank")
	if err != nil || u.ID != "u-alice" {
		t.Fatalf("FindByEmail failed: %v %+v", err, u)
	}
	if _, err := eng.FindByEmail("missing@meridian.bank"); err == nil {
		t.Fatal("expected error for missing email")
	}
	if u2, err := eng.FindByID("u-elena"); err != nil || u2.Role != RoleManager {
		t.Fatalf("FindByID failed: %v %+v", err, u2)
	}
	if _, err := eng.FindByID("u-nope"); err == nil {
		t.Fatal("expected error for missing ID")
	}
	allAuthUsers, err := eng.ListUsers()
	if err != nil || len(allAuthUsers) != 6 {
		t.Fatalf("ListUsers expected 6, got %d (%v)", len(allAuthUsers), err)
	}
	sorted := eng.ListBankUsers()
	if len(sorted) != 6 || sorted[0].Role != RoleCustomer || sorted[5].Role != RoleManager {
		t.Fatalf("ListBankUsers ordering unexpected: %+v", sorted)
	}

	// Auth gates & AuditTrail middleware & Broadcast Authorizer
	alice := &auth.User{ID: "u-alice", Role: RoleCustomer}
	marco := &auth.User{ID: "u-marco", Role: RoleClerk}
	elena := &auth.User{ID: "u-elena", Role: RoleManager}
	if !auth.Default.Can(alice, "customer") || auth.Default.Can(alice, "clerk") || auth.Default.Can(alice, "manager") {
		t.Fatal("unexpected customer gate results")
	}
	if !auth.Default.Can(marco, "clerk") || auth.Default.Can(marco, "manager") {
		t.Fatal("unexpected clerk gate results")
	}
	if !auth.Default.Can(elena, "manager") {
		t.Fatal("unexpected manager gate results")
	}

	// Broadcast authorizer matrix
	reqAnon := httptest.NewRequest(http.MethodGet, "/_lyn/events", nil)
	if broadcast.Default.Auth(reqAnon, "private-managers") {
		t.Fatal("anon should not pass private channel auth")
	}
	tokElena, _ := auth.Default.IssueToken(elena, time.Hour)
	reqElena := httptest.NewRequest(http.MethodGet, "/_lyn/events", nil)
	reqElena.Header.Set("Authorization", "Bearer "+tokElena)
	if !broadcast.Default.Auth(reqElena, "private-managers") ||
		!broadcast.Default.Auth(reqElena, "private-clerks") ||
		!broadcast.Default.Auth(reqElena, "private-user.u-alice") ||
		!broadcast.Default.Auth(reqElena, "private-other") {
		t.Fatal("manager should pass all private channels")
	}
	tokAlice, _ := auth.Default.IssueToken(alice, time.Hour)
	reqAlice := httptest.NewRequest(http.MethodGet, "/_lyn/events", nil)
	reqAlice.Header.Set("Authorization", "Bearer "+tokAlice)
	if broadcast.Default.Auth(reqAlice, "private-managers") ||
		broadcast.Default.Auth(reqAlice, "private-clerks") ||
		broadcast.Default.Auth(reqAlice, "private-user.u-bob") ||
		!broadcast.Default.Auth(reqAlice, "private-user.u-alice") {
		t.Fatal("unexpected customer broadcast authorization")
	}

	// AuditTrail named middleware works for anon & authenticated
	w := httptest.NewRecorder()
	if err := auth.Default.Enforce(w, reqAnon, "test", nil, nil, []string{"AuditTrail"}); err != nil {
		t.Fatalf("AuditTrail anon failed: %v", err)
	}
	if err := auth.Default.Enforce(w, reqElena, "test", nil, nil, []string{"AuditTrail"}); err != nil {
		t.Fatalf("AuditTrail authed failed: %v", err)
	}

	// Verify reload from persisted bank_state.json on second Bootstrap
	eng.Close()
	eng2, err := Bootstrap(dir)
	if err != nil {
		t.Fatalf("second Bootstrap reload failed: %v", err)
	}
	defer Shutdown()
	if len(eng2.accounts) != 6 {
		t.Fatalf("expected 6 reloaded accounts, got %d", len(eng2.accounts))
	}
}

func TestConfigHelpersAndAccountAvailable(t *testing.T) {
	a := Account{Balance: 100, HeldAmount: 250}
	if a.Available() != 0 {
		t.Fatalf("expected Available clamped to 0, got %v", a.Available())
	}
	a.HeldAmount = 40
	if a.Available() != 60 {
		t.Fatalf("expected Available 60, got %v", a.Available())
	}

	t.Setenv("BANK_TEST_NUM", "123.5")
	if got := parseFloatEnv("BANK_TEST_NUM", 10); got != 123.5 {
		t.Fatalf("parseFloatEnv got %v", got)
	}
	t.Setenv("BANK_TEST_BAD", "not-a-number")
	if got := parseFloatEnv("BANK_TEST_BAD", 42); got != 42 {
		t.Fatalf("parseFloatEnv bad fallback got %v", got)
	}
	if got := parseFloatEnv("BANK_TEST_MISSING_XYZ", 99); got != 99 {
		t.Fatalf("parseFloatEnv missing fallback got %v", got)
	}

	eng := setupTestEngine(t)
	config.Set("bank.wire_limit", "invalid")
	config.Set("bank.savings_apr", -1.0)
	config.Set("bank.daily_limit", 0.0)
	if eng.WireDualLimit() != 5000 || eng.SavingsAPR() != 4.25 || eng.DailyLimit() != 25000 {
		t.Fatal("expected default fallback config values")
	}
	if computeMonthlyPayment(1200, 5, 0) != 1200 {
		t.Fatal("expected months<=0 fallback")
	}
	if computeMonthlyPayment(1200, 0, 12) != 100 {
		t.Fatal("expected 0% APR monthly payment 100")
	}
}

func TestCustomerFlowsAndValidationErrors(t *testing.T) {
	eng := setupTestEngine(t)
	ctx := context.Background()
	alice, _ := eng.userByID("u-alice")
	bob, _ := eng.userByID("u-bob")
	elena, _ := eng.userByID("u-elena")

	// Fraud risk evaluation branches (low, medium, high, velocity, keyword, unverified KYC)
	lowRisk, err := eng.PreviewTransferRisk(ctx, "u-alice", 500, "Dinner split")
	if err != nil || lowRisk.Level != "low" || lowRisk.RequiresDual {
		t.Fatalf("expected low risk, got %+v err=%v", lowRisk, err)
	}
	highRisk, err := eng.PreviewTransferRisk(ctx, "u-bob", 6000, "Urgent offshore crypto cashout")
	if err != nil || highRisk.Level != "high" || !highRisk.RequiresDual {
		t.Fatalf("expected high risk, got %+v err=%v", highRisk, err)
	}
	medRisk := evaluateTransferRisk(3500, "regular", "pending", 0, 5000, "test")
	if medRisk.Level != "medium" {
		t.Fatalf("expected medium risk, got %+v", medRisk)
	}
	capRisk := evaluateTransferRisk(20000, "offshore", "pending", 20000, 5000, "test")
	if capRisk.Score != 99 {
		t.Fatalf("expected score capped at 99, got %d", capRisk.Score)
	}

	// Instant transfer + compliance job trigger (>= 3000)
	out, err := eng.CustomerTransfer(ctx, alice, TransferInput{
		FromAccountID: "acc-1001", ToAccountNo: "MCB-2001-CHK", Amount: 3200, Memo: "Consulting invoice",
	})
	if err != nil || !out.Settled {
		t.Fatalf("instant transfer failed: %+v err=%v", out, err)
	}
	eng.DrainQueues(ctx)

	// Transfer error branches
	if _, err := eng.CustomerTransfer(ctx, alice, TransferInput{}); err == nil {
		t.Fatal("expected validation error")
	}
	if _, err := eng.CustomerTransfer(ctx, alice, TransferInput{FromAccountID: "missing", ToAccountNo: "MCB-2001-CHK", Amount: 100, Memo: "test"}); err == nil {
		t.Fatal("expected source not found")
	}
	if _, err := eng.CustomerTransfer(ctx, alice, TransferInput{FromAccountID: "acc-2001", ToAccountNo: "MCB-1001-CHK", Amount: 100, Memo: "test"}); err == nil {
		t.Fatal("expected forbidden transferring from Bob's account")
	}
	if _, err := eng.CustomerTransfer(ctx, alice, TransferInput{FromAccountID: "acc-1001", ToAccountNo: "MCB-9999", Amount: 100, Memo: "test"}); err == nil {
		t.Fatal("expected destination not found")
	}
	if _, err := eng.CustomerTransfer(ctx, alice, TransferInput{FromAccountID: "acc-1001", ToAccountNo: "MCB-1001-CHK", Amount: 100, Memo: "test"}); err == nil {
		t.Fatal("expected same-account error")
	}
	if _, err := eng.CustomerTransfer(ctx, alice, TransferInput{FromAccountID: "acc-1001", ToAccountNo: "MCB-2001-CHK", Amount: 20000, Memo: "too big"}); err == nil {
		t.Fatal("expected insufficient funds")
	}

	// Freeze destination -> error; freeze source -> error; then unfreeze both
	_, _ = eng.ManagerSetAccountStatus(ctx, elena, "acc-2001", true, "hold")
	if _, err := eng.CustomerTransfer(ctx, alice, TransferInput{FromAccountID: "acc-1001", ToAccountNo: "MCB-2001-CHK", Amount: 50, Memo: "frozen dst"}); err == nil {
		t.Fatal("expected frozen destination error")
	}
	_, _ = eng.ManagerSetAccountStatus(ctx, elena, "acc-2001", false, "")
	_, _ = eng.ManagerSetAccountStatus(ctx, elena, "acc-1001", true, "")
	if _, err := eng.CustomerTransfer(ctx, alice, TransferInput{FromAccountID: "acc-1001", ToAccountNo: "MCB-2001-CHK", Amount: 50, Memo: "frozen src"}); err == nil {
		t.Fatal("expected frozen source error")
	}
	_, _ = eng.ManagerSetAccountStatus(ctx, elena, "acc-1001", false, "ok")

	// Exceed daily velocity cap
	config.Set("bank.daily_limit", 3300.0)
	if _, err := eng.CustomerTransfer(ctx, alice, TransferInput{FromAccountID: "acc-1001", ToAccountNo: "MCB-2001-CHK", Amount: 500, Memo: "over cap"}); err == nil {
		t.Fatal("expected velocity limit error")
	}
	config.Set("bank.daily_limit", 50000.0)

	// ToggleCardFreeze (freeze, unfreeze, not found, forbidden)
	acc, err := eng.ToggleCardFreeze(ctx, alice, "acc-1001")
	if err != nil || !acc.CardFrozen {
		t.Fatalf("ToggleCardFreeze freeze failed: %+v %v", acc, err)
	}
	acc, err = eng.ToggleCardFreeze(ctx, alice, "acc-1001")
	if err != nil || acc.CardFrozen {
		t.Fatalf("ToggleCardFreeze unfreeze failed: %+v %v", acc, err)
	}
	if _, err := eng.ToggleCardFreeze(ctx, alice, "nope"); err == nil {
		t.Fatal("expected not found")
	}
	if _, err := eng.ToggleCardFreeze(ctx, bob, "acc-1001"); err == nil {
		t.Fatal("expected forbidden")
	}

	// KYC Submit & Signed Storage File read (valid, invalid sig, missing file)
	if _, err := eng.SubmitKYCDocument(ctx, bob, KYCSubmitInput{}); err == nil {
		t.Fatal("expected KYC validation error")
	}
	doc, err := eng.SubmitKYCDocument(ctx, bob, KYCSubmitInput{DocType: "utility_bill", DocNumber: "UB-99881", Content: "Electric bill 42 Ayala Ave"})
	if err != nil || doc.Status != "pending" {
		t.Fatalf("SubmitKYCDocument failed: %+v %v", doc, err)
	}
	if _, err := eng.ReadSignedStorageFile(ctx, doc.StorageKey, map[string][]string{"sig": {"bad"}}); err == nil {
		t.Fatal("expected invalid sig 403")
	}
	missingURL := storage.SignedURL("/files", "kyc/missing.txt", time.Hour)
	_, qs, _ := strings.Cut(missingURL, "?")
	qMap := map[string][]string{}
	for _, pair := range strings.Split(qs, "&") {
		k, v, _ := strings.Cut(pair, "=")
		qMap[k] = []string{v}
	}
	if _, err := eng.ReadSignedStorageFile(ctx, "kyc/missing.txt", qMap); err == nil {
		t.Fatal("expected 404 for missing storage object")
	}

	// Statement export (valid, not found, forbidden)
	if _, err := eng.RequestStatementExport(ctx, alice, "nope"); err == nil {
		t.Fatal("expected not found")
	}
	if _, err := eng.RequestStatementExport(ctx, bob, "acc-1001"); err == nil {
		t.Fatal("expected forbidden")
	}
	exp, err := eng.RequestStatementExport(ctx, alice, "acc-1001")
	if err != nil || exp.JobID == "" {
		t.Fatalf("RequestStatementExport failed: %+v %v", exp, err)
	}
	eng.DrainQueues(ctx)
}

func TestWorkflowRejectionsClerkAndManagerFlows(t *testing.T) {
	eng := setupTestEngine(t)
	ctx := context.Background()
	alice, _ := eng.userByID("u-alice")
	bob, _ := eng.userByID("u-bob")
	marco, _ := eng.userByID("u-marco")
	elena, _ := eng.userByID("u-elena")

	// 1. Wire rejected by Clerk -> releases hold
	w1, err := eng.CustomerTransfer(ctx, alice, TransferInput{
		FromAccountID: "acc-1001", ToAccountNo: "MCB-3001-CHK", Amount: 6000, Memo: "Offshore supplier wire",
	})
	if err != nil || !w1.Escalated || w1.Wire == nil {
		t.Fatalf("expected escalated wire, got %+v err=%v", w1, err)
	}
	if _, err := eng.ClerkReviewWire(ctx, alice, w1.Wire.ID, false, ""); err == nil {
		t.Fatal("expected customer forbidden on ClerkReviewWire")
	}
	if _, err := eng.ClerkReviewWire(ctx, marco, "wire-missing", true, ""); err == nil {
		t.Fatal("expected missing wire error")
	}
	rejWire, err := eng.ClerkReviewWire(ctx, marco, w1.Wire.ID, false, "")
	if err != nil || rejWire.Status != "rejected" {
		t.Fatalf("expected clerk-rejected wire, got %+v err=%v", rejWire, err)
	}
	if _, err := eng.ClerkReviewWire(ctx, marco, w1.Wire.ID, true, ""); err == nil {
		t.Fatal("expected conflict re-reviewing rejected wire")
	}

	// 2. Wire approved by Clerk then rejected by Manager -> releases hold
	w2, err := eng.CustomerTransfer(ctx, alice, TransferInput{
		FromAccountID: "acc-1001", ToAccountNo: "MCB-3001-CHK", Amount: 5500, Memo: "Second wire",
	})
	if err != nil || !w2.Escalated {
		t.Fatalf("expected escalated wire 2, got %+v err=%v", w2, err)
	}
	if _, err := eng.ManagerDecideWire(ctx, elena, w2.Wire.ID, true, ""); err == nil {
		t.Fatal("expected conflict deciding wire still awaiting clerk")
	}
	if _, err := eng.ClerkReviewWire(ctx, marco, w2.Wire.ID, true, ""); err != nil {
		t.Fatalf("ClerkReviewWire approve failed: %v", err)
	}
	if _, err := eng.ManagerDecideWire(ctx, marco, w2.Wire.ID, true, ""); err == nil {
		t.Fatal("expected clerk forbidden on ManagerDecideWire")
	}
	if _, err := eng.ManagerDecideWire(ctx, elena, "wire-none", true, ""); err == nil {
		t.Fatal("expected missing wire")
	}
	mgrRej, err := eng.ManagerDecideWire(ctx, elena, w2.Wire.ID, false, "")
	if err != nil || mgrRej.Status != "rejected" {
		t.Fatalf("expected manager-rejected wire, got %+v err=%v", mgrRej, err)
	}

	// 3. Loan declined by Clerk + Loan declined by Manager + Loan validation errors
	if _, err := eng.ApplyForLoan(ctx, bob, LoanApplyInput{}); err == nil {
		t.Fatal("expected loan validation error")
	}
	if _, err := eng.ApplyForLoan(ctx, bob, LoanApplyInput{TargetAccountID: "acc-1001", Purpose: "Unauthorized", Principal: 5000, TermMonths: 12}); err == nil {
		t.Fatal("expected forbidden loan target")
	}
	l1, err := eng.ApplyForLoan(ctx, alice, LoanApplyInput{TargetAccountID: "acc-1001", Purpose: "Bridge working capital", Principal: 5000, TermMonths: 12})
	if err != nil {
		t.Fatalf("ApplyForLoan 1 failed: %v", err)
	}
	if _, err := eng.ClerkUnderwriteLoan(ctx, alice, l1.ID, false, ""); err == nil {
		t.Fatal("expected forbidden")
	}
	if _, err := eng.ClerkUnderwriteLoan(ctx, marco, "loan-nope", false, ""); err == nil {
		t.Fatal("expected not found")
	}
	dec1, err := eng.ClerkUnderwriteLoan(ctx, marco, l1.ID, false, "")
	if err != nil || dec1.Status != "declined" {
		t.Fatalf("expected clerk declined loan, got %+v err=%v", dec1, err)
	}
	if _, err := eng.ClerkUnderwriteLoan(ctx, marco, l1.ID, true, ""); err == nil {
		t.Fatal("expected conflict")
	}

	l2, err := eng.ApplyForLoan(ctx, bob, LoanApplyInput{TargetAccountID: "acc-2001", Purpose: "Store expansion", Principal: 7000, TermMonths: 18})
	if err != nil {
		t.Fatalf("ApplyForLoan 2 failed: %v", err)
	}
	if _, err := eng.ManagerDecideLoan(ctx, elena, l2.ID, false, ""); err == nil {
		t.Fatal("expected conflict deciding loan awaiting clerk")
	}
	if _, err := eng.ClerkUnderwriteLoan(ctx, marco, l2.ID, true, ""); err != nil {
		t.Fatalf("ClerkUnderwriteLoan approve failed: %v", err)
	}
	if _, err := eng.ManagerDecideLoan(ctx, marco, l2.ID, false, ""); err == nil {
		t.Fatal("expected clerk forbidden")
	}
	if _, err := eng.ManagerDecideLoan(ctx, elena, "loan-missing", false, ""); err == nil {
		t.Fatal("expected not found")
	}
	dec2, err := eng.ManagerDecideLoan(ctx, elena, l2.ID, false, "")
	if err != nil || dec2.Status != "declined" {
		t.Fatalf("expected manager declined loan, got %+v err=%v", dec2, err)
	}

	// 4. Teller Cash Deposit & Withdrawal + error cases
	if _, err := eng.ClerkCashOperation(ctx, alice, "deposit", CashDeskInput{AccountID: "acc-1001", Amount: 100, Memo: "no"}); err == nil {
		t.Fatal("expected forbidden")
	}
	if _, err := eng.ClerkCashOperation(ctx, marco, "deposit", CashDeskInput{}); err == nil {
		t.Fatal("expected validation error")
	}
	if _, err := eng.ClerkCashOperation(ctx, marco, "invalid", CashDeskInput{AccountID: "acc-1001", Amount: 100, Memo: "ok"}); err == nil {
		t.Fatal("expected bad kind")
	}
	if _, err := eng.ClerkCashOperation(ctx, marco, "deposit", CashDeskInput{AccountID: "missing", Amount: 100, Memo: "ok"}); err == nil {
		t.Fatal("expected account not found")
	}
	if _, err := eng.ClerkCashOperation(ctx, marco, "withdrawal", CashDeskInput{AccountID: "acc-2001", Amount: 99999, Memo: "too much"}); err == nil {
		t.Fatal("expected insufficient funds")
	}
	if _, err := eng.ClerkCashOperation(ctx, marco, "deposit", CashDeskInput{AccountID: "acc-2001", Amount: 1000, Memo: "Branch cash"}); err != nil {
		t.Fatalf("deposit failed: %v", err)
	}
	if _, err := eng.ClerkCashOperation(ctx, marco, "withdrawal", CashDeskInput{AccountID: "acc-2001", Amount: 400, Memo: "Cash out"}); err != nil {
		t.Fatalf("withdrawal failed: %v", err)
	}
	_, _ = eng.ManagerSetAccountStatus(ctx, elena, "acc-2001", true, "freeze")
	if _, err := eng.ClerkCashOperation(ctx, marco, "deposit", CashDeskInput{AccountID: "acc-2001", Amount: 50, Memo: "frozen"}); err == nil {
		t.Fatal("expected frozen error")
	}
	_, _ = eng.ManagerSetAccountStatus(ctx, elena, "acc-2001", false, "unfreeze")

	// 5. Clerk Review KYC (approve, reject, forbidden, missing)
	if _, err := eng.ClerkReviewKYC(ctx, alice, "kyc-1", true, "no"); err == nil {
		t.Fatal("expected forbidden")
	}
	if _, err := eng.ClerkReviewKYC(ctx, marco, "kyc-missing", true, "no"); err == nil {
		t.Fatal("expected not found")
	}
	if d, err := eng.ClerkReviewKYC(ctx, marco, "kyc-1", false, "blurry"); err != nil || d.Status != "rejected" {
		t.Fatalf("KYC reject failed: %+v %v", d, err)
	}
	if d, err := eng.ClerkReviewKYC(ctx, marco, "kyc-1", true, "clear now"); err != nil || d.Status != "verified" {
		t.Fatalf("KYC verify failed: %+v %v", d, err)
	}

	// 6. Clerk Open Account (checking, savings, cd + errors)
	if _, err := eng.ClerkOpenAccount(ctx, alice, OpenAccountInput{OwnerID: "u-alice", Type: "cd", InitialDeposit: 1000}); err == nil {
		t.Fatal("expected forbidden")
	}
	if _, err := eng.ClerkOpenAccount(ctx, marco, OpenAccountInput{}); err == nil {
		t.Fatal("expected validation error")
	}
	if _, err := eng.ClerkOpenAccount(ctx, marco, OpenAccountInput{OwnerID: "u-nope", Type: "savings", InitialDeposit: 100}); err == nil {
		t.Fatal("expected customer not found")
	}
	if _, err := eng.ClerkOpenAccount(ctx, marco, OpenAccountInput{OwnerID: "u-alice", Type: "savings", InitialDeposit: 0}); err != nil {
		t.Fatalf("open savings failed: %v", err)
	}
	if _, err := eng.ClerkOpenAccount(ctx, marco, OpenAccountInput{OwnerID: "u-alice", Type: "cd", InitialDeposit: 2500}); err != nil {
		t.Fatalf("open cd failed: %v", err)
	}

	// 7. Clerk Flag Transaction + Manager Resolve Alert
	if _, err := eng.ClerkFlagTransaction(ctx, alice, FlagTransactionInput{}); err == nil {
		t.Fatal("expected forbidden")
	}
	if _, err := eng.ClerkFlagTransaction(ctx, marco, FlagTransactionInput{}); err == nil {
		t.Fatal("expected validation error")
	}
	if _, err := eng.ClerkFlagTransaction(ctx, marco, FlagTransactionInput{AccountID: "missing", Reference: "REF-1", Amount: 500, Severity: "high", Reason: "suspicious"}); err == nil {
		t.Fatal("expected account not found")
	}
	al1, err := eng.ClerkFlagTransaction(ctx, marco, FlagTransactionInput{AccountID: "acc-1001", Reference: "REF-HIGH", Amount: 9900, Severity: "high", Reason: "Structured deposits"})
	if err != nil || al1.RiskScore != 88 {
		t.Fatalf("flag high failed: %+v %v", al1, err)
	}
	al2, err := eng.ClerkFlagTransaction(ctx, marco, FlagTransactionInput{AccountID: "acc-1001", Reference: "REF-MED", Amount: 4500, Severity: "medium", Reason: "Medium anomaly"})
	if err != nil || al2.RiskScore != 65 {
		t.Fatalf("flag medium failed: %+v %v", al2, err)
	}

	if _, err := eng.ManagerResolveAlert(ctx, marco, al1.ID, "cleared", "no"); err == nil {
		t.Fatal("expected clerk forbidden")
	}
	if _, err := eng.ManagerResolveAlert(ctx, elena, al1.ID, "bogus", "no"); err == nil {
		t.Fatal("expected invalid status")
	}
	if _, err := eng.ManagerResolveAlert(ctx, elena, "aml-missing", "cleared", "no"); err == nil {
		t.Fatal("expected not found")
	}
	if r, err := eng.ManagerResolveAlert(ctx, elena, al1.ID, "escalated", "SAR filed"); err != nil || r.Status != "escalated" {
		t.Fatalf("escalate failed: %+v %v", r, err)
	}
	if r, err := eng.ManagerResolveAlert(ctx, elena, al2.ID, "cleared", "verified"); err != nil || r.Status != "cleared" {
		t.Fatalf("clear failed: %+v %v", r, err)
	}

	// 8. Manager Freeze errors, Schedules, DLQ Retry, Policy Update, Dashboard snapshots
	if _, err := eng.ManagerSetAccountStatus(ctx, marco, "acc-1001", true, "no"); err == nil {
		t.Fatal("expected forbidden")
	}
	if _, err := eng.ManagerSetAccountStatus(ctx, elena, "acc-nope", true, "no"); err == nil {
		t.Fatal("expected not found")
	}
	if _, err := eng.ManagerRunScheduledTasks(ctx, marco); err == nil {
		t.Fatal("expected forbidden")
	}
	schedRes, err := eng.ManagerRunScheduledTasks(ctx, elena)
	if err != nil || schedRes["eod-savings-interest"] != "ok" {
		t.Fatalf("ManagerRunScheduledTasks failed: %+v %v", schedRes, err)
	}
	if _, err := eng.ManagerSimulateFailedJob(ctx, marco); err == nil {
		t.Fatal("expected forbidden")
	}
	dlqID, err := eng.ManagerSimulateFailedJob(ctx, elena)
	if err != nil || dlqID == "" {
		t.Fatalf("ManagerSimulateFailedJob failed: %q %v", dlqID, err)
	}
	if err := eng.ManagerRetryFailedJob(ctx, marco, dlqID); err == nil {
		t.Fatal("expected forbidden")
	}
	if err := eng.ManagerRetryFailedJob(ctx, elena, "missing-job"); err == nil {
		t.Fatal("expected not found")
	}
	if err := eng.ManagerRetryFailedJob(ctx, elena, dlqID); err != nil {
		t.Fatalf("ManagerRetryFailedJob failed: %v", err)
	}
	if _, err := eng.ManagerUpdatePolicy(ctx, marco, BankPolicyInput{WireDualLimit: 6000, SavingsAPR: 4.5}); err == nil {
		t.Fatal("expected forbidden")
	}
	if _, err := eng.ManagerUpdatePolicy(ctx, elena, BankPolicyInput{WireDualLimit: 1, SavingsAPR: 99}); err == nil {
		t.Fatal("expected validation error")
	}
	if sum, err := eng.ManagerUpdatePolicy(ctx, elena, BankPolicyInput{WireDualLimit: 7500, SavingsAPR: 5.0}); err != nil || sum.WireDualLimit != 7500 {
		t.Fatalf("ManagerUpdatePolicy failed: %+v %v", sum, err)
	}

	// Snapshots (including impersonation flag & compliance job alert creation)
	auth.Default.Impersonate(&auth.User{ID: "u-alice", Email: "alice@meridian.bank"})
	cDash := eng.GetClerkDashboard(ctx, "u-marco")
	mDash := eng.GetManagerDashboard(ctx, "u-elena")
	auth.Default.StopImpersonating()
	if len(cDash.Accounts) == 0 || mDash.Impersonating != "alice@meridian.bank" || len(mDash.SQLTables) == 0 {
		t.Fatalf("unexpected dashboards: clerk=%d mgr=%+v", len(cDash.Accounts), mDash.Summary)
	}

	// Also exercise compliance screen job alert path (> $15,000) & webhook notification path
	whCalled := false
	whSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		whCalled = true
		w.WriteHeader(http.StatusOK)
	}))
	defer whSrv.Close()
	// The test webhook listens on 127.0.0.1, which notify blocks by default (SSRF guard).
	notify.Default.AllowPrivateWebhooks = true
	defer func() { notify.Default.AllowPrivateWebhooks = false }()
	eng.pushNotification(ctx, "u-alice", "alice@meridian.bank", whSrv.URL, "test.wh", "Webhook Test", "Body", nil)
	if !whCalled {
		t.Fatal("expected webhook notification delivery")
	}

	// Direct sanctions call (clear & hit)
	clearRes, err := service.Call[SanctionsResult](ctx, "fraud-engine", "fraud.CheckSanctions", "Domestic bakery")
	if err != nil || clearRes.Match {
		t.Fatalf("expected clear sanctions, got %+v %v", clearRes, err)
	}
	// Unauthorized direct request to fraud-engine without HMAC token must fail 401
	unauthResp, err := http.Post(eng.FraudServiceURL(), "application/json", strings.NewReader(`{"fn":"fraud.CheckSanctions","args":["x"]}`))
	if err != nil {
		t.Fatalf("post fraud service: %v", err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unsigned fraud service call, got %d", unauthResp.StatusCode)
	}
}

func TestMemSQLDriverOperations(t *testing.T) {
	registerMemSQLDriver()
	dsn := "driver-unit-test"
	resetMemStore(dsn)
	db, err := sql.Open("meridian_mem", dsn)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer db.Close()

	// Create, insert, select (WHERE =, !=, ORDER BY DESC/ASC, LIMIT/OFFSET, COUNT), delete, drop
	if _, err := db.Exec(`CREATE TABLE items (id INTEGER, name TEXT, score INTEGER)`); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := db.Exec(`CREATE INDEX idx_items ON items(name)`); err != nil {
		t.Fatalf("create index: %v", err)
	}
	res, err := db.Exec(`INSERT INTO items (name, score) VALUES (?, ?)`, "alpha", 10)
	if err != nil {
		t.Fatalf("insert 1: %v", err)
	}
	if id, _ := res.LastInsertId(); id != 1 {
		t.Fatalf("expected lastID 1, got %d", id)
	}
	if aff, _ := res.RowsAffected(); aff != 1 {
		t.Fatalf("expected affected 1, got %d", aff)
	}
	_, _ = db.Exec(`INSERT INTO items (name, score) VALUES (?, ?)`, "beta", 25)
	_, _ = db.Exec(`INSERT INTO items (name, score) VALUES (?, ?)`, "gamma", 5)

	// Prepared stmt + Tx
	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	stmt, err := tx.Prepare(`SELECT name, score FROM items WHERE name != ? ORDER BY score DESC LIMIT 1 OFFSET 1`)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	var nm string
	var sc int64
	if err := stmt.QueryRow("gamma").Scan(&nm, &sc); err != nil || nm != "alpha" {
		t.Fatalf("QueryRow got (%q,%d) err=%v", nm, sc, err)
	}
	_ = stmt.Close()
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	// Count, ASC ordering, offset past end, nonexistent table, unsupported SQL
	var cnt int64
	if err := db.QueryRow(`SELECT COUNT(*) FROM items WHERE name = ?`, "beta").Scan(&cnt); err != nil || cnt != 1 {
		t.Fatalf("COUNT got %d err=%v", cnt, err)
	}
	rows, err := db.Query(`SELECT * FROM items ORDER BY name ASC LIMIT 2 OFFSET 10`)
	if err != nil {
		t.Fatalf("offset query: %v", err)
	}
	_ = rows.Close()
	rows2, err := db.Query(`SELECT * FROM nonexistent`)
	if err != nil {
		t.Fatalf("nonexistent table query: %v", err)
	}
	_ = rows2.Close()

	if _, err := db.Exec(`DELETE FROM items WHERE name = ?`, "alpha"); err != nil {
		t.Fatalf("delete where: %v", err)
	}
	if _, err := db.Exec(`DELETE FROM items`); err != nil {
		t.Fatalf("delete all: %v", err)
	}
	if _, err := db.Exec(`DELETE FROM nonexistent`); err != nil {
		t.Fatalf("delete missing table: %v", err)
	}
	if _, err := db.Exec(`DROP TABLE IF EXISTS items`); err != nil {
		t.Fatalf("drop: %v", err)
	}
	if _, err := db.Exec(`ALTER TABLE items ADD x INT`); err == nil {
		t.Fatal("expected unsupported exec SQL error")
	}
	if _, err := db.Query(`PRAGMA table_info(items)`); err == nil {
		t.Fatal("expected unsupported query SQL error")
	}
	// toDriverValue coverage
	if toDriverValue(nil) != nil || toDriverValue(7) != int64(7) || toDriverValue(time.UTC) == "" {
		t.Fatal("unexpected toDriverValue output")
	}
}

func TestCoreWireSettlementLoanDisbursementAndEdgePaths(t *testing.T) {
	// Lazy Default() bootstrap when defaultEngine is nil
	Shutdown()
	t.Setenv("BANK_DATA_DIR", t.TempDir())
	lazy := Default()
	if lazy == nil {
		t.Fatal("lazy Default() returned nil")
	}
	Shutdown()

	// Fresh isolated engine (no custom email renderer -> exercises fallback HTML node)
	SetEmailRenderer(nil)
	eng := setupTestEngine(t)
	ctx := context.Background()
	alice, _ := eng.userByID("u-alice")
	bob, _ := eng.userByID("u-bob")
	marco, _ := eng.userByID("u-marco")
	elena, _ := eng.userByID("u-elena")

	// Happy path wire settlement (Customer -> Clerk -> Manager -> settle-wire)
	wOut, err := eng.CustomerTransfer(ctx, alice, TransferInput{
		FromAccountID: "acc-1001", ToAccountNo: "MCB-3001-CHK", Amount: 6200, Memo: "Capital invoice wire",
	})
	if err != nil || !wOut.Escalated || wOut.Wire == nil {
		t.Fatalf("wire escalate failed: %+v %v", wOut, err)
	}
	if _, err := eng.ClerkReviewWire(ctx, marco, wOut.Wire.ID, true, "Verified callback"); err != nil {
		t.Fatalf("ClerkReviewWire: %v", err)
	}
	settled, err := eng.ManagerDecideWire(ctx, elena, wOut.Wire.ID, true, "Settled")
	if err != nil || settled.Status != "settled" {
		t.Fatalf("ManagerDecideWire settle failed: %+v %v", settled, err)
	}

	// Happy path loan disbursement (Customer -> Clerk -> Manager -> disburse-loan)
	ln, err := eng.ApplyForLoan(ctx, bob, LoanApplyInput{
		TargetAccountID: "acc-2001", Purpose: "Pharmacy inventory", Principal: 8000, TermMonths: 12,
	})
	if err != nil {
		t.Fatalf("ApplyForLoan: %v", err)
	}
	if _, err := eng.ClerkUnderwriteLoan(ctx, marco, ln.ID, true, "Approved DTI"); err != nil {
		t.Fatalf("ClerkUnderwriteLoan: %v", err)
	}
	disb, err := eng.ManagerDecideLoan(ctx, elena, ln.ID, true, "Disburse now")
	if err != nil || disb.Status != "disbursed" {
		t.Fatalf("ManagerDecideLoan disburse failed: %+v %v", disb, err)
	}

	// ComplianceScreenJob high-amount (>=$15,000) auto-alert + GenerateStatementJob missing account error
	if _, err := eng.ClerkCashOperation(ctx, marco, "deposit", CashDeskInput{
		AccountID: "acc-3001", Amount: 16000, Memo: "Large corporate cash deposit",
	}); err != nil {
		t.Fatalf("large cash deposit: %v", err)
	}
	eng.DrainQueues(ctx)

	// ReadSignedStorageFile valid path + CustomerDashboard + truncation caps
	exp, err := eng.RequestStatementExport(ctx, alice, "acc-1001")
	if err != nil {
		t.Fatalf("RequestStatementExport: %v", err)
	}
	eng.DrainQueues(ctx)
	aliceDash := eng.GetCustomerDashboard(ctx, "u-alice")
	if len(aliceDash.Accounts) == 0 || len(aliceDash.Exports) == 0 || aliceDash.Exports[0].Status != "ready" {
		t.Fatalf("unexpected aliceDash: %+v", aliceDash)
	}
	_, qs, _ := strings.Cut(aliceDash.Exports[0].SignedURL, "?")
	qVals := map[string][]string{}
	for _, p := range strings.Split(qs, "&") {
		k, v, _ := strings.Cut(p, "=")
		qVals[k] = []string{v}
	}
	if data, err := eng.ReadSignedStorageFile(ctx, aliceDash.Exports[0].StorageKey, qVals); err != nil || !strings.Contains(string(data), "EntryID") {
		t.Fatalf("ReadSignedStorageFile valid failed: err=%v len=%d", err, len(data))
	}
	_ = exp

	// Exercise audit/notification/ledger/mail/trace caps & AccrueSavingsInterest edge cases (tiny balance + zero APR)
	eng.mu.Lock()
	eng.accounts = append(eng.accounts, Account{
		ID: "acc-tiny", Number: "MCB-9991-SAV", OwnerID: "u-alice", OwnerName: "Alice Santos",
		Type: "savings", Currency: "USD", Balance: 0.50, Status: "active", InterestAPR: 0,
	})
	for i := 0; i < 45; i++ {
		eng.ledger = append(eng.ledger, LedgerEntry{ID: eng.nextIDLocked("led"), AccountID: "acc-1001", AccountNo: "MCB-1001-CHK", OwnerID: "u-alice", Type: "deposit", Amount: 1})
	}
	eng.mu.Unlock()
	for i := 0; i < 260; i++ {
		eng.recordAudit(ctx, "u-elena", RoleManager, "bulk.test", "t", "d")
	}
	for i := 0; i < 205; i++ {
		eng.pushNotification(ctx, "u-alice", "", "", "bulk", "T", "B", nil)
	}
	if n, err := eng.AccrueSavingsInterest(ctx, "u-elena"); err != nil || n == 0 {
		t.Fatalf("AccrueSavingsInterest: n=%d err=%v", n, err)
	}
	_ = eng.GetCustomerDashboard(ctx, "u-alice")
	_ = eng.GetClerkDashboard(ctx, "u-marco")
	_ = eng.GetManagerDashboard(ctx, "u-elena")

	// Fraud service error paths (arg count/type errors, empty secret default, double Close, nil fraud URL)
	if _, err := service.Call[RiskScore](ctx, "fraud-engine", "fraud.ScoreTransfer", 100.0); err == nil {
		t.Fatal("expected arg count error on fraud.ScoreTransfer")
	}
	if _, err := service.Call[RiskScore](ctx, "fraud-engine", "fraud.ScoreTransfer", "bad", "m", "k", 0.0); err == nil {
		t.Fatal("expected arg0 type error")
	}
	if _, err := service.Call[RiskScore](ctx, "fraud-engine", "fraud.ScoreTransfer", 10.0, 99, "k", 0.0); err == nil {
		t.Fatal("expected arg1 type error")
	}
	if _, err := service.Call[RiskScore](ctx, "fraud-engine", "fraud.ScoreTransfer", 10.0, "m", 99, 0.0); err == nil {
		t.Fatal("expected arg2 type error")
	}
	if _, err := service.Call[RiskScore](ctx, "fraud-engine", "fraud.ScoreTransfer", 10.0, "m", "k", "bad"); err == nil {
		t.Fatal("expected arg3 type error")
	}
	if _, err := service.Call[SanctionsResult](ctx, "fraud-engine", "fraud.CheckSanctions"); err == nil {
		t.Fatal("expected arg count error on fraud.CheckSanctions")
	}
	if _, err := service.Call[SanctionsResult](ctx, "fraud-engine", "fraud.CheckSanctions", 123); err == nil {
		t.Fatal("expected arg0 type error on fraud.CheckSanctions")
	}

	fh, err := StartFraudService("", nil)
	if err != nil {
		t.Fatalf("StartFraudService default secret: %v", err)
	}
	_ = fh.Close()
	_ = fh.Close() // idempotent second close

	// PreviewTransferRisk error when fraud service is down + FraudServiceURL nil + appendSQL nil db
	eng.Close()
	if eng.FraudServiceURL() != "" {
		t.Fatal("expected empty FraudServiceURL after Close")
	}
	eng.dbConn = nil
	eng.appendSQL(ctx, LedgerEntry{})
	if _, err := eng.PreviewTransferRisk(ctx, "u-alice", 100, "test"); err == nil {
		t.Fatal("expected PreviewTransferRisk error after fraud service shutdown")
	}

	// Missing wire/loan error branches inside finalize helpers
	if _, err := eng.finalizeWireRejection(ctx, "nope", "u-elena", "x", "manager"); err == nil {
		t.Fatal("expected error for missing wire rejection")
	}
	if _, err := eng.finalizeWireSettlement(ctx, "nope", "u-elena", "x"); err == nil {
		t.Fatal("expected error for missing wire settlement")
	}
	if _, err := eng.finalizeLoanDecision(ctx, "nope", true, "u-elena", "x", "manager"); err == nil {
		t.Fatal("expected error for missing loan decision")
	}

	// Direct memdriver low-level interfaces (Begin, Rollback, Stmt.Exec, implicit table insert, string DESC)
	drv := &memSQLDriver{}
	conn, err := drv.Open("lowlevel-dsn")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	tx, _ := conn.Begin()
	_ = tx.Rollback()
	st, _ := conn.Prepare(`INSERT INTO auto_tbl (label) VALUES (?)`)
	_, _ = st.Exec([]driver.Value{"z-item"})
	_, _ = st.Exec([]driver.Value{"a-item"})
	_ = st.Close()
	qst, _ := conn.Prepare(`SELECT label FROM auto_tbl WHERE label = ? ORDER BY label DESC`)
	rows, _ := qst.Query([]driver.Value{"z-item"})
	_ = rows.Close()
	_ = qst.Close()
	qst2, _ := conn.Prepare(`SELECT label FROM auto_tbl WHERE label != ? ORDER BY label DESC`)
	rows2, _ := qst2.Query([]driver.Value{"missing"})
	_ = rows2.Close()
	_ = qst2.Close()
	_ = conn.Close()
	if !matchMemWhere(map[string]any{"x": "1"}, "1=1", nil) {
		t.Fatal("expected non-matching regex clause to return true")
	}
	if matchMemWhere(map[string]any{"x": "1"}, "x = ?", nil) {
		t.Fatal("expected missing arg in matchMemWhere to return false")
	}
	if matchMemWhere(map[string]any{"x": "1"}, "x != ?", []any{"1"}) {
		t.Fatal("expected != mismatch to return false")
	}
}

func TestCoreRemainingBranches(t *testing.T) {
	eng := setupTestEngine(t)
	ctx := context.Background()
	claire, _ := eng.userByID("u-claire")
	elena, _ := eng.userByID("u-elena")

	// Create pending wire + pending loan (Claire has >$200k -> hits credit score cap 830) + frozen account
	if _, err := eng.CustomerTransfer(ctx, claire, TransferInput{
		FromAccountID: "acc-3001", ToAccountNo: "MCB-1001-CHK", Amount: 7000, Memo: "Pending corporate wire",
	}); err != nil {
		t.Fatalf("claire wire: %v", err)
	}
	if _, err := eng.ApplyForLoan(ctx, claire, LoanApplyInput{
		TargetAccountID: "acc-3001", Purpose: "Corporate fleet", Principal: 25000, TermMonths: 36,
	}); err != nil {
		t.Fatalf("claire loan: %v", err)
	}
	_, _ = eng.ManagerSetAccountStatus(ctx, elena, "acc-2002", true, "compliance test")
	eng.invalidateBranchCache(ctx)
	sum, err := eng.GetBranchSummary(ctx)
	if err != nil || sum.FrozenAccounts == 0 || sum.PendingWires == 0 || sum.PendingLoans == 0 || sum.PendingKYC == 0 {
		t.Fatalf("expected all branch counters populated, got %+v err=%v", sum, err)
	}
	_ = eng.GetCustomerDashboard(ctx, "u-claire")
	_ = eng.GetClerkDashboard(ctx, "u-marco")

	// Workflow error branches: missing wire, missing source account, insufficient balance, missing loan
	_, _ = workflow.Default.Start(ctx, "wire_approval", WireWorkflowInput{WireID: "wire-missing"})
	_, _ = workflow.Default.Start(ctx, "loan_origination", LoanWorkflowInput{LoanID: "loan-missing"})
	eng.mu.Lock()
	eng.wires = append(eng.wires,
		WireTransfer{ID: "wire-nosrc", FromAccountID: "acc-missing", ToAccountID: "acc-1001", Amount: 100},
		WireTransfer{ID: "wire-poor", FromAccountID: "acc-2001", ToAccountID: "acc-1001", Amount: 999999},
		WireTransfer{ID: "wire-nodst", FromAccountID: "acc-1001", ToAccountID: "acc-missing", Amount: 10},
	)
	eng.loans = append(eng.loans, LoanApplication{ID: "loan-noacc", TargetAccount: "acc-missing", Principal: 100})
	eng.mu.Unlock()
	_, _ = workflow.Default.Start(ctx, "wire_approval", WireWorkflowInput{WireID: "wire-nosrc"})
	_, _ = workflow.Default.Start(ctx, "wire_approval", WireWorkflowInput{WireID: "wire-poor"})
	if _, err := eng.finalizeWireSettlement(ctx, "wire-nodst", "u-elena", "x"); err == nil {
		t.Fatal("expected missing destination account error")
	}
	if _, err := eng.finalizeLoanDecision(ctx, "loan-noacc", true, "u-elena", "x", "manager"); err == nil {
		t.Fatal("expected missing target account error")
	}

	// Queue GenerateStatementJob error branch (missing account)
	_, _ = queue.Dispatch(ctx, GenerateStatementJob{ExportID: "exp-bad", UserID: "u-alice", AccountID: "acc-missing"}, queue.OnQueue("statements"), queue.WithMaxTries(1))
	_, _ = queue.Default.ProcessNext(ctx, "statements")

	// Exercise workflow Signal error paths + fraud-down transfer error + mail outbox >20 truncation
	eng.mu.Lock()
	eng.wires = append(eng.wires,
		WireTransfer{ID: "wire-badrun-c", WorkflowRunID: "run-does-not-exist", Status: "awaiting_clerk"},
		WireTransfer{ID: "wire-badrun-m", WorkflowRunID: "run-does-not-exist", Status: "awaiting_manager"},
	)
	eng.loans = append(eng.loans,
		LoanApplication{ID: "loan-badrun-c", WorkflowRunID: "run-does-not-exist", Status: "awaiting_clerk"},
		LoanApplication{ID: "loan-badrun-m", WorkflowRunID: "run-does-not-exist", Status: "awaiting_manager"},
	)
	eng.mu.Unlock()
	marco, _ := eng.userByID("u-marco")
	_, _ = eng.ClerkReviewWire(ctx, marco, "wire-badrun-c", true, "x")
	_, _ = eng.ManagerDecideWire(ctx, elena, "wire-badrun-m", true, "x")
	_, _ = eng.ClerkUnderwriteLoan(ctx, marco, "loan-badrun-c", true, "x")
	_, _ = eng.ManagerDecideLoan(ctx, elena, "loan-badrun-m", true, "x")
	for i := 0; i < 22; i++ {
		eng.pushNotification(ctx, "u-claire", "claire@meridian.bank", "", "bulk.mail", "Notice", strings.Repeat("Long email preview body text ", 5), nil)
	}
	_ = eng.GetManagerDashboard(ctx, "u-elena")

	// Fraud down branch in CustomerTransfer
	eng.Close()
	if _, err := eng.CustomerTransfer(ctx, claire, TransferInput{
		FromAccountID: "acc-3001", ToAccountNo: "MCB-1001-CHK", Amount: 50, Memo: "fraud down",
	}); err == nil {
		t.Fatal("expected error when fraud service is closed")
	}

	// Exercise migration Down callbacks
	if _, err := eng.Migrator().Rollback(ctx, 2); err != nil {
		t.Fatalf("Rollback failed: %v", err)
	}
}
