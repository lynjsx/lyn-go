package data

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func setupFreshStore(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	SetDataDir(dir)
	t.Cleanup(func() { SetDataDir("") })
	return dir
}

func TestSeedMathAndStoreInfrastructure(t *testing.T) {
	// computeQuoteInternal & buildScheduleInternal edge cases
	flatCfg := LoanConfig{InterestRateAnnual: 12, InterestMethod: "flat", ProcessingFeePct: 1}
	qFlat := computeQuoteInternal(flatCfg, 12000, 0, -50) // termMonths < 1 clamped to 1, negative downPayment clamped to 0
	if qFlat.TermMonths != 1 || qFlat.DownPayment != 0 {
		t.Fatalf("unexpected flat quote: %+v", qFlat)
	}
	qFlatMulti := computeQuoteInternal(flatCfg, 12000, 3, 500)
	schedFlat := buildScheduleInternal(qFlatMulti, "invalid-date")
	if len(schedFlat) != 3 {
		t.Fatalf("expected 3 flat schedule rows, got %d", len(schedFlat))
	}

	// Diminishing with 0% interest
	zeroCfg := LoanConfig{InterestRateAnnual: 0, InterestMethod: "diminishing", ProcessingFeePct: 0}
	qZero := computeQuoteInternal(zeroCfg, 6000, 3, 0)
	if qZero.MonthlyPayment != 2000 || qZero.TotalInterest != 0 {
		t.Fatalf("unexpected 0%% quote: %+v", qZero)
	}

	// Diminishing schedule where prin > remPrincipal
	bigPmtQuote := LoanQuote{
		Principal:          100,
		TermMonths:         3,
		InterestRateAnnual: 12,
		InterestMethod:     "diminishing",
		MonthlyPayment:     80,
	}
	schedDim := buildScheduleInternal(bigPmtQuote, "2026-01-01")
	if len(schedDim) != 3 || schedDim[1].Principal > 100 {
		t.Fatalf("unexpected diminishing clamp schedule: %+v", schedDim)
	}

	// resolveDataDir branches: override, COOP_DATA_DIR env, default "data"
	SetDataDir("")
	t.Setenv("COOP_DATA_DIR", "/tmp/custom-coop-dir")
	if got := resolveDataDir(); got != "/tmp/custom-coop-dir" {
		t.Fatalf("expected env data dir, got %q", got)
	}
	t.Setenv("COOP_DATA_DIR", "")
	if got := resolveDataDir(); got != "data" {
		t.Fatalf("expected default data dir, got %q", got)
	}

	// Reload from persisted coop-db.json with null Sessions map
	dir := setupFreshStore(t)
	_ = GetCoopBalanceSheet() // seeds and writes coop-db.json
	dbPath := filepath.Join(dir, "coop-db.json")
	raw, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("expected coop-db.json: %v", err)
	}
	var loaded dbFile
	if err := json.Unmarshal(raw, &loaded); err != nil {
		t.Fatalf("unmarshal db: %v", err)
	}
	loaded.Sessions = nil
	b, _ := json.Marshal(loaded)
	if err := os.WriteFile(dbPath, b, 0o644); err != nil {
		t.Fatal(err)
	}
	SetDataDir(dir) // clears cached so loadLocked reads from disk
	if _, ok := GetMemberByEmail("elena@coop.local"); !ok {
		t.Fatal("expected reload from disk to find Elena")
	}

	// appendAudit truncation > 200 & directorQuorum < 2 & containsInt
	storeMu.Lock()
	d := loadLocked()
	for i := 0; i < 205; i++ {
		appendAudit(d, "Tester", "PING", "T", "detail")
	}
	if len(d.AuditLogs) != 200 {
		storeMu.Unlock()
		t.Fatalf("expected audit logs capped at 200, got %d", len(d.AuditLogs))
	}
	// Temporarily reduce directors to 1 so directorQuorum clamps to 2
	for i := range d.Members {
		if d.Members[i].ID != 1 {
			d.Members[i].IsDirector = false
		}
	}
	if q := directorQuorum(d); q != 2 {
		storeMu.Unlock()
		t.Fatalf("expected quorum floor 2, got %d", q)
	}
	storeMu.Unlock()

	if !containsInt([]int{1, 2, 3}, 2) || containsInt([]int{1, 2, 3}, 9) {
		t.Fatal("containsInt returned unexpected result")
	}
}

