package core

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/lyn-framework/lyn-go/lyn"
	"github.com/lyn-framework/lyn-go/src/auth"
	"github.com/lyn-framework/lyn-go/src/broadcast"
	"github.com/lyn-framework/lyn-go/src/cache"
	"github.com/lyn-framework/lyn-go/src/config"
	"github.com/lyn-framework/lyn-go/src/events"
	"github.com/lyn-framework/lyn-go/src/mail"
	"github.com/lyn-framework/lyn-go/src/queue"
	"github.com/lyn-framework/lyn-go/src/schedule"
	"github.com/lyn-framework/lyn-go/src/service"
	"github.com/lyn-framework/lyn-go/src/storage"
	"github.com/lyn-framework/lyn-go/src/trace"
	"github.com/lyn-framework/lyn-go/src/validate"
	"github.com/lyn-framework/lyn-go/src/workflow"
)

// ============================================================================
// CUSTOMER OPERATIONS
// ============================================================================

// PreviewTransferRisk calls the HMAC-authenticated fraud-engine microservice via src/service.
func (e *BankEngine) PreviewTransferRisk(ctx context.Context, userID string, amount float64, memo string) (RiskScore, error) {
	ctx, sp := trace.Start(ctx, "bank.preview_risk", trace.Attr("user_id", userID), trace.Attr("amount", amount))
	defer sp.End()

	kyc := "unsubmitted"
	if u, ok := e.userByID(userID); ok {
		kyc = u.KYCStatus
	}
	dailyUsed := e.DailyVelocityUsed(ctx, userID)
	res, err := service.Call[RiskScore](ctx, "fraud-engine", "fraud.ScoreTransfer", amount, memo, kyc, dailyUsed)
	if err != nil {
		sp.RecordError(err)
		return RiskScore{}, err
	}
	return res, nil
}

// DailyVelocityUsed reads the user's 24h cumulative transfer velocity from src/cache.
func (e *BankEngine) DailyVelocityUsed(ctx context.Context, userID string) float64 {
	key := "velocity:" + userID + ":" + time.Now().UTC().Format("2006-01-02")
	cents, ok, err := cache.GetValue[int64](ctx, key)
	if err != nil || !ok {
		return 0
	}
	return float64(cents) / 100.0
}

func (e *BankEngine) addDailyVelocity(ctx context.Context, userID string, amount float64) float64 {
	key := "velocity:" + userID + ":" + time.Now().UTC().Format("2006-01-02")
	next, err := cache.Increment(ctx, key, int64(math.Round(amount*100)))
	if err != nil {
		return amount
	}
	return float64(next) / 100.0
}

