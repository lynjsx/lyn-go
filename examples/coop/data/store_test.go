package data

import (
	"testing"
)

func TestCoopStoreEndToEndWorkflows(t *testing.T) {
	SetDataDir(t.TempDir())
	defer SetDataDir("")

	// 1. Auth: demo login & password verification
	res := AuthenticateUser("elena@coop.local", "coop1234")
	if !res.OK || res.SID == "" || res.Member.ID != 1 {
		t.Fatalf("expected Elena login ok, got %+v", res)
	}
	if m, ok := GetMemberBySession(res.SID); !ok || m.Email != "elena@coop.local" || m.PasswordHashStored != "" {
		t.Fatalf("unexpected session member: %+v ok=%v", m, ok)
	}

	// 2. New member signup -> pending -> staff approves -> active + CBU credited
	su := SignupMember("Juan Dela Cruz", "juan@coop.local", "0917-000-0001", "Logistics", "Manila", 5000, "secret123")
	if !su.OK || su.Redirect != "/pending" || su.Member.Status != "pending" {
		t.Fatalf("signup failed: %+v", su)
	}
	ap := ApproveMemberSignup(2, su.Member.ID, "approve") // Marco (staff)
	if !ap.OK {
		t.Fatalf("approve member failed: %+v", ap.Error)
	}
	juan, ok := GetMemberByEmail("juan@coop.local")
	if !ok || juan.Status != "active" || juan.ShareCapital != 5000 {
		t.Fatalf("expected active Juan with 5000 CBU, got %+v", juan)
	}

	// 3. Savings deposit, transfer, dividends
	dep := DepositSavings(2, 3, "regular_savings", 2000, "Payroll deposit")
	if !dep.OK {
		t.Fatalf("deposit failed: %s", dep.Error)
	}
	tr := TransferSavings(3, "regular_savings", "share_capital", 1000)
	if !tr.OK {
		t.Fatalf("transfer failed: %s", tr.Error)
	}
	div := DistributeDividends(4, 1.5, 4.0)
	if !div.OK || div.TotalPosted <= 0 {
		t.Fatalf("dividends failed: %+v", div)
	}

	// 4. Loan application -> co-maker accept -> staff approve -> disburse -> repay
	q := PreviewLoanQuote(2, 10000, 6, 0)
	if !q.HasQuote || len(q.Schedule) != 6 || q.Quote.TotalPayable <= 10000 {
		t.Fatalf("unexpected quote: %+v", q)
	}
	app := ApplyForLoan(3, 2, 0, 10000, 6, 0, "Medical expense", []int{2})
	if !app.OK || app.LoanNumber == "" {
		t.Fatalf("loan apply failed: %+v", app.Error)
	}
	// Find co-maker request for Marco (id=2) on this loan
	marcoLoans := GetLoanPageData(2)
	var cmReqID int
	for _, r := range marcoLoans.IncomingCoMaker {
		if r.LoanNumber == app.LoanNumber && r.Status == "pending" {
			cmReqID = r.ID
		}
	}
	if cmReqID == 0 {
		t.Fatalf("expected pending co-maker request for Marco")
	}
	if cm := RespondCoMaker(2, cmReqID, "accept", "Approved"); !cm.OK {
		t.Fatalf("co-maker accept failed: %s", cm.Error)
	}
	// Find loan ID
	var loanID int
	for _, l := range GetApprovalsData(2).StaffLoanQueue {
		if l.LoanNumber == app.LoanNumber {
			loanID = l.ID
		}
	}
	if loanID == 0 {
		t.Fatalf("expected loan %s in staff queue", app.LoanNumber)
	}
	if st := ReviewLoanStaff(2, loanID, "approve", "Verified"); !st.OK {
		t.Fatalf("staff approve failed: %s", st.Error)
	}
	if disb := DisburseLoan(2, loanID); !disb.OK {
		t.Fatalf("disburse failed: %s", disb.Error)
	}
	if rep := RepayLoanInstallment(3, loanID, "savings"); !rep.OK {
		t.Fatalf("repay failed: %s", rep.Error)
	}

	// 5. Store order checkout & fulfillment
	ord := PlaceStoreOrder(3, []CartItem{{ProductID: 6, Qty: 1}}, "savings_deduct", "pickup", "", 0, 0, nil)
	if !ord.OK || ord.OrderNumber == "" {
		t.Fatalf("store order failed: %s", ord.Error)
	}

	// 6. Petty cash lifecycle: request -> approve -> disburse -> liquidate -> replenish
	pc := CreatePettyCashVoucher(5, "Bookstore", "Office Supplies", 500, "Envelopes", "EST-9")
	if !pc.OK || len(pc.Data.PettyCash.Vouchers) == 0 {
		t.Fatalf("create voucher failed: %s", pc.Error)
	}
	vid := pc.Data.PettyCash.Vouchers[0].ID
	if r := ActionPettyCashVoucher(4, vid, "approve", 0, ""); !r.OK {
		t.Fatalf("pc approve failed: %s", r.Error)
	}
	if r := ActionPettyCashVoucher(4, vid, "disburse", 0, ""); !r.OK {
		t.Fatalf("pc disburse failed: %s", r.Error)
	}
	if r := ActionPettyCashVoucher(5, vid, "liquidate", 450, "OR-99"); !r.OK {
		t.Fatalf("pc liquidate failed: %s", r.Error)
	}
	if r := ReplenishPettyCash(4, 2000, "Top-up"); !r.OK {
		t.Fatalf("pc replenish failed: %s", r.Error)
	}

	// 7. Board resolution quorum vote (Elena already voted approve on RES-2026-02; David voting approve passes it!)
	bv := VoteBoardResolution(4, 2, "approve", "Agreed")
	if !bv.OK {
		t.Fatalf("board vote failed: %s", bv.Error)
	}
	passed := false
	for _, r := range bv.Data.Resolutions {
		if r.ID == 2 && r.Status == "passed" {
			passed = true
		}
	}
	if !passed {
		t.Fatalf("expected RES-2026-02 to pass after 2nd director vote")
	}

	// 8. Raffle draw with crypto/rand
	dr := DrawRafflePrize(1, 1, 0)
	if !dr.OK || dr.WinnerTicketNo == "" {
		t.Fatalf("raffle draw failed: %+v", dr.Error)
	}
}