func TestAuthSessionsAndViews(t *testing.T) {
	setupFreshStore(t)

	// AuthenticateUser errors: unknown, bad password, pending redirect, rejected error
	if r := AuthenticateUser("missing@coop.local", "coop1234"); r.OK {
		t.Fatal("expected unknown email failure")
	}
	if r := AuthenticateUser("elena@coop.local", "wrongpass"); r.OK {
		t.Fatal("expected wrong password failure")
	}
	if r := AuthenticateUser("lia@coop.local", "coop1234"); !r.OK || r.Redirect != "/pending" {
		t.Fatalf("expected pending redirect for Lia, got %+v", r)
	}

	// QuickDemoLogin: missing, active, pending
	if r := QuickDemoLogin("nobody@coop.local"); r.OK {
		t.Fatal("expected QuickDemoLogin missing error")
	}
	qActive := QuickDemoLogin("carla@coop.local")
	if !qActive.OK || qActive.Redirect != "/" {
		t.Fatalf("expected active quick login, got %+v", qActive)
	}
	if r := QuickDemoLogin("lia@coop.local"); !r.OK || r.Redirect != "/pending" {
		t.Fatalf("expected pending quick login, got %+v", r)
	}

	// LogoutSession empty + valid
	LogoutSession("")
	LogoutSession(qActive.SID)
	if _, ok := GetMemberBySession(qActive.SID); ok {
		t.Fatal("expected logged out session to fail")
	}
	if _, ok := GetMemberBySession(""); ok {
		t.Fatal("expected empty sid to fail")
	}
	if _, ok := GetMemberBySession("unknown-sid"); ok {
		t.Fatal("expected unknown sid to fail")
	}
	// Session pointing to deleted member
	storeMu.Lock()
	d := loadLocked()
	d.Sessions["orphan-sid"] = SessionRecord{MemberID: 99999}
	storeMu.Unlock()
	if _, ok := GetMemberBySession("orphan-sid"); ok {
		t.Fatal("expected orphan session to return false")
	}

	// GetMemberByEmail missing
	if _, ok := GetMemberByEmail("nope@coop.local"); ok {
		t.Fatal("expected missing email to return false")
	}

	// SignupMember validations
	if r := SignupMember("", "a@b.com", "", "", "", 1000, "pass123"); r.OK {
		t.Fatal("expected blank name error")
	}
	if r := SignupMember("Bob", "notanemail", "", "", "", 1000, "pass123"); r.OK {
		t.Fatal("expected invalid email error")
	}
	if r := SignupMember("Bob", "bob@coop.local", "", "", "", 1000, "123"); r.OK {
		t.Fatal("expected short password error")
	}
	if r := SignupMember("Bob", "bob@coop.local", "", "", "", 100, "1234"); r.OK {
		t.Fatal("expected min pledge error")
	}
	if r := SignupMember("Elena", "elena@coop.local", "", "", "", 1000, "1234"); r.OK {
		t.Fatal("expected duplicate email error")
	}
	// Reject Lia then attempt login -> rejected status error
	if r := ApproveMemberSignup(2, 7, "reject"); !r.OK {
		t.Fatalf("expected reject Lia ok, got %+v", r)
	}
	if r := AuthenticateUser("lia@coop.local", "coop1234"); r.OK {
		t.Fatal("expected rejected member login failure")
	}

	// NavBadges, Dashboard, BalanceView, BalanceSheet, LedgerRows
	// Place a store order so PendingOrders > 0 and add >8 txns for Carla to exercise slice cap
	PlaceStoreOrder(3, []CartItem{{ProductID: 6, Qty: 1}}, "cash_pickup", "pickup", "", 0, 0, nil)
	for i := 0; i < 10; i++ {
		DepositSavings(3, 3, "regular_savings", 100, "")
	}
	badges := GetNavBadges(3)
	if badges.PendingCoMaker == 0 || badges.PendingBoard == 0 || badges.PendingOrders == 0 {
		t.Fatalf("unexpected nav badges: %+v", badges)
	}
	if dash := GetDashboardData(9999); dash.Member.ID != 0 {
		t.Fatal("expected empty dashboard for missing member")
	}
	dash3 := GetDashboardData(3)
	if dash3.Member.ID != 3 || len(dash3.RecentTxns) != 8 || dash3.LoanBalance <= 0 || dash3.PendingCoMakerCount == 0 {
		t.Fatalf("unexpected dashboard for member 3: %+v", dash3)
	}
	dash2 := GetDashboardData(2)
	if dash2.CoMakerExposure <= 0 {
		t.Fatalf("expected co-maker exposure for member 2, got %+v", dash2)
	}
	if _, ok := GetMemberBalanceView(9999); ok {
		t.Fatal("expected false for missing member balance view")
	}
	bv3, ok := GetMemberBalanceView(3)
	if !ok || len(bv3.ActiveLoans) == 0 || len(bv3.Transactions) == 0 {
		t.Fatalf("unexpected balance view for member 3: %+v", bv3)
	}
	bv2, ok := GetMemberBalanceView(2)
	if !ok || bv2.CoMakerLiability <= 0 {
		t.Fatalf("unexpected balance view for member 2: %+v", bv2)
	}
	if sheet := GetCoopBalanceSheet(); sheet.TotalAssets <= 0 || sheet.PettyCashSpent <= 0 {
		t.Fatalf("unexpected balance sheet: %+v", sheet)
	}
	if rows := GetMemberLedgerRows(3); len(rows) < 8 {
		t.Fatalf("expected ledger rows for member 3, got %d", len(rows))
	}
}