// CustomerTransfer validates the transfer, scores risk via the HMAC fraud-engine microservice,
// checks daily cache velocity, and either settles instantly OR starts a durable `wire_approval` workflow.
func (e *BankEngine) CustomerTransfer(ctx context.Context, actor BankUser, in TransferInput) (TransferOutcome, error) {
	ctx, sp := trace.Start(ctx, "bank.customer_transfer",
		trace.Attr("actor_id", actor.ID),
		trace.Attr("amount", in.Amount),
	)
	defer sp.End()

	if err := validate.Struct(in); err != nil {
		sp.RecordError(err)
		return TransferOutcome{}, err
	}

	dailyUsed := e.DailyVelocityUsed(ctx, actor.ID)
	if dailyUsed+in.Amount > e.DailyLimit() {
		return TransferOutcome{}, lyn.NewRpcError(
			fmt.Sprintf("Transfer exceeds 24h velocity limit ($%.2f used of $%.2f)", dailyUsed, e.DailyLimit()),
			http.StatusUnprocessableEntity,
		)
	}

	risk, err := e.PreviewTransferRisk(ctx, actor.ID, in.Amount, in.Memo)
	if err != nil {
		return TransferOutcome{}, lyn.NewRpcError("Fraud scoring service unavailable: "+err.Error(), http.StatusBadGateway)
	}

	e.mu.Lock()
	src := e.findAccountLocked(in.FromAccountID)
	if src == nil {
		e.mu.Unlock()
		return TransferOutcome{}, lyn.NewRpcError("Source account not found", http.StatusNotFound)
	}
	if src.OwnerID != actor.ID && actor.Role != RoleManager {
		e.mu.Unlock()
		return TransferOutcome{}, lyn.NewRpcError("You can only transfer from your own accounts", http.StatusForbidden)
	}
	if src.Status != "active" {
		e.mu.Unlock()
		return TransferOutcome{}, lyn.NewRpcError("Source account is frozen: "+src.FreezeReason, http.StatusForbidden)
	}
	dst := e.findAccountLocked(in.ToAccountNo)
	if dst == nil {
		e.mu.Unlock()
		return TransferOutcome{}, lyn.NewRpcError("Destination account "+in.ToAccountNo+" not found", http.StatusNotFound)
	}
	if src.ID == dst.ID {
		e.mu.Unlock()
		return TransferOutcome{}, lyn.NewRpcError("Cannot transfer to the same account", http.StatusUnprocessableEntity)
	}
	if dst.Status != "active" {
		e.mu.Unlock()
		return TransferOutcome{}, lyn.NewRpcError("Destination account is frozen", http.StatusUnprocessableEntity)
	}
	if src.Available() < in.Amount {
		e.mu.Unlock()
		return TransferOutcome{}, lyn.NewRpcError(
			fmt.Sprintf("Insufficient available funds ($%.2f available)", src.Available()),
			http.StatusUnprocessableEntity,
		)
	}

	now := time.Now().UTC().Format(time.RFC3339)

	// Escalate high-value or high-risk transfers into the durable dual-control wire workflow!
	if risk.RequiresDual {
		wire := WireTransfer{
			ID:            e.nextIDLocked("wire"),
			FromAccountID: src.ID,
			FromAccountNo: src.Number,
			ToAccountID:   dst.ID,
			ToAccountNo:   dst.Number,
			InitiatorID:   actor.ID,
			InitiatorName: actor.Name,
			RecipientName: dst.OwnerName,
			Amount:        round2(in.Amount),
			Memo:          strings.TrimSpace(in.Memo),
			RiskScore:     risk.Score,
			RiskLevel:     risk.Level,
			RiskReasons:   risk.Reasons,
			Status:        "awaiting_clerk",
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		e.wires = append([]WireTransfer{wire}, e.wires...)
		e.saveLocked()
		e.mu.Unlock()

		runState, wfErr := workflow.Default.Start(ctx, "wire_approval", WireWorkflowInput{WireID: wire.ID})
		if wfErr != nil {
			sp.RecordError(wfErr)
			return TransferOutcome{}, lyn.NewRpcError("Failed to start wire approval workflow: "+wfErr.Error(), http.StatusInternalServerError)
		}

		e.mu.Lock()
		if w := e.findWireLocked(wire.ID); w != nil {
			w.WorkflowRunID = runState.ID
			wire = *w
			e.saveLocked()
		}
		e.mu.Unlock()

		e.addDailyVelocity(ctx, actor.ID, in.Amount)
		e.recordAudit(ctx, actor.ID, actor.Role, "wire.escalated", wire.ID,
			fmt.Sprintf("Held $%.2f (%s risk, score %d) — awaiting clerk then manager sign-off", wire.Amount, risk.Level, risk.Score))
		_ = events.Dispatch(ctx, WireEscalatedEvent{Wire: wire})

		return TransferOutcome{
			Escalated:     true,
			Message:       fmt.Sprintf("Transfer escalated to Dual-Control Wire %s (Risk %d/100). Funds held pending Clerk & Manager approval.", wire.ID, risk.Score),
			Risk:          risk,
			Wire:          &wire,
			WorkflowRunID: runState.ID,
		}, nil
	}

	// Instant domestic transfer settlement
	ref := e.nextIDLocked("TRF")
	src.Balance = round2(src.Balance - in.Amount)
	dst.Balance = round2(dst.Balance + in.Amount)
	outEntry := LedgerEntry{
		ID: e.nextIDLocked("led"), AccountID: src.ID, AccountNo: src.Number, OwnerID: src.OwnerID,
		Type: "transfer_out", Amount: -round2(in.Amount), BalanceAfter: src.Balance, Reference: ref,
		Counterparty: dst.Number + " (" + dst.OwnerName + ")", Memo: strings.TrimSpace(in.Memo),
		ActorID: actor.ID, ActorRole: actor.Role, RiskScore: risk.Score, CreatedAt: now,
	}
	inEntry := LedgerEntry{
		ID: e.nextIDLocked("led"), AccountID: dst.ID, AccountNo: dst.Number, OwnerID: dst.OwnerID,
		Type: "transfer_in", Amount: round2(in.Amount), BalanceAfter: dst.Balance, Reference: ref,
		Counterparty: src.Number + " (" + src.OwnerName + ")", Memo: strings.TrimSpace(in.Memo),
		ActorID: actor.ID, ActorRole: actor.Role, RiskScore: risk.Score, CreatedAt: now,
	}
	e.ledger = append([]LedgerEntry{inEntry, outEntry}, e.ledger...)
	e.saveLocked()
	e.mu.Unlock()

	e.appendSQL(ctx, outEntry)
	e.appendSQL(ctx, inEntry)
	e.addDailyVelocity(ctx, actor.ID, in.Amount)
	e.recordAudit(ctx, actor.ID, actor.Role, "transfer.settled", ref,
		fmt.Sprintf("Instant transfer $%.2f from %s to %s (risk %d)", in.Amount, src.Number, dst.Number, risk.Score))
	_ = events.Dispatch(ctx, TransferCompletedEvent{
		Entry: outEntry, UserID: actor.ID, UserEmail: actor.Email, UserName: actor.Name,
	})

	return TransferOutcome{
		Settled: true,
		Message: fmt.Sprintf("Transfer %s settled instantly ($%.2f to %s).", ref, in.Amount, dst.Number),
		Risk:    risk,
		Entry:   &outEntry,
	}, nil
}

// ToggleCardFreeze lets a customer freeze or unfreeze their own debit card.
func (e *BankEngine) ToggleCardFreeze(ctx context.Context, actor BankUser, accountID string) (Account, error) {
	e.mu.Lock()
	acc := e.findAccountLocked(accountID)
	if acc == nil {
		e.mu.Unlock()
		return Account{}, lyn.NewRpcError("Account not found", http.StatusNotFound)
	}
	if acc.OwnerID != actor.ID && actor.Role != RoleManager {
		e.mu.Unlock()
		return Account{}, lyn.NewRpcError("Not authorized for this account", http.StatusForbidden)
	}
	acc.CardFrozen = !acc.CardFrozen
	copyAcc := *acc
	e.saveLocked()
	e.mu.Unlock()

	state := "unfrozen"
	if copyAcc.CardFrozen {
		state = "frozen"
	}
	e.recordAudit(ctx, actor.ID, actor.Role, "card."+state, copyAcc.Number, "Customer toggled debit card lock")
	return copyAcc, nil
}

// SubmitKYCDocument stores the customer's KYC document in src/storage and returns a signed URL.
func (e *BankEngine) SubmitKYCDocument(ctx context.Context, actor BankUser, in KYCSubmitInput) (KYCDocument, error) {
	ctx, sp := trace.Start(ctx, "bank.submit_kyc", trace.Attr("user_id", actor.ID))
	defer sp.End()

	if err := validate.Struct(in); err != nil {
		return KYCDocument{}, err
	}
	e.mu.Lock()
	docID := e.nextIDLocked("kyc")
	e.mu.Unlock()

	key := fmt.Sprintf("kyc/%s-%s.txt", actor.ID, docID)
	payload := fmt.Sprintf("MERIDIAN KYC PACKET\nDocID: %s\nCustomer: %s (%s)\nType: %s\nNumber: %s\nSubmitted: %s\n---\n%s\n",
		docID, actor.Name, actor.Email, in.DocType, in.DocNumber, time.Now().UTC().Format(time.RFC3339), in.Content)
	if err := e.disk.Put(ctx, key, []byte(payload)); err != nil {
		sp.RecordError(err)
		return KYCDocument{}, err
	}
	signed := storage.SignedURL("/files", key, 24*time.Hour)
	now := time.Now().UTC().Format(time.RFC3339)

	doc := KYCDocument{
		ID:          docID,
		UserID:      actor.ID,
		UserName:    actor.Name,
		DocType:     in.DocType,
		DocNumber:   strings.TrimSpace(in.DocNumber),
		StorageKey:  key,
		SignedURL:   signed,
		Status:      "pending",
		SubmittedAt: now,
	}

	e.mu.Lock()
	e.kycDocs = append([]KYCDocument{doc}, e.kycDocs...)
	for i := range e.users {
		if e.users[i].ID == actor.ID && e.users[i].KYCStatus != "verified" {
			e.users[i].KYCStatus = "pending"
		}
	}
	e.saveLocked()
	e.mu.Unlock()

	e.invalidateBranchCache(ctx)
	e.recordAudit(ctx, actor.ID, actor.Role, "kyc.submitted", doc.ID, in.DocType+" "+in.DocNumber)
	broadcast.Publish("private-clerks", "kyc.submitted", doc)
	return doc, nil
}

// ApplyForLoan validates and initiates a durable `loan_origination` workflow (Clerk -> Manager).
func (e *BankEngine) ApplyForLoan(ctx context.Context, actor BankUser, in LoanApplyInput) (LoanApplication, error) {
	ctx, sp := trace.Start(ctx, "bank.apply_loan", trace.Attr("user_id", actor.ID), trace.Attr("principal", in.Principal))
	defer sp.End()

	if err := validate.Struct(in); err != nil {
		return LoanApplication{}, err
	}

	e.mu.Lock()
	acc := e.findAccountLocked(in.TargetAccountID)
	if acc == nil || (acc.OwnerID != actor.ID && actor.Role != RoleManager) {
		e.mu.Unlock()
		return LoanApplication{}, lyn.NewRpcError("Target disbursement account not owned by applicant", http.StatusForbidden)
	}
	apr := 8.5
	if actor.KYCStatus == "verified" {
		apr = 6.9
	}
	monthly := computeMonthlyPayment(in.Principal, apr, in.TermMonths)
	now := time.Now().UTC().Format(time.RFC3339)
	loan := LoanApplication{
		ID:             e.nextIDLocked("loan"),
		ApplicantID:    actor.ID,
		ApplicantName:  actor.Name,
		TargetAccount:  acc.ID,
		Purpose:        strings.TrimSpace(in.Purpose),
		Principal:      round2(in.Principal),
		TermMonths:     in.TermMonths,
		APR:            apr,
		MonthlyPayment: monthly,
		Status:         "awaiting_clerk",
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	e.loans = append([]LoanApplication{loan}, e.loans...)
	e.saveLocked()
	e.mu.Unlock()

	runState, err := workflow.Default.Start(ctx, "loan_origination", LoanWorkflowInput{LoanID: loan.ID})
	if err != nil {
		sp.RecordError(err)
		return LoanApplication{}, err
	}

	e.mu.Lock()
	if ln := e.findLoanLocked(loan.ID); ln != nil {
		ln.WorkflowRunID = runState.ID
		loan = *ln
		e.saveLocked()
	}
	e.mu.Unlock()

	e.invalidateBranchCache(ctx)
	e.recordAudit(ctx, actor.ID, actor.Role, "loan.applied", loan.ID, fmt.Sprintf("$%.2f for %d mos (%s)", loan.Principal, loan.TermMonths, loan.Purpose))
	broadcast.Publish("private-clerks", "loan.applied", loan)
	return loan, nil
}

func computeMonthlyPayment(principal, apr float64, months int) float64 {
	if months <= 0 {
		return principal
	}
	r := (apr / 100.0) / 12.0
	if r <= 0 {
		return round2(principal / float64(months))
	}
	f := math.Pow(1+r, float64(months))
	return round2(principal * (r * f) / (f - 1))
}

// RequestStatementExport dispatches an asynchronous GenerateStatementJob on src/queue.
func (e *BankEngine) RequestStatementExport(ctx context.Context, actor BankUser, accountID string) (StatementExport, error) {
	ctx, sp := trace.Start(ctx, "bank.request_statement", trace.Attr("account_id", accountID))
	defer sp.End()

	e.mu.Lock()
	acc := e.findAccountLocked(accountID)
	if acc == nil {
		e.mu.Unlock()
		return StatementExport{}, lyn.NewRpcError("Account not found", http.StatusNotFound)
	}
	if acc.OwnerID != actor.ID && actor.Role == RoleCustomer {
		e.mu.Unlock()
		return StatementExport{}, lyn.NewRpcError("Forbidden account export", http.StatusForbidden)
	}
	exp := StatementExport{
		ID:        e.nextIDLocked("exp"),
		UserID:    actor.ID,
		AccountID: acc.ID,
		AccountNo: acc.Number,
		Status:    "queued",
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	e.exports = append([]StatementExport{exp}, e.exports...)
	e.saveLocked()
	e.mu.Unlock()

	jobID, err := queue.Dispatch(ctx, GenerateStatementJob{
		ExportID:  exp.ID,
		UserID:    actor.ID,
		AccountID: acc.ID,
	}, queue.OnQueue("statements"), queue.WithMaxTries(3))
	if err != nil {
		return StatementExport{}, err
	}

	e.mu.Lock()
	for i := range e.exports {
		if e.exports[i].ID == exp.ID {
			e.exports[i].JobID = jobID
			exp = e.exports[i]
			break
		}
	}
	e.saveLocked()
	e.mu.Unlock()

	e.recordAudit(ctx, actor.ID, actor.Role, "statement.queued", acc.Number, "Queued background CSV export job "+jobID)
	return exp, nil
}

// ============================================================================
// CLERK / TELLER OPERATIONS
// ============================================================================

// ClerkCashOperation executes an over-the-counter teller cash deposit or withdrawal.
func (e *BankEngine) ClerkCashOperation(ctx context.Context, clerk BankUser, kind string, in CashDeskInput) (LedgerEntry, error) {
	ctx, sp := trace.Start(ctx, "bank.clerk_cash_"+kind, trace.Attr("clerk_id", clerk.ID), trace.Attr("amount", in.Amount))
	defer sp.End()

	if clerk.Role != RoleClerk && clerk.Role != RoleManager {
		return LedgerEntry{}, lyn.NewRpcError("Clerk or Manager role required", http.StatusForbidden)
	}
	if err := validate.Struct(in); err != nil {
		return LedgerEntry{}, err
	}
	if kind != "deposit" && kind != "withdrawal" {
		return LedgerEntry{}, lyn.NewRpcError("Invalid cash operation kind", http.StatusBadRequest)
	}

	e.mu.Lock()
	acc := e.findAccountLocked(in.AccountID)
	if acc == nil {
		e.mu.Unlock()
		return LedgerEntry{}, lyn.NewRpcError("Account not found", http.StatusNotFound)
	}
	if acc.Status != "active" {
		e.mu.Unlock()
		return LedgerEntry{}, lyn.NewRpcError("Account is frozen: "+acc.FreezeReason, http.StatusForbidden)
	}
	delta := round2(in.Amount)
	if kind == "withdrawal" {
		if acc.Available() < in.Amount {
			e.mu.Unlock()
			return LedgerEntry{}, lyn.NewRpcError("Insufficient available funds for withdrawal", http.StatusUnprocessableEntity)
		}
		delta = -delta
	}
	acc.Balance = round2(acc.Balance + delta)
	now := time.Now().UTC().Format(time.RFC3339)
	ref := e.nextIDLocked("TLR")
	entry := LedgerEntry{
		ID: e.nextIDLocked("led"), AccountID: acc.ID, AccountNo: acc.Number, OwnerID: acc.OwnerID,
		Type: kind, Amount: delta, BalanceAfter: acc.Balance, Reference: ref,
		Counterparty: "Teller Desk (" + clerk.Name + ")", Memo: strings.TrimSpace(in.Memo),
		ActorID: clerk.ID, ActorRole: clerk.Role, RiskScore: 5, CreatedAt: now,
	}
	e.ledger = append([]LedgerEntry{entry}, e.ledger...)
	ownerID := acc.OwnerID
	e.saveLocked()
	e.mu.Unlock()

	e.appendSQL(ctx, entry)
	e.recordAudit(ctx, clerk.ID, clerk.Role, "teller."+kind, acc.Number, fmt.Sprintf("$%.2f — %s", in.Amount, in.Memo))
	owner, _ := e.userByID(ownerID)
	_ = events.Dispatch(ctx, TransferCompletedEvent{
		Entry: entry, UserID: owner.ID, UserEmail: owner.Email, UserName: owner.Name,
	})
	return entry, nil
}

// ClerkReviewKYC approves or rejects a customer KYC packet stored in src/storage.
func (e *BankEngine) ClerkReviewKYC(ctx context.Context, clerk BankUser, docID string, approved bool, note string) (KYCDocument, error) {
	if clerk.Role != RoleClerk && clerk.Role != RoleManager {
		return KYCDocument{}, lyn.NewRpcError("Clerk or Manager role required", http.StatusForbidden)
	}
	e.mu.Lock()
	var updated *KYCDocument
	for i := range e.kycDocs {
		if e.kycDocs[i].ID == docID {
			if approved {
				e.kycDocs[i].Status = "verified"
			} else {
				e.kycDocs[i].Status = "rejected"
			}
			e.kycDocs[i].ReviewerID = clerk.ID
			e.kycDocs[i].ReviewNote = strings.TrimSpace(note)
			e.kycDocs[i].ReviewedAt = time.Now().UTC().Format(time.RFC3339)
			for j := range e.users {
				if e.users[j].ID == e.kycDocs[i].UserID {
					e.users[j].KYCStatus = e.kycDocs[i].Status
				}
			}
			cp := e.kycDocs[i]
			updated = &cp
			break
		}
	}
	if updated == nil {
		e.mu.Unlock()
		return KYCDocument{}, lyn.NewRpcError("KYC document not found", http.StatusNotFound)
	}
	e.saveLocked()
	e.mu.Unlock()

	e.recordAudit(ctx, clerk.ID, clerk.Role, "kyc."+updated.Status, docID, updated.ReviewNote)
	_ = events.Dispatch(ctx, KYCReviewedEvent{Doc: *updated})
	return *updated, nil
}

// ClerkReviewWire signals the durable `wire_approval` workflow ("clerk_reviewed").
func (e *BankEngine) ClerkReviewWire(ctx context.Context, clerk BankUser, wireID string, approved bool, note string) (WireTransfer, error) {
	ctx, sp := trace.Start(ctx, "bank.clerk_review_wire", trace.Attr("wire_id", wireID), trace.Attr("approved", approved))
	defer sp.End()

	if clerk.Role != RoleClerk && clerk.Role != RoleManager {
		return WireTransfer{}, lyn.NewRpcError("Clerk or Manager role required", http.StatusForbidden)
	}
	e.mu.RLock()
	w := e.findWireLocked(wireID)
	if w == nil {
		e.mu.RUnlock()
		return WireTransfer{}, lyn.NewRpcError("Wire not found", http.StatusNotFound)
	}
	if w.Status != "awaiting_clerk" {
		e.mu.RUnlock()
		return WireTransfer{}, lyn.NewRpcError("Wire is not awaiting clerk review (status: "+w.Status+")", http.StatusConflict)
	}
	runID := w.WorkflowRunID
	e.mu.RUnlock()

	if strings.TrimSpace(note) == "" {
		if approved {
			note = "Source of funds verified by clerk"
		} else {
			note = "Rejected during clerk verification"
		}
	}
	if _, err := workflow.Default.Signal(ctx, runID, "clerk_reviewed", StageDecision{
		Approved: approved, ActorID: clerk.ID, Note: note,
	}); err != nil {
		sp.RecordError(err)
		return WireTransfer{}, err
	}

	e.mu.RLock()
	defer e.mu.RUnlock()
	if updated := e.findWireLocked(wireID); updated != nil {
		return *updated, nil
	}
	return WireTransfer{}, lyn.NewRpcError("Wire not found after signal", http.StatusInternalServerError)
}

// ClerkUnderwriteLoan signals the durable `loan_origination` workflow ("clerk_underwritten").
func (e *BankEngine) ClerkUnderwriteLoan(ctx context.Context, clerk BankUser, loanID string, approved bool, note string) (LoanApplication, error) {
	ctx, sp := trace.Start(ctx, "bank.clerk_underwrite_loan", trace.Attr("loan_id", loanID))
	defer sp.End()

	if clerk.Role != RoleClerk && clerk.Role != RoleManager {
		return LoanApplication{}, lyn.NewRpcError("Clerk or Manager role required", http.StatusForbidden)
	}
	e.mu.RLock()
	ln := e.findLoanLocked(loanID)
	if ln == nil {
		e.mu.RUnlock()
		return LoanApplication{}, lyn.NewRpcError("Loan not found", http.StatusNotFound)
	}
	if ln.Status != "awaiting_clerk" {
		e.mu.RUnlock()
		return LoanApplication{}, lyn.NewRpcError("Loan is not awaiting clerk underwriting", http.StatusConflict)
	}
	runID := ln.WorkflowRunID
	e.mu.RUnlock()

	if strings.TrimSpace(note) == "" {
		if approved {
			note = "Income & credit score verified; recommended for manager approval"
		} else {
			note = "Declined at underwriting stage"
		}
	}
	if _, err := workflow.Default.Signal(ctx, runID, "clerk_underwritten", StageDecision{
		Approved: approved, ActorID: clerk.ID, Note: note,
	}); err != nil {
		sp.RecordError(err)
		return LoanApplication{}, err
	}

	e.mu.RLock()
	defer e.mu.RUnlock()
	return *e.findLoanLocked(loanID), nil
}

// ClerkOpenAccount opens an additional checking, savings, or CD account for a customer.
func (e *BankEngine) ClerkOpenAccount(ctx context.Context, clerk BankUser, in OpenAccountInput) (Account, error) {
	if clerk.Role != RoleClerk && clerk.Role != RoleManager {
		return Account{}, lyn.NewRpcError("Clerk or Manager role required", http.StatusForbidden)
	}
	if err := validate.Struct(in); err != nil {
		return Account{}, err
	}
	owner, ok := e.userByID(in.OwnerID)
	if !ok {
		return Account{}, lyn.NewRpcError("Customer not found", http.StatusNotFound)
	}

	suffix := "CHK"
	apr := 0.5
	if in.Type == "savings" {
		suffix = "SAV"
		apr = e.SavingsAPR()
	} else if in.Type == "cd" {
		suffix = "CD"
		apr = round2(e.SavingsAPR() + 1.15)
	}

	now := time.Now().UTC().Format(time.RFC3339)
	e.mu.Lock()
	num := fmt.Sprintf("MCB-%04d-%s", 4000+e.seq+1, suffix)
	acc := Account{
		ID: e.nextIDLocked("acc"), Number: num, OwnerID: owner.ID, OwnerName: owner.Name,
		Type: in.Type, Currency: "USD", Balance: round2(in.InitialDeposit), Status: "active",
		InterestAPR: apr, CreatedAt: now,
	}
	e.accounts = append(e.accounts, acc)
	var openEntry *LedgerEntry
	if in.InitialDeposit > 0 {
		le := LedgerEntry{
			ID: e.nextIDLocked("led"), AccountID: acc.ID, AccountNo: acc.Number, OwnerID: owner.ID,
			Type: "deposit", Amount: round2(in.InitialDeposit), BalanceAfter: acc.Balance,
			Reference: e.nextIDLocked("OPEN"), Counterparty: "New Account Desk (" + clerk.Name + ")",
			Memo: "Initial funding for " + in.Type + " account", ActorID: clerk.ID, ActorRole: clerk.Role, CreatedAt: now,
		}
		e.ledger = append([]LedgerEntry{le}, e.ledger...)
		openEntry = &le
	}
	e.saveLocked()
	e.mu.Unlock()

	if openEntry != nil {
		e.appendSQL(ctx, *openEntry)
	}
	e.invalidateBranchCache(ctx)
	e.recordAudit(ctx, clerk.ID, clerk.Role, "account.open", acc.Number, fmt.Sprintf("Opened %s for %s ($%.2f)", acc.Type, owner.Name, acc.Balance))
	return acc, nil
}

// ClerkFlagTransaction opens an AML / fraud alert for Manager compliance review.
func (e *BankEngine) ClerkFlagTransaction(ctx context.Context, clerk BankUser, in FlagTransactionInput) (FraudAlert, error) {
	if clerk.Role != RoleClerk && clerk.Role != RoleManager {
		return FraudAlert{}, lyn.NewRpcError("Clerk or Manager role required", http.StatusForbidden)
	}
	if err := validate.Struct(in); err != nil {
		return FraudAlert{}, err
	}
	e.mu.Lock()
	acc := e.findAccountLocked(in.AccountID)
	if acc == nil {
		e.mu.Unlock()
		return FraudAlert{}, lyn.NewRpcError("Account not found", http.StatusNotFound)
	}
	score := 45
	if in.Severity == "high" {
		score = 88
	} else if in.Severity == "medium" {
		score = 65
	}
	now := time.Now().UTC().Format(time.RFC3339)
	alert := FraudAlert{
		ID: e.nextIDLocked("aml"), ReferenceID: strings.TrimSpace(in.Reference),
		AccountID: acc.ID, AccountNo: acc.Number, Amount: round2(in.Amount),
		RiskScore: score, Severity: in.Severity, Reason: strings.TrimSpace(in.Reason),
		ReportedBy: clerk.ID, Status: "open", CreatedAt: now, UpdatedAt: now,
	}
	e.alerts = append([]FraudAlert{alert}, e.alerts...)
	e.saveLocked()
	e.mu.Unlock()

	e.recordAudit(ctx, clerk.ID, clerk.Role, "alert.flagged", alert.ID, alert.Reason)
	_ = events.Dispatch(ctx, AlertCreatedEvent{Alert: alert})
	return alert, nil
}

// ============================================================================
// MANAGER OPERATIONS
// ============================================================================

// ManagerDecideWire completes dual-control settlement or rejection via workflow.Signal("manager_decided").
func (e *BankEngine) ManagerDecideWire(ctx context.Context, mgr BankUser, wireID string, approved bool, note string) (WireTransfer, error) {
	ctx, sp := trace.Start(ctx, "bank.manager_decide_wire", trace.Attr("wire_id", wireID), trace.Attr("approved", approved))
	defer sp.End()

	if mgr.Role != RoleManager {
		return WireTransfer{}, lyn.NewRpcError("Branch Manager role required", http.StatusForbidden)
	}
	e.mu.RLock()
	w := e.findWireLocked(wireID)
	if w == nil {
		e.mu.RUnlock()
		return WireTransfer{}, lyn.NewRpcError("Wire not found", http.StatusNotFound)
	}
	if w.Status != "awaiting_manager" {
		e.mu.RUnlock()
		return WireTransfer{}, lyn.NewRpcError("Wire is not awaiting manager approval (status: "+w.Status+")", http.StatusConflict)
	}
	runID := w.WorkflowRunID
	e.mu.RUnlock()

	if strings.TrimSpace(note) == "" {
		if approved {
			note = "Dual-control approved by Branch Manager"
		} else {
			note = "Rejected by Branch Manager"
		}
	}
	if _, err := workflow.Default.Signal(ctx, runID, "manager_decided", StageDecision{
		Approved: approved, ActorID: mgr.ID, Note: note,
	}); err != nil {
		sp.RecordError(err)
		return WireTransfer{}, err
	}

	e.mu.RLock()
	defer e.mu.RUnlock()
	return *e.findWireLocked(wireID), nil
}

// ManagerDecideLoan completes loan disbursement or decline via workflow.Signal("manager_approved").
func (e *BankEngine) ManagerDecideLoan(ctx context.Context, mgr BankUser, loanID string, approved bool, note string) (LoanApplication, error) {
	ctx, sp := trace.Start(ctx, "bank.manager_decide_loan", trace.Attr("loan_id", loanID), trace.Attr("approved", approved))
	defer sp.End()

	if mgr.Role != RoleManager {
		return LoanApplication{}, lyn.NewRpcError("Branch Manager role required", http.StatusForbidden)
	}
	e.mu.RLock()
	ln := e.findLoanLocked(loanID)
	if ln == nil {
		e.mu.RUnlock()
		return LoanApplication{}, lyn.NewRpcError("Loan not found", http.StatusNotFound)
	}
	if ln.Status != "awaiting_manager" {
		e.mu.RUnlock()
		return LoanApplication{}, lyn.NewRpcError("Loan is not awaiting manager approval", http.StatusConflict)
	}
	runID := ln.WorkflowRunID
	e.mu.RUnlock()

	if strings.TrimSpace(note) == "" {
		if approved {
			note = "Approved for immediate disbursement"
		} else {
			note = "Declined by credit committee"
		}
	}
	if _, err := workflow.Default.Signal(ctx, runID, "manager_approved", StageDecision{
		Approved: approved, ActorID: mgr.ID, Note: note,
	}); err != nil {
		sp.RecordError(err)
		return LoanApplication{}, err
	}

	e.mu.RLock()
	defer e.mu.RUnlock()
	return *e.findLoanLocked(loanID), nil
}

// ManagerSetAccountStatus freezes or unfreezes a customer account with a compliance reason.
func (e *BankEngine) ManagerSetAccountStatus(ctx context.Context, mgr BankUser, accountID string, freeze bool, reason string) (Account, error) {
	if mgr.Role != RoleManager {
		return Account{}, lyn.NewRpcError("Branch Manager role required", http.StatusForbidden)
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		if freeze {
			reason = "Compliance freeze initiated by Branch Manager"
		} else {
			reason = "Account restored to active standing"
		}
	}
	e.mu.Lock()
	acc := e.findAccountLocked(accountID)
	if acc == nil {
		e.mu.Unlock()
		return Account{}, lyn.NewRpcError("Account not found", http.StatusNotFound)
	}
	if freeze {
		acc.Status = "frozen"
		acc.FreezeReason = reason
	} else {
		acc.Status = "active"
		acc.FreezeReason = ""
	}
	cp := *acc
	e.saveLocked()
	e.mu.Unlock()

	e.recordAudit(ctx, mgr.ID, mgr.Role, "account."+cp.Status, cp.Number, reason)
	_ = events.Dispatch(ctx, AccountStatusChangedEvent{Account: cp, ActorID: mgr.ID, Reason: reason})
	return cp, nil
}

// ManagerResolveAlert marks an AML/fraud alert cleared or escalated.
func (e *BankEngine) ManagerResolveAlert(ctx context.Context, mgr BankUser, alertID, status, resolution string) (FraudAlert, error) {
	if mgr.Role != RoleManager {
		return FraudAlert{}, lyn.NewRpcError("Branch Manager role required", http.StatusForbidden)
	}
	if status != "cleared" && status != "escalated" {
		return FraudAlert{}, lyn.NewRpcError("Status must be cleared or escalated", http.StatusBadRequest)
	}
	e.mu.Lock()
	var found *FraudAlert
	for i := range e.alerts {
		if e.alerts[i].ID == alertID {
			e.alerts[i].Status = status
			e.alerts[i].Resolution = strings.TrimSpace(resolution)
			e.alerts[i].ResolvedBy = mgr.ID
			e.alerts[i].UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			cp := e.alerts[i]
			found = &cp
			break
		}
	}
	if found == nil {
		e.mu.Unlock()
		return FraudAlert{}, lyn.NewRpcError("Alert not found", http.StatusNotFound)
	}
	e.saveLocked()
	e.mu.Unlock()

	e.invalidateBranchCache(ctx)
	e.recordAudit(ctx, mgr.ID, mgr.Role, "alert."+status, alertID, found.Resolution)
	return *found, nil
}

// AccrueSavingsInterest posts daily interest across active savings & CD accounts.
func (e *BankEngine) AccrueSavingsInterest(ctx context.Context, actorID string) (int, error) {
	ctx, sp := trace.Start(ctx, "bank.accrue_interest", trace.Attr("actor_id", actorID))
	defer sp.End()

	now := time.Now().UTC().Format(time.RFC3339)
	e.mu.Lock()
	credited := 0
	var newEntries []LedgerEntry
	for i := range e.accounts {
		a := &e.accounts[i]
		if a.Status != "active" || a.Balance <= 0 || (a.Type != "savings" && a.Type != "cd") {
			continue
		}
		apr := a.InterestAPR
		if apr <= 0 {
			apr = e.SavingsAPR()
		}
		daily := round2(a.Balance * (apr / 100.0) / 365.0)
		if daily < 0.01 {
			daily = 0.01
		}
		a.Balance = round2(a.Balance + daily)
		le := LedgerEntry{
			ID: e.nextIDLocked("led"), AccountID: a.ID, AccountNo: a.Number, OwnerID: a.OwnerID,
			Type: "interest", Amount: daily, BalanceAfter: a.Balance,
			Reference: e.nextIDLocked("INT"), Counterparty: "Meridian Interest Engine",
			Memo: fmt.Sprintf("Daily interest accrual (%.2f%% APR)", apr),
			ActorID: actorID, ActorRole: "system", CreatedAt: now,
		}
		e.ledger = append([]LedgerEntry{le}, e.ledger...)
		newEntries = append(newEntries, le)
		credited++
	}
	e.interestRunsCount++
	e.saveLocked()
	e.mu.Unlock()

	for _, le := range newEntries {
		e.appendSQL(ctx, le)
	}
	e.invalidateBranchCache(ctx)
	e.recordAudit(ctx, actorID, RoleManager, "schedule.interest_accrued", "savings",
		fmt.Sprintf("Accrued daily interest across %d savings/CD accounts", credited))
	return credited, nil
}

// ManagerRunScheduledTasks triggers the 23:55 daily/hourly schedule window immediately.
func (e *BankEngine) ManagerRunScheduledTasks(ctx context.Context, mgr BankUser) (map[string]string, error) {
	if mgr.Role != RoleManager {
		return nil, lyn.NewRpcError("Branch Manager role required", http.StatusForbidden)
	}
	// RunDue at 23:55 triggers eod-savings-interest, and 00:00 triggers reconcile + tick.
	errs1 := schedule.Default.RunDue(ctx, time.Date(2026, 12, 12, 23, 55, 0, 0, time.UTC))
	errs2 := schedule.Default.RunDue(ctx, time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC))
	out := map[string]string{}
	for _, t := range schedule.Default.Tasks() {
		out[t.Name] = "ok"
	}
	for name, err := range errs1 {
		out[name] = err.Error()
	}
	for name, err := range errs2 {
		out[name] = err.Error()
	}
	return out, nil
}

// ManagerSimulateFailedJob enqueues a failing compliance job (to exercise dead-letter & RetryFailed).
func (e *BankEngine) ManagerSimulateFailedJob(ctx context.Context, mgr BankUser) (string, error) {
	if mgr.Role != RoleManager {
		return "", lyn.NewRpcError("Branch Manager role required", http.StatusForbidden)
	}
	id, err := queue.Dispatch(ctx, ComplianceScreenJob{
		ReferenceID: "DLQ-TEST-" + time.Now().Format("150405"),
		AccountID:   "acc-3001",
		Amount:      22000,
		ForceFail:   true,
	}, queue.OnQueue("compliance"), queue.WithMaxTries(1))
	if err != nil {
		return "", err
	}
	_, _ = queue.Default.ProcessNext(ctx, "compliance")
	return id, nil
}

// ManagerRetryFailedJob retries a failed dead-letter job by ID.
func (e *BankEngine) ManagerRetryFailedJob(ctx context.Context, mgr BankUser, jobID string) error {
	if mgr.Role != RoleManager {
		return lyn.NewRpcError("Branch Manager role required", http.StatusForbidden)
	}
	if err := queue.Default.Driver().RetryFailed(ctx, jobID); err != nil {
		return lyn.NewRpcError(err.Error(), http.StatusNotFound)
	}
	e.recordAudit(ctx, mgr.ID, mgr.Role, "queue.retry", jobID, "Re-queued dead-letter job")
	return nil
}

// ManagerUpdatePolicy updates bank thresholds in src/config and invalidates the branch summary cache.
func (e *BankEngine) ManagerUpdatePolicy(ctx context.Context, mgr BankUser, in BankPolicyInput) (BranchSummary, error) {
	if mgr.Role != RoleManager {
		return BranchSummary{}, lyn.NewRpcError("Branch Manager role required", http.StatusForbidden)
	}
	if err := validate.Struct(in); err != nil {
		return BranchSummary{}, err
	}
	config.Set("bank.wire_limit", round2(in.WireDualLimit))
	config.Set("bank.savings_apr", round2(in.SavingsAPR))
	e.invalidateBranchCache(ctx)
	e.recordAudit(ctx, mgr.ID, mgr.Role, "config.policy_updated", "bank",
		fmt.Sprintf("Wire dual-control limit=$%.2f, Savings APR=%.2f%%", in.WireDualLimit, in.SavingsAPR))
	return e.GetBranchSummary(ctx)
}

// ============================================================================
// READ / SNAPSHOTS (using src/cache.Remember, src/workflow, src/trace, src/mail, src/db)
// ============================================================================

// GetBranchSummary computes & caches branch KPIs using tagged src/cache.
func (e *BankEngine) GetBranchSummary(ctx context.Context) (BranchSummary, error) {
	return cache.Remember(ctx, "branch:summary", 30*time.Second, func(ctx context.Context) (BranchSummary, error) {
		e.mu.RLock()
		defer e.mu.RUnlock()
		sum := BranchSummary{
			WireDualLimit:     e.WireDualLimit(),
			SavingsAPR:        e.SavingsAPR(),
			DailyLimit:        e.DailyLimit(),
			InterestRunsCount: e.interestRunsCount,
			CachedAt:          time.Now().UTC().Format(time.RFC3339),
		}
		for _, a := range e.accounts {
			sum.TotalDeposits = round2(sum.TotalDeposits + a.Balance)
			sum.TotalHeld = round2(sum.TotalHeld + a.HeldAmount)
			if a.Status == "active" {
				sum.ActiveAccounts++
			} else {
				sum.FrozenAccounts++
			}
		}
		for _, w := range e.wires {
			if w.Status == "awaiting_clerk" || w.Status == "awaiting_manager" {
				sum.PendingWires++
			}
		}
		for _, ln := range e.loans {
			if ln.Status == "awaiting_clerk" || ln.Status == "awaiting_manager" {
				sum.PendingLoans++
			}
		}
		for _, d := range e.kycDocs {
			if d.Status == "pending" {
				sum.PendingKYC++
			}
		}
		for _, al := range e.alerts {
			if al.Status == "open" {
				sum.OpenAlerts++
			}
		}
		return sum, nil
	})
}

// GetCustomerDashboard builds the Customer portal snapshot.
func (e *BankEngine) GetCustomerDashboard(ctx context.Context, userID string) CustomerDashboard {
	u, _ := e.userByID(userID)
	e.mu.RLock()
	var myAccs []Account
	for _, a := range e.accounts {
		if a.OwnerID == userID {
			myAccs = append(myAccs, a)
		}
	}
	allAccs := append([]Account(nil), e.accounts...)
	var myLedger []LedgerEntry
	for _, le := range e.ledger {
		if le.OwnerID == userID {
			myLedger = append(myLedger, le)
			if len(myLedger) >= 40 {
				break
			}
		}
	}
	var myWires []WireTransfer
	for _, w := range e.wires {
		if w.InitiatorID == userID {
			myWires = append(myWires, w)
		}
	}
	var myLoans []LoanApplication
	for _, ln := range e.loans {
		if ln.ApplicantID == userID {
			myLoans = append(myLoans, ln)
		}
	}
	var myKYC []KYCDocument
	for _, d := range e.kycDocs {
		if d.UserID == userID {
			myKYC = append(myKYC, d)
		}
	}
	var myExports []StatementExport
	for _, ex := range e.exports {
		if ex.UserID == userID {
			myExports = append(myExports, ex)
		}
	}
	var myNotifs []NotificationItem
	for _, n := range e.notifications {
		if n.UserID == userID {
			myNotifs = append(myNotifs, n)
			if len(myNotifs) >= 15 {
				break
			}
		}
	}
	e.mu.RUnlock()

	return CustomerDashboard{
		User:              u,
		Accounts:          myAccs,
		AllAccounts:       allAccs,
		Ledger:            myLedger,
		Wires:             myWires,
		Loans:             myLoans,
		KYCDocs:           myKYC,
		Exports:           myExports,
		Notifications:     myNotifs,
		DailyVelocityUsed: e.DailyVelocityUsed(ctx, userID),
		DailyLimit:        e.DailyLimit(),
		WireDualLimit:     e.WireDualLimit(),
		SavingsAPR:        e.SavingsAPR(),
	}
}

// GetClerkDashboard builds the Clerk/Teller desk snapshot.
func (e *BankEngine) GetClerkDashboard(ctx context.Context, clerkID string) ClerkDashboard {
	u, _ := e.userByID(clerkID)
	sum, _ := e.GetBranchSummary(ctx)
	e.mu.RLock()
	var customers []BankUser
	for _, usr := range e.users {
		if usr.Role == RoleCustomer {
			customers = append(customers, usr)
		}
	}
	accs := append([]Account(nil), e.accounts...)
	var pendingKYC []KYCDocument
	for _, d := range e.kycDocs {
		if d.Status == "pending" {
			pendingKYC = append(pendingKYC, d)
		}
	}
	var clerkWires []WireTransfer
	for _, w := range e.wires {
		if w.Status == "awaiting_clerk" {
			clerkWires = append(clerkWires, w)
		}
	}
	var clerkLoans []LoanApplication
	for _, ln := range e.loans {
		if ln.Status == "awaiting_clerk" {
			clerkLoans = append(clerkLoans, ln)
		}
	}
	recent := e.ledger
	if len(recent) > 25 {
		recent = recent[:25]
	}
	recentCopy := append([]LedgerEntry(nil), recent...)
	alerts := append([]FraudAlert(nil), e.alerts...)
	e.mu.RUnlock()

	return ClerkDashboard{
		User:         u,
		Summary:      sum,
		Customers:    customers,
		Accounts:     accs,
		PendingKYC:   pendingKYC,
		ClerkWires:   clerkWires,
		ClerkLoans:   clerkLoans,
		RecentLedger: recentCopy,
		Alerts:       alerts,
	}
}

// GetManagerDashboard builds the full Branch Manager dual-control & observability console snapshot.
func (e *BankEngine) GetManagerDashboard(ctx context.Context, mgrID string) ManagerDashboard {
	u, _ := e.userByID(mgrID)
	sum, _ := e.GetBranchSummary(ctx)
	e.mu.RLock()
	users := append([]BankUser(nil), e.users...)
	accs := append([]Account(nil), e.accounts...)
	wires := append([]WireTransfer(nil), e.wires...)
	loans := append([]LoanApplication(nil), e.loans...)
	alerts := append([]FraudAlert(nil), e.alerts...)
	audit := e.audit
	if len(audit) > 40 {
		audit = audit[:40]
	}
	auditCopy := append([]AuditEntry(nil), audit...)
	e.mu.RUnlock()

	var wfViews []WorkflowRunView
	if runs, err := workflow.Default.Store.ListRuns(ctx); err == nil {
		for _, r := range runs {
			wfViews = append(wfViews, WorkflowRunView{
				ID:           r.ID,
				Name:         r.Name,
				Status:       string(r.Status),
				WaitingEvent: r.WaitingEvent,
				StepsCount:   len(r.Journal),
				UpdatedAt:    r.UpdatedAt.UTC().Format(time.RFC3339),
			})
		}
	}

	var mailViews []MailOutboxView
	for _, m := range mail.SentHistory() {
		to := strings.Join(m.To, ", ")
		prev := m.Text
		if len(prev) > 90 {
			prev = prev[:90] + "..."
		}
		mailViews = append(mailViews, MailOutboxView{
			To: to, Subject: m.Subject, Preview: prev, HasHTML: m.HTML != "",
		})
	}
	if len(mailViews) > 20 {
		mailViews = mailViews[len(mailViews)-20:]
	}

	var schedViews []ScheduleTaskView
	for _, t := range schedule.Default.Tasks() {
		last := "never"
		if !t.LastRun.IsZero() {
			last = t.LastRun.UTC().Format(time.RFC3339)
		}
		schedViews = append(schedViews, ScheduleTaskView{
			Name: t.Name, Expr: t.Expr, LastRun: last, LastError: t.LastError,
		})
	}

	var failedViews []FailedJobView
	queuedCount := 0
	if drv := queue.Default.Driver(); drv != nil {
		if pending, err := drv.Pending(ctx); err == nil {
			queuedCount = len(pending)
		}
		if failed, err := drv.Failed(ctx); err == nil {
			for _, f := range failed {
				failedViews = append(failedViews, FailedJobView{
					ID: f.ID, Queue: f.Queue, JobName: f.Name, LastError: f.Error, Attempts: f.Attempts,
				})
			}
		}
	}

	var spanViews []SpanView
	for _, sp := range trace.RecentSpans() {
		spanViews = append(spanViews, SpanView{
			TraceID: sp.TraceID, SpanID: sp.SpanID, Name: sp.Name, Kind: sp.Kind,
			Status: sp.Status, DurationMs: round2(sp.DurationMs),
		})
		if len(spanViews) >= 25 {
			break
		}
	}

	var queryViews []QueryLogView
	var tables []string
	if e.dbConn != nil {
		tables, _ = e.dbConn.Tables(ctx)
		logs := e.dbConn.QueryLog()
		start := 0
		if len(logs) > 20 {
			start = len(logs) - 20
		}
		for _, ql := range logs[start:] {
			queryViews = append(queryViews, QueryLogView{
				SQL: ql.SQL, DurationMs: round2(ql.DurationMs),
			})
		}
	}

	files, _ := e.disk.List(ctx, "")
	imp := ""
	if iu := auth.Default.ImpersonatedUser(); iu != nil {
		imp = iu.Email
	}

	return ManagerDashboard{
		User:          u,
		Impersonating: imp,
		Summary:       sum,
		Users:         users,
		Accounts:      accs,
		Wires:         wires,
		Loans:         loans,
		Alerts:        alerts,
		Audit:         auditCopy,
		Workflows:     wfViews,
		MailOutbox:    mailViews,
		ScheduleTasks: schedViews,
		FailedJobs:    failedViews,
		Traces:        spanViews,
		SQLQueries:    queryViews,
		SQLTables:     tables,
		Broadcast:     broadcast.Default.Stats(),
		StorageFiles:  files,
		QueuedCount:   queuedCount,
	}
}

// ReadSignedStorageFile verifies the HMAC signed URL query params and returns file bytes from src/storage.
func (e *BankEngine) ReadSignedStorageFile(ctx context.Context, key string, query map[string][]string) ([]byte, error) {
	if !storage.VerifySignedURL(key, query) {
		return nil, lyn.NewRpcError("Invalid or expired signed storage URL", http.StatusForbidden)
	}
	b, err := e.disk.Get(ctx, key)
	if err != nil {
		return nil, lyn.NewRpcError("Stored file not found", http.StatusNotFound)
	}
	return b, nil
}