func TestSavingsDepositWithdrawTransferAndDividends(t *testing.T) {
	setupFreshStore(t)

	// GetSavingsPageData missing member
	if sp := GetSavingsPageData(9999); sp.Member.ID != 0 {
		t.Fatal("expected empty savings page data for unknown member")
	}

	// DepositSavings errors & all account types
	if r := DepositSavings(9999, 3, "regular_savings", 500, ""); r.OK {
		t.Fatal("expected inactive/missing actor error")
	}
	if r := DepositSavings(7, 3, "regular_savings", 500, ""); r.OK {
		t.Fatal("expected pending actor error")
	}
	if r := DepositSavings(2, 9999, "regular_savings", 500, ""); r.OK {
		t.Fatal("expected missing target error")
	}
	if r := DepositSavings(2, 7, "regular_savings", 500, ""); r.OK {
		t.Fatal("expected pending target error")
	}
	if r := DepositSavings(2, 3, "regular_savings", 50, ""); r.OK {
		t.Fatal("expected min deposit error")
	}
	if r := DepositSavings(2, 3, "unknown_acct", 500, ""); r.OK {
		t.Fatal("expected invalid account type error")
	}
	// Non-staff member trying to deposit for another member deposits into own account
	if r := DepositSavings(3, 1, "share_capital", 200, ""); !r.OK {
		t.Fatalf("expected non-staff share_capital deposit ok, got %s", r.Error)
	}
	if r := DepositSavings(2, 3, "time_deposit", 300, "TD topup"); !r.OK {
		t.Fatalf("expected time_deposit ok, got %s", r.Error)
	}

	// Generate >30 txns for member 3 to exercise truncation in getSavingsPageDataLocked
	for i := 0; i < 30; i++ {
		if r := DepositSavings(3, 3, "regular_savings", 100, ""); !r.OK {
			t.Fatalf("loop deposit failed: %s", r.Error)
		}
	}
	if sp := GetSavingsPageData(3); len(sp.Transactions) != 30 {
		t.Fatalf("expected 30 capped transactions, got %d", len(sp.Transactions))
	}

	// WithdrawSavings errors & all account types
	if r := WithdrawSavings(9999, "regular_savings", 500, ""); r.OK {
		t.Fatal("expected unknown member withdraw error")
	}
	if r := WithdrawSavings(3, "regular_savings", 50, ""); r.OK {
		t.Fatal("expected min withdraw error")
	}
	if r := WithdrawSavings(3, "regular_savings", 999999, ""); r.OK {
		t.Fatal("expected insufficient regular savings error")
	}
	if r := WithdrawSavings(3, "time_deposit", 999999, ""); r.OK {
		t.Fatal("expected insufficient time deposit error")
	}
	if r := WithdrawSavings(3, "share_capital", 999999, ""); r.OK {
		t.Fatal("expected CBU lock error")
	}
	if r := WithdrawSavings(3, "bogus", 500, ""); r.OK {
		t.Fatal("expected invalid withdraw account error")
	}
	if r := WithdrawSavings(3, "regular_savings", 200, ""); !r.OK {
		t.Fatalf("withdraw regular_savings failed: %s", r.Error)
	}
	if r := WithdrawSavings(3, "time_deposit", 200, "TD wdr"); !r.OK {
		t.Fatalf("withdraw time_deposit failed: %s", r.Error)
	}
	if r := WithdrawSavings(3, "share_capital", 200, "CBU wdr"); !r.OK {
		t.Fatalf("withdraw share_capital failed: %s", r.Error)
	}

	// TransferSavings errors & all from/to combinations
	if r := TransferSavings(9999, "regular_savings", "share_capital", 500); r.OK {
		t.Fatal("expected unknown member transfer error")
	}
	if r := TransferSavings(3, "regular_savings", "regular_savings", 500); r.OK {
		t.Fatal("expected same account transfer error")
	}
	if r := TransferSavings(3, "regular_savings", "share_capital", 50); r.OK {
		t.Fatal("expected min transfer error")
	}
	if r := TransferSavings(3, "regular_savings", "share_capital", 999999); r.OK {
		t.Fatal("expected insufficient regular_savings transfer error")
	}
	if r := TransferSavings(3, "time_deposit", "share_capital", 999999); r.OK {
		t.Fatal("expected insufficient time_deposit transfer error")
	}
	if r := TransferSavings(3, "share_capital", "regular_savings", 999999); r.OK {
		t.Fatal("expected CBU lock transfer error")
	}
	if r := TransferSavings(3, "bogus", "regular_savings", 500); r.OK {
		t.Fatal("expected invalid source account error")
	}
	if r := TransferSavings(3, "regular_savings", "bogus", 500); r.OK {
		t.Fatal("expected invalid dest account error")
	}
	if r := TransferSavings(3, "time_deposit", "regular_savings", 200); !r.OK {
		t.Fatalf("td->reg transfer failed: %s", r.Error)
	}
	if r := TransferSavings(3, "share_capital", "time_deposit", 200); !r.OK {
		t.Fatalf("cbu->td transfer failed: %s", r.Error)
	}

	// DistributeDividends errors
	if r := DistributeDividends(3, 1.0, 2.0); r.OK {
		t.Fatal("expected non-staff dividend error")
	}
	if r := DistributeDividends(4, 0, 0); r.OK {
		t.Fatal("expected zero dividend rate error")
	}
	if r := DistributeDividends(4, -1, 2.0); r.OK {
		t.Fatal("expected negative dividend rate error")
	}
}

func TestLoansCoMakersRepaymentsAndApplianceDelivery(t *testing.T) {
	setupFreshStore(t)

	// PreviewLoanQuote unknown config
	if q := PreviewLoanQuote(9999, 10000, 6, 0); q.HasQuote {
		t.Fatal("expected HasQuote=false for unknown config")
	}
	// GetLoanPageData unknown member + nil BoardVotes/Schedule normalization
	if lp := GetLoanPageData(9999); lp.Member.ID != 0 {
		t.Fatal("expected empty LoanPageData for unknown member")
	}
	storeMu.Lock()
	d := loadLocked()
	d.Loans[0].BoardVotes = nil
	d.Loans[1].Schedule = nil
	storeMu.Unlock()
	_ = GetLoanPageData(3)
	_ = GetLoanPageData(5)

	// ApplyForLoan validation errors
	if r := ApplyForLoan(9999, 1, 0, 10000, 6, 0, "x", []int{2, 4}); r.OK {
		t.Fatal("expected inactive/missing member error")
	}
	if r := ApplyForLoan(3, 9999, 0, 10000, 6, 0, "x", []int{2, 4}); r.OK {
		t.Fatal("expected unknown config error")
	}
	if r := ApplyForLoan(3, 1, 0, 100, 6, 0, "x", []int{2, 4}); r.OK {
		t.Fatal("expected min amount error")
	}
	if r := ApplyForLoan(3, 1, 0, 999999, 6, 0, "x", []int{2, 4}); r.OK {
		t.Fatal("expected max amount error")
	}
	if r := ApplyForLoan(3, 1, 0, 10000, 1, 0, "x", []int{2, 4}); r.OK {
		t.Fatal("expected min term error")
	}
	if r := ApplyForLoan(3, 1, 0, 10000, 99, 0, "x", []int{2, 4}); r.OK {
		t.Fatal("expected max term error")
	}
	// Insufficient CBU (Carla has 32000; 150000 * 0.25 = 37500)
	if r := ApplyForLoan(3, 1, 0, 150000, 12, 0, "big", []int{2, 4}); r.OK {
		t.Fatal("expected insufficient share capital error")
	}
	// Co-maker dedup (self + duplicate + pending) -> insufficient co-makers
	if r := ApplyForLoan(3, 1, 0, 10000, 6, 0, "need 2", []int{3, 2, 2, 7}); r.OK {
		t.Fatal("expected insufficient co-makers error")
	}
	// Appliance product ineligible & out of stock
	if r := ApplyForLoan(3, 3, 6, 10000, 6, 0, "", []int{2}); r.OK {
		t.Fatal("expected ineligible appliance error")
	}
	storeMu.Lock()
	findProductPtr(loadLocked(), 4).Stock = 0
	storeMu.Unlock()
	if r := ApplyForLoan(3, 3, 4, 10000, 6, 0, "", []int{2}); r.OK {
		t.Fatal("expected out of stock appliance error")
	}
	// Empty purpose on non-appliance loan
	if r := ApplyForLoan(3, 2, 0, 10000, 6, 0, "   ", []int{2}); r.OK {
		t.Fatal("expected empty purpose error")
	}
	// Appliance loan with empty purpose auto-fills purpose
	if r := ApplyForLoan(3, 3, 1, 15000, 6, 2000, "", []int{2}); !r.OK {
		t.Fatalf("expected appliance loan apply ok, got %s", r.Error)
	}
	// Loan with 0 required co-makers goes directly to pending_staff
	zeroCMCfg := SaveLoanConfig(2, LoanConfig{
		Code: "FAST", Name: "Fast Cash", InterestRateAnnual: 6, InterestMethod: "flat",
		MinAmount: 1000, MaxAmount: 20000, MinTermMonths: 1, MaxTermMonths: 6,
		RequiredCoMakers: 0, MinShareCapitalRatio: 0, BoardApprovalAbove: 10000, Active: true,
	})
	if !zeroCMCfg.OK {
		t.Fatalf("SaveLoanConfig FAST failed: %s", zeroCMCfg.Error)
	}
	var fastCfgID int
	for _, c := range zeroCMCfg.Data.LoanConfigs {
		if c.Code == "FAST" {
			fastCfgID = c.ID
		}
	}
	if r := ApplyForLoan(3, fastCfgID, 0, 15000, 3, 0, "Fast cash", nil); !r.OK {
		t.Fatalf("zero-comaker apply failed: %s", r.Error)
	}

	// RespondCoMaker: errors, multi-comaker partial accept, and decline rejecting loan
	if r := RespondCoMaker(9999, 3, "accept", ""); r.OK {
		t.Fatal("expected inactive/missing member error")
	}
	if r := RespondCoMaker(2, 9999, "accept", ""); r.OK {
		t.Fatal("expected missing co-maker request error")
	}
	if r := RespondCoMaker(2, 1, "accept", ""); r.OK {
		t.Fatal("expected already answered co-maker error")
	}
	if r := RespondCoMaker(3, 3, "maybe", ""); r.OK {
		t.Fatal("expected invalid decision error")
	}
	// Apply 2-comaker loan to test partial accept (allAccepted == false) then decline
	twoCM := ApplyForLoan(3, 1, 0, 10000, 6, 0, "Two CMs", []int{2, 4})
	if !twoCM.OK {
		t.Fatalf("two-comaker apply failed: %s", twoCM.Error)
	}
	var reqMarco, reqDavid int
	for _, cm := range GetLoanPageData(2).IncomingCoMaker {
		if cm.LoanNumber == twoCM.LoanNumber {
			reqMarco = cm.ID
		}
	}
	for _, cm := range GetLoanPageData(4).IncomingCoMaker {
		if cm.LoanNumber == twoCM.LoanNumber {
			reqDavid = cm.ID
		}
	}
	if r := RespondCoMaker(2, reqMarco, "accept", "ok"); !r.OK {
		t.Fatalf("1st co-maker accept failed: %s", r.Error)
	}
	if r := RespondCoMaker(4, reqDavid, "decline", "cannot guarantee"); !r.OK {
		t.Fatalf("2nd co-maker decline failed: %s", r.Error)
	}

	// RepayLoanInstallment: errors, cash repayment, insufficient savings, full payoff -> "paid", already paid
	if r := RepayLoanInstallment(9999, 1, "savings"); r.OK {
		t.Fatal("expected missing member repay error")
	}
	if r := RepayLoanInstallment(2, 1, "savings"); r.OK {
		t.Fatal("expected wrong member loan repay error")
	}
	if r := RepayLoanInstallment(3, 3, "savings"); r.OK {
		t.Fatal("expected non-active loan repay error")
	}
	// Cash payment on seeded loan #1 (Carla)
	if r := RepayLoanInstallment(3, 1, "cash"); !r.OK {
		t.Fatalf("cash repay failed: %s", r.Error)
	}
	// Insufficient savings error
	storeMu.Lock()
	origSav := findMemberPtr(loadLocked(), 3).RegularSavings
	findMemberPtr(loadLocked(), 3).RegularSavings = 1
	storeMu.Unlock()
	if r := RepayLoanInstallment(3, 1, "savings"); r.OK {
		t.Fatal("expected insufficient savings repay error")
	}
	storeMu.Lock()
	findMemberPtr(loadLocked(), 3).RegularSavings = origSav + 50000
	storeMu.Unlock()
	// Pay remaining 3 installments to hit loan.Status = "paid"
	for i := 0; i < 3; i++ {
		if r := RepayLoanInstallment(3, 1, "savings"); !r.OK {
			t.Fatalf("installment repay #%d failed: %s", i, r.Error)
		}
	}
	// Artificially set status back to active with all installments paid to cover idx < 0 branch
	storeMu.Lock()
	findLoanPtr(loadLocked(), 1).Status = "active"
	storeMu.Unlock()
	if r := RepayLoanInstallment(3, 1, "cash"); r.OK {
		t.Fatal("expected all installments already paid error")
	}

	// MarkApplianceDelivered: non-staff, non-appliance, and valid with linked OrderID
	if r := MarkApplianceDelivered(3, 2); r.OK {
		t.Fatal("expected non-staff delivery error")
	}
	if r := MarkApplianceDelivered(2, 1); r.OK {
		t.Fatal("expected non-appliance loan error")
	}
	if r := MarkApplianceDelivered(2, 2); !r.OK {
		t.Fatalf("expected appliance delivery ok, got %s", r.Error)
	}
}

func TestStoreCheckoutAndOrderStatus(t *testing.T) {
	setupFreshStore(t)

	if sd := GetStoreData(9999); sd.Member.ID != 0 {
		t.Fatal("expected empty store data for unknown member")
	}
	if sd := GetStoreData(3); len(sd.Products) == 0 || sd.ApplianceConfig.ID == 0 {
		t.Fatalf("unexpected store data: %+v", sd)
	}

	// PlaceStoreOrder error paths
	if r := PlaceStoreOrder(9999, []CartItem{{ProductID: 6, Qty: 1}}, "cash_pickup", "pickup", "", 0, 0, nil); r.OK {
		t.Fatal("expected inactive member error")
	}
	if r := PlaceStoreOrder(3, nil, "cash_pickup", "pickup", "", 0, 0, nil); r.OK {
		t.Fatal("expected empty cart error")
	}
	if r := PlaceStoreOrder(3, []CartItem{{ProductID: 6, Qty: 0}}, "cash_pickup", "pickup", "", 0, 0, nil); r.OK {
		t.Fatal("expected zero-qty empty cart error")
	}
	if r := PlaceStoreOrder(3, []CartItem{{ProductID: 9999, Qty: 1}}, "cash_pickup", "pickup", "", 0, 0, nil); r.OK {
		t.Fatal("expected missing product error")
	}
	if r := PlaceStoreOrder(3, []CartItem{{ProductID: 1, Qty: 999}}, "cash_pickup", "pickup", "", 0, 0, nil); r.OK {
		t.Fatal("expected insufficient stock error")
	}
	// Insufficient savings_deduct
	if r := PlaceStoreOrder(5, []CartItem{{ProductID: 5, Qty: 1}}, "savings_deduct", "delivery", "", 0, 0, nil); r.OK {
		t.Fatal("expected insufficient savings error")
	}
	// Invalid payment method
	if r := PlaceStoreOrder(3, []CartItem{{ProductID: 6, Qty: 1}}, "crypto", "delivery", "", 0, 0, nil); r.OK {
		t.Fatal("expected invalid payment method error")
	}
	// Cash pickup with delivery + blank delivery address (uses member's address)
	ordCash := PlaceStoreOrder(3, []CartItem{{ProductID: 6, Qty: 1}}, "cash_pickup", "delivery", "", 0, 0, nil)
	if !ordCash.OK || ordCash.OrderNumber == "" {
		t.Fatalf("cash delivery order failed: %s", ordCash.Error)
	}

	// Appliance loan checkout errors: non-eligible item, missing co-maker rollback, no active appliance config, then success
	if r := PlaceStoreOrder(3, []CartItem{{ProductID: 6, Qty: 1}}, "appliance_loan", "delivery", "123 St", 12, 1000, []int{2}); r.OK {
		t.Fatal("expected ineligible appliance checkout error")
	}
	if r := PlaceStoreOrder(3, []CartItem{{ProductID: 1, Qty: 1}}, "appliance_loan", "delivery", "123 St", 12, 2490, nil); r.OK {
		t.Fatal("expected missing co-maker rollback error")
	}
	// Valid appliance loan checkout
	ordApp := PlaceStoreOrder(3, []CartItem{{ProductID: 1, Qty: 1}}, "appliance_loan", "delivery", "123 St", 12, 2490, []int{2})
	if !ordApp.OK || ordApp.LoanNumber == "" {
		t.Fatalf("valid appliance loan checkout failed: %s", ordApp.Error)
	}
	// Deactivate appliance loan config to cover appCfgID == 0
	storeMu.Lock()
	findLoanConfigPtr(loadLocked(), 3).Active = false
	storeMu.Unlock()
	if r := PlaceStoreOrder(3, []CartItem{{ProductID: 1, Qty: 1}}, "appliance_loan", "delivery", "123 St", 12, 2490, []int{2}); r.OK {
		t.Fatal("expected no active appliance config error")
	}

	// UpdateOrderStatus: non-staff, not found, valid
	if r := UpdateOrderStatus(3, 1, "completed"); r.OK {
		t.Fatal("expected non-staff order status error")
	}
	if r := UpdateOrderStatus(2, 9999, "completed"); r.OK {
		t.Fatal("expected missing order error")
	}
	if r := UpdateOrderStatus(2, 1, "completed"); !r.OK {
		t.Fatalf("UpdateOrderStatus failed: %s", r.Error)
	}
}

func TestRafflesLifecycleAndErrors(t *testing.T) {
	setupFreshStore(t)

	// GetRafflesData unknown + nil Prizes/Tickets normalization
	if rd := GetRafflesData(9999); rd.Actor.ID != 0 {
		t.Fatal("expected empty raffles data")
	}
	storeMu.Lock()
	d := loadLocked()
	d.Raffles = append(d.Raffles, RaffleCampaign{ID: 99, Title: "NilSlices", Status: "open"})
	storeMu.Unlock()
	if rd := GetRafflesData(1); len(rd.Raffles) == 0 {
		t.Fatal("expected raffles list")
	}

	// CreateRaffleCampaign errors + valid (both "Tier: Name" and plain "Name" + blank line)
	if r := CreateRaffleCampaign(3, "T", "D", "2026-12-31", "1st: Car"); r.OK {
		t.Fatal("expected non-staff raffle create error")
	}
	if r := CreateRaffleCampaign(2, "   ", "D", "2026-12-31", "1st: Car"); r.OK {
		t.Fatal("expected empty title error")
	}
	if r := CreateRaffleCampaign(2, "Holiday", "D", "2026-12-31", "   \n  "); r.OK {
		t.Fatal("expected empty prizes error")
	}
	cr := CreateRaffleCampaign(2, "Holiday Draw", "Fun", "2026-12-31", "Grand: TV\n\nRice Cooker")
	if !cr.OK {
		t.Fatalf("CreateRaffleCampaign failed: %s", cr.Error)
	}
	newCampID := cr.Data.Raffles[0].ID

	// IssueRaffleTickets errors + valid with empty reason
	if r := IssueRaffleTickets(3, newCampID, 3, 1, ""); r.OK {
		t.Fatal("expected non-staff issue error")
	}
	if r := IssueRaffleTickets(2, newCampID, 3, 0, ""); r.OK {
		t.Fatal("expected count < 1 error")
	}
	if r := IssueRaffleTickets(2, newCampID, 3, 51, ""); r.OK {
		t.Fatal("expected count > 50 error")
	}
	if r := IssueRaffleTickets(2, newCampID, 7, 1, ""); r.OK {
		t.Fatal("expected inactive target error")
	}
	if r := IssueRaffleTickets(2, 2, 3, 1, ""); r.OK {
		t.Fatal("expected completed campaign error")
	}
	if r := IssueRaffleTickets(2, newCampID, 3, 1, ""); !r.OK || r.Issued != 1 {
		t.Fatalf("IssueRaffleTickets failed: %+v", r)
	}

	// DrawRafflePrize: errors, draw 1st prize, drum exhausted on 2nd prize!
	if r := DrawRafflePrize(3, newCampID, 0); r.OK {
		t.Fatal("expected non-staff draw error")
	}
	if r := DrawRafflePrize(2, newCampID, 99); r.OK {
		t.Fatal("expected out of range prize error")
	}
	if r := DrawRafflePrize(2, newCampID, 0); !r.OK {
		t.Fatalf("1st draw failed: %s", r.Error)
	}
	if r := DrawRafflePrize(2, newCampID, 0); r.OK {
		t.Fatal("expected already drawn error")
	}
	// Only 1 ticket was issued, so 2nd prize finds 0 tickets remaining in drum
	if r := DrawRafflePrize(2, newCampID, 1); r.OK {
		t.Fatal("expected drum empty error")
	}
	// Issue 1 more ticket and draw 2nd prize -> marks campaign completed!
	IssueRaffleTickets(2, newCampID, 4, 1, "Bonus")
	if r := DrawRafflePrize(2, newCampID, 1); !r.OK {
		t.Fatalf("2nd draw failed: %s", r.Error)
	}

	// BulkIssueSavingsTickets: errors, default amount (<500), elig > 10 clamp, elig < 1 skip
	if r := BulkIssueSavingsTickets(3, 1, 10000); r.OK {
		t.Fatal("expected non-staff bulk issue error")
	}
	if r := BulkIssueSavingsTickets(2, 2, 10000); r.OK {
		t.Fatal("expected completed campaign bulk issue error")
	}
	// amountPerTicket < 500 -> defaults to 10000; Elena has 127k -> 12 -> clamped to 10!
	if r := BulkIssueSavingsTickets(2, 1, 100); !r.OK || r.TotalIssued == 0 {
		t.Fatalf("bulk issue default failed: %+v", r)
	}
	// Huge amountPerTicket -> everyone has elig < 1 -> skipped
	if r := BulkIssueSavingsTickets(2, 1, 9999999); !r.OK || r.TotalIssued != 0 {
		t.Fatalf("expected 0 issued for huge threshold, got %+v", r)
	}
}

func TestApprovalsBoardPettyCashEmployeesAndPublicAPI(t *testing.T) {
	setupFreshStore(t)

	// Approvals page data unknown + nil slices on loan
	if ap := GetApprovalsData(9999); ap.Actor.ID != 0 {
		t.Fatal("expected empty approvals data")
	}
	storeMu.Lock()
	loadLocked().Loans[0].BoardVotes = nil
	loadLocked().Loans[0].Schedule = nil
	storeMu.Unlock()
	_ = GetApprovalsData(2)

	// ApproveMemberSignup errors
	if r := ApproveMemberSignup(3, 7, "approve"); r.OK {
		t.Fatal("expected non-staff signup approve error")
	}
	if r := ApproveMemberSignup(2, 1, "approve"); r.OK {
		t.Fatal("expected non-pending member error")
	}

	// ReviewLoanStaff errors & all branches: reject w/ note, reject w/o note, approve to board, approve appliance
	if r := ReviewLoanStaff(3, 1, "approve", ""); r.OK {
		t.Fatal("expected non-staff review error")
	}
	if r := ReviewLoanStaff(2, 9999, "approve", ""); r.OK {
		t.Fatal("expected missing loan error")
	}
	if r := ReviewLoanStaff(2, 1, "approve", ""); r.OK {
		t.Fatal("expected non-pending_staff loan error")
	}

	// Create 4 loans in pending_staff via 0-comaker configs
	regZero := SaveLoanConfig(2, LoanConfig{
		Code: "RZ", Name: "Reg Zero", InterestRateAnnual: 10, InterestMethod: "diminishing",
		MinAmount: 1000, MaxAmount: 100000, MinTermMonths: 3, MaxTermMonths: 12,
		RequiredCoMakers: 0, MinShareCapitalRatio: 0, BoardApprovalAbove: 20000, Active: true,
	})
	var rzID int
	for _, c := range regZero.Data.LoanConfigs {
		if c.Code == "RZ" {
			rzID = c.ID
		}
	}
	lRej1 := ApplyForLoan(3, rzID, 0, 5000, 3, 0, "rej1", nil)
	lRej2 := ApplyForLoan(3, rzID, 0, 5000, 3, 0, "rej2", nil)
	lBoard := ApplyForLoan(3, rzID, 0, 30000, 6, 0, "toboard", nil)
	lBoardApp := ApplyForLoan(3, rzID, 1, 30000, 6, 0, "appboard", nil)
	lAppStaff := ApplyForLoan(3, rzID, 1, 15000, 6, 0, "appstaff", nil)
	if nb := GetNavBadges(3); nb.PendingApprovals == 0 {
		t.Fatalf("expected pending approvals badge > 0, got %+v", nb)
	}

	findByNo := func(no string) int {
		for _, l := range GetLoanPageData(3).MyLoans {
			if l.LoanNumber == no {
				return l.ID
			}
		}
		return 0
	}
	if r := ReviewLoanStaff(2, findByNo(lRej1.LoanNumber), "reject", "High DTI"); !r.OK {
		t.Fatalf("staff reject w/ note failed: %s", r.Error)
	}
	if r := ReviewLoanStaff(2, findByNo(lRej2.LoanNumber), "reject", ""); !r.OK {
		t.Fatalf("staff reject default note failed: %s", r.Error)
	}
	if r := ReviewLoanStaff(2, findByNo(lBoard.LoanNumber), "approve", ""); !r.OK {
		t.Fatalf("staff endorse to board failed: %s", r.Error)
	}
	if r := ReviewLoanStaff(2, findByNo(lBoardApp.LoanNumber), "approve", ""); !r.OK {
		t.Fatalf("staff endorse appliance to board failed: %s", r.Error)
	}
	appStaffID := findByNo(lAppStaff.LoanNumber)
	if r := ReviewLoanStaff(2, appStaffID, "approve", ""); !r.OK {
		t.Fatalf("staff approve appliance failed: %s", r.Error)
	}
	// Link an order to appStaffID and disburse appliance loan
	storeMu.Lock()
	findLoanPtr(loadLocked(), appStaffID).OrderID = 2
	storeMu.Unlock()
	if r := DisburseLoan(3, appStaffID); r.OK {
		t.Fatal("expected non-staff disburse error")
	}
	if r := DisburseLoan(2, 1); r.OK {
		t.Fatal("expected non-approved disburse error")
	}
	if r := DisburseLoan(2, appStaffID); !r.OK {
		t.Fatalf("appliance disburse failed: %s", r.Error)
	}
	// Disburse loan with missing borrower
	lMissingB := ApplyForLoan(3, rzID, 0, 5000, 3, 0, "ghost", nil)
	mbID := findByNo(lMissingB.LoanNumber)
	ReviewLoanStaff(2, mbID, "approve", "")
	storeMu.Lock()
	findLoanPtr(loadLocked(), mbID).MemberID = 99999
	storeMu.Unlock()
	if r := DisburseLoan(2, mbID); r.OK {
		t.Fatal("expected missing borrower disburse error")
	}

	// Board loan voting via ReviewLoanBoardForApprovals & ReviewLoanBoardForBoard
	boardLoanID := findByNo(lBoard.LoanNumber)
	boardAppID := findByNo(lBoardApp.LoanNumber)
	if r := ReviewLoanBoardForApprovals(2, boardLoanID, "approve", ""); r.OK {
		t.Fatal("expected non-director board loan vote error")
	}
	if r := ReviewLoanBoardForBoard(2, boardLoanID, "approve", ""); r.OK {
		t.Fatal("expected non-director board loan vote error (Board)")
	}
	if r := ReviewLoanBoardForApprovals(1, 1, "approve", ""); r.OK {
		t.Fatal("expected non-pending_board loan error")
	}
	// Vote reject once (non-quorum), try duplicate vote, vote reject twice (quorum -> rejected)
	if r := ReviewLoanBoardForApprovals(1, boardLoanID, "reject", "no"); !r.OK {
		t.Fatalf("1st board reject failed: %s", r.Error)
	}
	if r := ReviewLoanBoardForApprovals(1, boardLoanID, "reject", "dup"); r.OK {
		t.Fatal("expected duplicate board vote error")
	}
	if r := ReviewLoanBoardForBoard(4, boardLoanID, "reject", "agreed"); !r.OK {
		t.Fatalf("2nd board reject failed: %s", r.Error)
	}
	// Approve appliance loan via board quorum
	if r := ReviewLoanBoardForBoard(1, boardAppID, "approve", "ok"); !r.OK {
		t.Fatalf("1st board approve failed: %s", r.Error)
	}
	if r := ReviewLoanBoardForApprovals(4, boardAppID, "approve", "ok"); !r.OK {
		t.Fatalf("2nd board approve failed: %s", r.Error)
	}

	// Petty cash errors, reject, over-budget, low balance, ActionPettyCashForApprovals, nil slices
	if pc := GetPettyCashData(9999); pc.Actor.ID != 0 {
		t.Fatal("expected empty petty cash data")
	}
	if pc := GetPettyCashData(4); pc.Actor.ID != 4 {
		t.Fatal("expected petty cash data for David")
	}
	if r := CreatePettyCashVoucher(3, "P", "C", 100, "Desc", ""); r.OK {
		t.Fatal("expected non-staff voucher create error")
	}
	if r := CreatePettyCashVoucher(5, "", "C", 100, "Desc", ""); r.OK {
		t.Fatal("expected empty payee error")
	}
	if r := CreatePettyCashVoucher(5, "P", "C", 10, "Desc", ""); r.OK {
		t.Fatal("expected min amount error")
	}
	if r := ActionPettyCashVoucher(3, 3, "approve", 0, ""); r.OK {
		t.Fatal("expected non-staff action error")
	}
	if r := ActionPettyCashVoucher(4, 9999, "approve", 0, ""); r.OK {
		t.Fatal("expected missing voucher error")
	}
	if r := ActionPettyCashVoucher(4, 3, "unknown_act", 0, ""); r.OK {
		t.Fatal("expected unsupported action error")
	}
	if r := ActionPettyCashVoucher(4, 1, "approve", 0, ""); r.OK {
		t.Fatal("expected approve wrong status error")
	}
	if r := ActionPettyCashVoucher(4, 1, "reject", 0, ""); r.OK {
		t.Fatal("expected reject wrong status error")
	}
	if r := ActionPettyCashVoucher(4, 3, "disburse", 0, ""); r.OK {
		t.Fatal("expected disburse wrong status error")
	}
	if r := ActionPettyCashVoucher(4, 3, "liquidate", 100, ""); r.OK {
		t.Fatal("expected liquidate wrong status error")
	}
	// Reject seeded voucher #3 via ActionPettyCashForApprovals
	if r := ActionPettyCashForApprovals(3, 3, "reject"); r.OK {
		t.Fatal("expected non-staff approvals petty cash error")
	}
	if r := ActionPettyCashForApprovals(4, 3, "reject"); !r.OK {
		t.Fatalf("approvals petty cash reject failed: %s", r.Error)
	}
	// Over-budget liquidation & insufficient balance disbursement
	vHuge := CreatePettyCashVoucher(5, "Vendor", "Ops", 50000, "Big expense", "")
	hugeID := vHuge.Data.PettyCash.Vouchers[0].ID
	ActionPettyCashVoucher(4, hugeID, "approve", 0, "")
	if r := ActionPettyCashVoucher(4, hugeID, "disburse", 0, ""); r.OK {
		t.Fatal("expected insufficient petty cash balance error")
	}
	// Liquidate seeded disbursed voucher #2 with invalid actualSpent (>1.5x and <0)
	if r := ActionPettyCashVoucher(4, 2, "liquidate", -10, ""); r.OK {
		t.Fatal("expected negative actualSpent error")
	}
	if r := ActionPettyCashVoucher(4, 2, "liquidate", 99999, ""); r.OK {
		t.Fatal("expected over-budget actualSpent error")
	}
	// ReplenishPettyCash errors & blank note default
	if r := ReplenishPettyCash(3, 1000, ""); r.OK {
		t.Fatal("expected non-staff replenish error")
	}
	if r := ReplenishPettyCash(4, 50, ""); r.OK {
		t.Fatal("expected min replenish error")
	}
	if r := ReplenishPettyCash(4, 1000, ""); !r.OK {
		t.Fatalf("replenish default note failed: %s", r.Error)
	}
	// Cover nil Vouchers/Replenishments normalization in getPettyCashDataLocked
	storeMu.Lock()
	pcCopy := loadLocked().PettyCash
	loadLocked().PettyCash.Vouchers = nil
	loadLocked().PettyCash.Replenishments = nil
	storeMu.Unlock()
	_ = GetPettyCashData(4)
	storeMu.Lock()
	loadLocked().PettyCash = pcCopy
	storeMu.Unlock()

	// Board page data, CreateBoardResolution, VoteBoardResolution (errors, non-quorum, reject quorum)
	if bd := GetBoardData(9999); bd.Actor.ID != 0 {
		t.Fatal("expected empty board data")
	}
	storeMu.Lock()
	d := loadLocked()
	d.Loans[2].BoardVotes = nil
	d.BoardResolutions[0].Votes = nil
	storeMu.Unlock()
	if bd := GetBoardData(1); bd.Actor.ID != 1 {
		t.Fatal("expected board data for Elena")
	}
	if r := CreateBoardResolution(3, "T", "Cat", "Sum"); r.OK {
		t.Fatal("expected non-director create resolution error")
	}
	if r := CreateBoardResolution(1, "", "Cat", "Sum"); r.OK {
		t.Fatal("expected empty title resolution error")
	}
	resCreate := CreateBoardResolution(1, "New Policy", "Governance", "Adopt policy")
	if !resCreate.OK {
		t.Fatalf("CreateBoardResolution failed: %s", resCreate.Error)
	}
	resID := resCreate.Data.Resolutions[0].ID
	if r := VoteBoardResolution(3, resID, "approve", ""); r.OK {
		t.Fatal("expected non-director vote error")
	}
	if r := VoteBoardResolution(1, 9999, "approve", ""); r.OK {
		t.Fatal("expected missing resolution error")
	}
	if r := VoteBoardResolution(1, resID, "approve", ""); r.OK {
		t.Fatal("expected duplicate vote error")
	}
	// Director 4 votes reject (1 approve, 1 reject -> open), Director 6 votes reject (2 rejects -> rejected!)
	if r := VoteBoardResolution(4, resID, "reject", "no"); !r.OK {
		t.Fatalf("1st reject vote failed: %s", r.Error)
	}
	if r := VoteBoardResolution(6, resID, "reject", "no2"); !r.OK {
		t.Fatalf("2nd reject vote failed: %s", r.Error)
	}

	// Employees portal, SaveLoanConfig, SaveStoreProduct, UpdateMemberRoles
	if ep := GetEmployeesPortalData(9999); ep.Actor.ID != 0 {
		t.Fatal("expected empty employees portal data")
	}
	if ep := GetEmployeesPortalData(2); len(ep.Employees) == 0 {
		t.Fatal("expected employees list")
	}
	if r := SaveLoanConfig(3, LoanConfig{Code: "X", Name: "Y"}); r.OK {
		t.Fatal("expected non-staff save loan config error")
	}
	if r := SaveLoanConfig(2, LoanConfig{Code: "", Name: "Y"}); r.OK {
		t.Fatal("expected empty code error")
	}
	if r := SaveLoanConfig(2, LoanConfig{ID: 9999, Code: "X", Name: "Y"}); r.OK {
		t.Fatal("expected missing loan config error")
	}
	if r := SaveLoanConfig(2, LoanConfig{ID: 1, Code: "REG", Name: "Regular Updated", InterestMethod: "other", Active: false}); !r.OK {
		t.Fatalf("update loan config failed: %s", r.Error)
	}

	if r := SaveStoreProduct(3, StoreProduct{SKU: "S", Name: "P"}); r.OK {
		t.Fatal("expected non-staff save product error")
	}
	if r := SaveStoreProduct(2, StoreProduct{SKU: "", Name: "P"}); r.OK {
		t.Fatal("expected empty SKU error")
	}
	if r := SaveStoreProduct(2, StoreProduct{ID: 9999, SKU: "S", Name: "P"}); r.OK {
		t.Fatal("expected missing product error")
	}
	if r := SaveStoreProduct(2, StoreProduct{SKU: "NEW-1", Name: "New Item", MemberPrice: 100, Stock: 5}); !r.OK {
		t.Fatalf("create product failed: %s", r.Error)
	}
	if r := SaveStoreProduct(2, StoreProduct{ID: 6, SKU: "GRO-RICE-25", Name: "Updated Rice", MemberPrice: 1500, Stock: 50}); !r.OK {
		t.Fatalf("update product failed: %s", r.Error)
	}

	if r := UpdateMemberRoles(3, 5, true, "teller", 20000, false, "none"); r.OK {
		t.Fatal("expected non-director/non-manager role update error")
	}
	if r := UpdateMemberRoles(1, 7, true, "teller", 20000, false, "none"); r.OK {
		t.Fatal("expected inactive target role update error")
	}
	if r := UpdateMemberRoles(1, 5, true, "manager", 35000, true, "secretary"); !r.OK {
		t.Fatalf("promote to manager+director failed: %s", r.Error)
	}
	// Manager (5) demoting self to regular member (isEmp=false, isDir=false)
	if r := UpdateMemberRoles(5, 5, false, "", 0, false, ""); !r.OK {
		t.Fatalf("demote member roles failed: %s", r.Error)
	}

	// Public API helpers
	if sum := LoadSummary(); sum["activeMembers"] == 0 {
		t.Fatalf("unexpected summary: %+v", sum)
	}
	if cfgs := GetPublicLoanConfigs(); len(cfgs) == 0 {
		t.Fatal("expected active public loan configs")
	}
	if prods := GetPublicStoreProducts(); len(prods) == 0 {
		t.Fatal("expected public store products")
	}
	if raffs := GetPublicRaffles(); len(raffs) == 0 {
		t.Fatal("expected public raffles")
	}

	// coopAuthProvider: FindByEmail, FindByID, ListUsers (covers director, staff, member roles)
	prov := NewAuthProvider()
	if _, err := prov.FindByEmail("missing@coop.local"); err == nil {
		t.Fatal("expected FindByEmail error")
	}
	for _, em := range []string{"elena@coop.local", "marco@coop.local", "carla@coop.local"} {
		u, err := prov.FindByEmail(em)
		if err != nil || u.Email != em {
			t.Fatalf("FindByEmail(%s) failed: u=%+v err=%v", em, u, err)
		}
	}
	if _, err := prov.FindByID("9999"); err == nil {
		t.Fatal("expected FindByID error")
	}
	if u, err := prov.FindByID("1"); err != nil || u.ID != "1" {
		t.Fatalf("FindByID(1) failed: %+v %v", u, err)
	}
	if users, err := prov.ListUsers(); err != nil || len(users) < 7 {
		t.Fatalf("ListUsers failed: len=%d err=%v", len(users), err)
	}
}
