package data

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/auth"
)

var (
	storeMu         sync.Mutex
	cached          *dbFile
	dataDirOverride string
)

// SetDataDir sets an explicit directory for coop-db.json (primarily for tests).
func SetDataDir(dir string) {
	storeMu.Lock()
	defer storeMu.Unlock()
	dataDirOverride = dir
	cached = nil
}

func resolveDataDir() string {
	if dataDirOverride != "" {
		return dataDirOverride
	}
	if env := strings.TrimSpace(os.Getenv("COOP_DATA_DIR")); env != "" {
		return env
	}
	return "data"
}

func dbFilePath() string {
	return filepath.Join(resolveDataDir(), "coop-db.json")
}

func nowISO() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
}

func todayStr() string {
	return time.Now().UTC().Format("2006-01-02")
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func sanitizeMember(m Member) Member {
	m.PasswordHash = ""
	m.PasswordHashStored = ""
	return m
}

func loadLocked() *dbFile {
	if cached != nil {
		return cached
	}
	p := dbFilePath()
	raw, err := os.ReadFile(p)
	if err == nil && len(raw) > 0 {
		var d dbFile
		if json.Unmarshal(raw, &d) == nil && len(d.Members) > 0 {
			if d.Sessions == nil {
				d.Sessions = map[string]SessionRecord{}
			}
			cached = &d
			return cached
		}
	}
	d := createSeedData()
	cached = d
	saveLocked(d)
	return cached
}

func saveLocked(d *dbFile) {
	dir := resolveDataDir()
	_ = os.MkdirAll(dir, 0o755)
	b, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return
	}
	tmp := dbFilePath() + ".tmp"
	if os.WriteFile(tmp, b, 0o644) == nil {
		_ = os.Rename(tmp, dbFilePath())
	}
}

func findMemberPtr(d *dbFile, id int) *Member {
	for i := range d.Members {
		if d.Members[i].ID == id {
			return &d.Members[i]
		}
	}
	return nil
}

func findMemberByEmailPtr(d *dbFile, email string) *Member {
	low := strings.ToLower(strings.TrimSpace(email))
	for i := range d.Members {
		if strings.ToLower(d.Members[i].Email) == low {
			return &d.Members[i]
		}
	}
	return nil
}

func findLoanConfigPtr(d *dbFile, id int) *LoanConfig {
	for i := range d.LoanConfigs {
		if d.LoanConfigs[i].ID == id {
			return &d.LoanConfigs[i]
		}
	}
	return nil
}

func findLoanPtr(d *dbFile, id int) *Loan {
	for i := range d.Loans {
		if d.Loans[i].ID == id {
			return &d.Loans[i]
		}
	}
	return nil
}

func findProductPtr(d *dbFile, id int) *StoreProduct {
	for i := range d.StoreProducts {
		if d.StoreProducts[i].ID == id {
			return &d.StoreProducts[i]
		}
	}
	return nil
}

func appendAudit(d *dbFile, actorName, action, target, detail string) {
	id := d.NextIDs.Audit
	d.NextIDs.Audit++
	entry := AuditLog{
		ID:        id,
		ActorName: actorName,
		Action:    action,
		Target:    target,
		Detail:    detail,
		CreatedAt: nowISO(),
	}
	d.AuditLogs = append([]AuditLog{entry}, d.AuditLogs...)
	if len(d.AuditLogs) > 200 {
		d.AuditLogs = d.AuditLogs[:200]
	}
}

func appendTxn(d *dbFile, m *Member, accountType, txnType string, amount, balanceAfter float64, ref, note string) {
	id := d.NextIDs.Txn
	d.NextIDs.Txn++
	t := SavingsTxn{
		ID:           id,
		MemberID:     m.ID,
		MemberName:   m.Name,
		AccountType:  accountType,
		TxnType:      txnType,
		Amount:       round2(amount),
		BalanceAfter: round2(balanceAfter),
		Reference:    ref,
		Note:         note,
		CreatedAt:    nowISO(),
	}
	d.SavingsTxns = append([]SavingsTxn{t}, d.SavingsTxns...)
}

func isStaff(m *Member) bool {
	return m != nil && (m.IsEmployee || m.IsDirector)
}

func directorQuorum(d *dbFile) int {
	cnt := 0
	for _, m := range d.Members {
		if m.Status == "active" && m.IsDirector {
			cnt++
		}
	}
	q := int(math.Ceil(float64(cnt) / 2.0))
	if q < 2 {
		return 2
	}
	return q
}

func computeNavBadgesLocked(d *dbFile, memberID int) NavBadges {
	var b NavBadges
	for _, r := range d.CoMakerRequests {
		if r.CoMakerID == memberID && r.Status == "pending" {
			b.PendingCoMaker++
		}
	}
	for _, m := range d.Members {
		if m.Status == "pending" {
			b.PendingApprovals++
		}
	}
	for _, l := range d.Loans {
		if l.Status == "pending_staff" || l.Status == "approved" {
			b.PendingApprovals++
		}
		if l.Status == "pending_board" {
			b.PendingBoard++
		}
	}
	for _, v := range d.PettyCash.Vouchers {
		if v.Status == "requested" || v.Status == "approved" {
			b.PendingApprovals++
		}
	}
	for _, res := range d.BoardResolutions {
		if res.Status == "open" {
			b.PendingBoard++
		}
	}
	for _, o := range d.StoreOrders {
		if o.Status == "pending_fulfillment" || o.Status == "ready_for_release" {
			b.PendingOrders++
		}
	}
	return b
}

func computeBalanceSheetLocked(d *dbFile) CoopBalanceSheet {
	var s CoopBalanceSheet
	s.CashOnHand = round2(d.Treasury.CashOnHand)
	s.PettyCashBalance = round2(d.PettyCash.Balance)
	s.InterestEarned = round2(d.Treasury.InterestEarned)
	s.FeesEarned = round2(d.Treasury.FeesEarned)
	s.StoreRevenue = round2(d.Treasury.StoreRevenue)
	s.DividendsPaid = round2(d.Treasury.DividendsPaid)

	for _, m := range d.Members {
		if m.Status == "active" {
			s.ActiveMemberCount++
			s.MemberShareCapital = round2(s.MemberShareCapital + m.ShareCapital)
			s.MemberRegularSavings = round2(s.MemberRegularSavings + m.RegularSavings)
			s.MemberTimeDeposits = round2(s.MemberTimeDeposits + m.TimeDeposit)
		}
	}
	for _, l := range d.Loans {
		if l.Status == "active" {
			s.ActiveLoanCount++
			s.LoansReceivable = round2(s.LoansReceivable + l.RemainingBalance)
		}
	}
	for _, p := range d.StoreProducts {
		s.StoreInventoryValue = round2(s.StoreInventoryValue + p.MemberPrice*float64(p.Stock))
	}
	for _, v := range d.PettyCash.Vouchers {
		if v.Status == "liquidated" {
			s.PettyCashSpent = round2(s.PettyCashSpent + v.ActualSpent)
		} else if v.Status == "disbursed" {
			s.PettyCashSpent = round2(s.PettyCashSpent + v.Amount)
		}
	}
	s.TotalAssets = round2(s.CashOnHand + s.PettyCashBalance + s.LoansReceivable + s.StoreInventoryValue)
	s.TotalLiabilities = round2(s.MemberShareCapital + s.MemberRegularSavings + s.MemberTimeDeposits)
	s.NetSurplus = round2(s.InterestEarned + s.FeesEarned + s.StoreRevenue - s.PettyCashSpent - s.DividendsPaid)
	return s
}

// --- Authentication & Sessions ---

func AuthenticateUser(email, password string) AuthActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	m := findMemberByEmailPtr(d, email)
	if m == nil || !auth.VerifyPassword(password, m.PasswordHashStored) {
		return AuthActionResult{OK: false, Error: "Invalid email or password."}
	}
	if m.Status == "rejected" {
		return AuthActionResult{OK: false, Error: "Your membership application was declined."}
	}
	sid := randomHex(24)
	d.Sessions[sid] = SessionRecord{MemberID: m.ID, CreatedAt: nowISO()}
	saveLocked(d)
	redir := "/"
	if m.Status == "pending" {
		redir = "/pending"
	}
	return AuthActionResult{OK: true, SID: sid, Redirect: redir, Member: sanitizeMember(*m)}
}

func QuickDemoLogin(email string) AuthActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	m := findMemberByEmailPtr(d, email)
	if m == nil {
		return AuthActionResult{OK: false, Error: "Demo account not found."}
	}
	sid := randomHex(24)
	d.Sessions[sid] = SessionRecord{MemberID: m.ID, CreatedAt: nowISO()}
	saveLocked(d)
	redir := "/"
	if m.Status == "pending" {
		redir = "/pending"
	}
	return AuthActionResult{OK: true, SID: sid, Redirect: redir, Member: sanitizeMember(*m)}
}

func SignupMember(name, email, phone, department, address string, pledged float64, password string) AuthActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()

	name = strings.TrimSpace(name)
	email = strings.ToLower(strings.TrimSpace(email))
	if name == "" || email == "" || !strings.Contains(email, "@") {
		return AuthActionResult{OK: false, Error: "Please enter a valid full name and email address."}
	}
	if len(password) < 4 {
		return AuthActionResult{OK: false, Error: "Password must be at least 4 characters."}
	}
	if pledged < 500 {
		return AuthActionResult{OK: false, Error: "Initial Share Capital pledge must be at least ₱500."}
	}
	if findMemberByEmailPtr(d, email) != nil {
		return AuthActionResult{OK: false, Error: "An account with this email already exists."}
	}

	hash, err := auth.HashPassword(password)
	if err != nil {
		return AuthActionResult{OK: false, Error: "Failed to hash password."}
	}
	id := d.NextIDs.Member
	d.NextIDs.Member++
	m := Member{
		ID:                  id,
		MemberCode:          fmt.Sprintf("COOP-2026-%03d", id),
		Name:                name,
		Email:               email,
		PasswordHashStored:  hash,
		Phone:               strings.TrimSpace(phone),
		Department:          strings.TrimSpace(department),
		Address:             strings.TrimSpace(address),
		Status:              "pending",
		StaffRole:           "none",
		BoardRole:           "none",
		PledgedShareCapital: round2(pledged),
		CreatedAt:           nowISO(),
	}
	d.Members = append(d.Members, m)
	appendAudit(d, m.Name, "MEMBER_SIGNUP", m.MemberCode, fmt.Sprintf("Submitted application with ₱%s CBU pledge", lyn.FormatNumber(m.PledgedShareCapital, 2)))

	sid := randomHex(24)
	d.Sessions[sid] = SessionRecord{MemberID: m.ID, CreatedAt: nowISO()}
	saveLocked(d)
	return AuthActionResult{OK: true, SID: sid, Redirect: "/pending", Member: sanitizeMember(m)}
}

func GetMemberBySession(sid string) (Member, bool) {
	if sid == "" {
		return Member{}, false
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	sess, ok := d.Sessions[sid]
	if !ok {
		return Member{}, false
	}
	m := findMemberPtr(d, sess.MemberID)
	if m == nil {
		return Member{}, false
	}
	return sanitizeMember(*m), true
}

func GetMemberByEmail(email string) (Member, bool) {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	m := findMemberByEmailPtr(d, email)
	if m == nil {
		return Member{}, false
	}
	return sanitizeMember(*m), true
}

func LogoutSession(sid string) {
	if sid == "" {
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	delete(d.Sessions, sid)
	saveLocked(d)
}

func GetNavBadges(memberID int) NavBadges {
	storeMu.Lock()
	defer storeMu.Unlock()
	return computeNavBadgesLocked(loadLocked(), memberID)
}

// --- Dashboard & Balance View ---

func GetDashboardData(memberID int) DashboardData {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	m := findMemberPtr(d, memberID)
	if m == nil {
		return DashboardData{}
	}

	var loanBalance, coMakerExposure float64
	for _, l := range d.Loans {
		if l.MemberID == memberID && (l.Status == "active" || l.Status == "approved") {
			loanBalance = round2(loanBalance + l.RemainingBalance)
		}
	}
	pendingCM := make([]CoMakerRequest, 0)
	for _, r := range d.CoMakerRequests {
		if r.CoMakerID == memberID {
			if r.Status == "accepted" {
				coMakerExposure = round2(coMakerExposure + r.GuaranteedAmount)
			} else if r.Status == "pending" {
				pendingCM = append(pendingCM, r)
			}
		}
	}
	tickets := 0
	for _, rf := range d.Raffles {
		for _, t := range rf.Tickets {
			if t.MemberID == memberID {
				tickets++
			}
		}
	}
	openRes := make([]BoardResolution, 0)
	for _, res := range d.BoardResolutions {
		if res.Status == "open" {
			openRes = append(openRes, res)
		}
	}
	recentTxns := make([]SavingsTxn, 0)
	for _, t := range d.SavingsTxns {
		if t.MemberID == memberID {
			recentTxns = append(recentTxns, t)
			if len(recentTxns) >= 8 {
				break
			}
		}
	}
	recentAudit := make([]AuditLog, 0)
	for i := 0; i < len(d.AuditLogs) && i < 8; i++ {
		recentAudit = append(recentAudit, d.AuditLogs[i])
	}
	return DashboardData{
		Member:              sanitizeMember(*m),
		Badges:              computeNavBadgesLocked(d, memberID),
		LoanBalance:         loanBalance,
		CoMakerExposure:     coMakerExposure,
		PendingCoMakerCount: len(pendingCM),
		MyTicketCount:       tickets,
		PendingCoMakerList:  pendingCM,
		OpenResolutions:     openRes,
		RecentTxns:          recentTxns,
		RecentAudit:         recentAudit,
	}
}

func GetMemberBalanceView(memberID int) (BalanceViewData, bool) {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	m := findMemberPtr(d, memberID)
	if m == nil {
		return BalanceViewData{}, false
	}
	activeLoans := make([]Loan, 0)
	var totalLoan float64
	for _, l := range d.Loans {
		if l.MemberID == memberID && (l.Status == "active" || l.Status == "approved") {
			activeLoans = append(activeLoans, l)
			totalLoan = round2(totalLoan + l.RemainingBalance)
		}
	}
	var coMakerLiab float64
	for _, r := range d.CoMakerRequests {
		if r.CoMakerID == memberID && r.Status == "accepted" {
			coMakerLiab = round2(coMakerLiab + r.GuaranteedAmount)
		}
	}
	txns := make([]SavingsTxn, 0)
	for _, t := range d.SavingsTxns {
		if t.MemberID == memberID {
			txns = append(txns, t)
		}
	}
	netEq := round2(m.ShareCapital + m.RegularSavings + m.TimeDeposit - totalLoan)
	return BalanceViewData{
		Member:           sanitizeMember(*m),
		ActiveLoans:      activeLoans,
		TotalLoanBalance: totalLoan,
		NetEquity:        netEq,
		CoMakerLiability: coMakerLiab,
		Transactions:     txns,
	}, true
}

func GetCoopBalanceSheet() CoopBalanceSheet {
	storeMu.Lock()
	defer storeMu.Unlock()
	return computeBalanceSheetLocked(loadLocked())
}

func GetMemberLedgerRows(memberID int) []SavingsTxn {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	out := make([]SavingsTxn, 0)
	for _, t := range d.SavingsTxns {
		if t.MemberID == memberID {
			out = append(out, t)
		}
	}
	return out
}

// --- Savings & CBU ---

func getSavingsPageDataLocked(d *dbFile, memberID int) SavingsPageData {
	m := findMemberPtr(d, memberID)
	if m == nil {
		return SavingsPageData{}
	}
	allM := make([]Member, 0)
	for _, mem := range d.Members {
		if mem.Status == "active" {
			allM = append(allM, sanitizeMember(mem))
		}
	}
	txns := make([]SavingsTxn, 0)
	for _, t := range d.SavingsTxns {
		if t.MemberID == memberID {
			txns = append(txns, t)
			if len(txns) >= 30 {
				break
			}
		}
	}
	return SavingsPageData{
		Member:       sanitizeMember(*m),
		AllMembers:   allM,
		Transactions: txns,
	}
}

func GetSavingsPageData(memberID int) SavingsPageData {
	storeMu.Lock()
	defer storeMu.Unlock()
	return getSavingsPageDataLocked(loadLocked(), memberID)
}

func DepositSavings(actorID, targetMemberID int, accountType string, amount float64, note string) SavingsActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	actor := findMemberPtr(d, actorID)
	if actor == nil || actor.Status != "active" {
		return SavingsActionResult{OK: false, Error: "Active member required."}
	}
	if !isStaff(actor) {
		targetMemberID = actorID
	}
	target := findMemberPtr(d, targetMemberID)
	if target == nil || target.Status != "active" {
		return SavingsActionResult{OK: false, Error: "Target member not found or inactive."}
	}
	amount = round2(amount)
	if amount < 100 {
		return SavingsActionResult{OK: false, Error: "Minimum deposit is ₱100."}
	}
	var balAfter float64
	switch accountType {
	case "share_capital":
		target.ShareCapital = round2(target.ShareCapital + amount)
		balAfter = target.ShareCapital
	case "regular_savings":
		target.RegularSavings = round2(target.RegularSavings + amount)
		balAfter = target.RegularSavings
	case "time_deposit":
		target.TimeDeposit = round2(target.TimeDeposit + amount)
		balAfter = target.TimeDeposit
	default:
		return SavingsActionResult{OK: false, Error: "Invalid savings account type."}
	}
	d.Treasury.CashOnHand = round2(d.Treasury.CashOnHand + amount)
	if strings.TrimSpace(note) == "" {
		note = "Member cash deposit"
	}
	ref := fmt.Sprintf("DEP-%04d", d.NextIDs.Txn)
	appendTxn(d, target, accountType, "deposit", amount, balAfter, ref, strings.TrimSpace(note))
	appendAudit(d, actor.Name, "SAVINGS_DEPOSIT", target.MemberCode, fmt.Sprintf("Deposited ₱%s into %s", lyn.FormatNumber(amount, 2), accountType))
	saveLocked(d)
	return SavingsActionResult{OK: true, Data: getSavingsPageDataLocked(d, actorID)}
}

func WithdrawSavings(memberID int, accountType string, amount float64, note string) SavingsActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	m := findMemberPtr(d, memberID)
	if m == nil || m.Status != "active" {
		return SavingsActionResult{OK: false, Error: "Active member required."}
	}
	amount = round2(amount)
	if amount < 100 {
		return SavingsActionResult{OK: false, Error: "Minimum withdrawal is ₱100."}
	}
	var balAfter float64
	switch accountType {
	case "regular_savings":
		if m.RegularSavings < amount {
			return SavingsActionResult{OK: false, Error: "Insufficient Regular Savings balance."}
		}
		m.RegularSavings = round2(m.RegularSavings - amount)
		balAfter = m.RegularSavings
	case "time_deposit":
		if m.TimeDeposit < amount {
			return SavingsActionResult{OK: false, Error: "Insufficient Time Deposit balance."}
		}
		m.TimeDeposit = round2(m.TimeDeposit - amount)
		balAfter = m.TimeDeposit
	case "share_capital":
		if m.ShareCapital-amount < 1000 {
			return SavingsActionResult{OK: false, Error: "Minimum ₱1,000 Share Capital (CBU) must remain locked."}
		}
		m.ShareCapital = round2(m.ShareCapital - amount)
		balAfter = m.ShareCapital
	default:
		return SavingsActionResult{OK: false, Error: "Invalid account type."}
	}
	d.Treasury.CashOnHand = round2(math.Max(0, d.Treasury.CashOnHand-amount))
	if strings.TrimSpace(note) == "" {
		note = "Member withdrawal"
	}
	ref := fmt.Sprintf("WDR-%04d", d.NextIDs.Txn)
	appendTxn(d, m, accountType, "withdrawal", -amount, balAfter, ref, strings.TrimSpace(note))
	appendAudit(d, m.Name, "SAVINGS_WITHDRAW", m.MemberCode, fmt.Sprintf("Withdrew ₱%s from %s", lyn.FormatNumber(amount, 2), accountType))
	saveLocked(d)
	return SavingsActionResult{OK: true, Data: getSavingsPageDataLocked(d, memberID)}
}

func TransferSavings(memberID int, fromAcct, toAcct string, amount float64) SavingsActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	m := findMemberPtr(d, memberID)
	if m == nil || m.Status != "active" {
		return SavingsActionResult{OK: false, Error: "Active member required."}
	}
	if fromAcct == toAcct {
		return SavingsActionResult{OK: false, Error: "Source and destination accounts must differ."}
	}
	amount = round2(amount)
	if amount < 100 {
		return SavingsActionResult{OK: false, Error: "Minimum transfer amount is ₱100."}
	}
	var fromBal, toBal float64
	switch fromAcct {
	case "regular_savings":
		if m.RegularSavings < amount {
			return SavingsActionResult{OK: false, Error: "Insufficient Regular Savings balance."}
		}
		m.RegularSavings = round2(m.RegularSavings - amount)
		fromBal = m.RegularSavings
	case "time_deposit":
		if m.TimeDeposit < amount {
			return SavingsActionResult{OK: false, Error: "Insufficient Time Deposit balance."}
		}
		m.TimeDeposit = round2(m.TimeDeposit - amount)
		fromBal = m.TimeDeposit
	case "share_capital":
		if m.ShareCapital-amount < 1000 {
			return SavingsActionResult{OK: false, Error: "Minimum ₱1,000 Share Capital (CBU) must remain locked."}
		}
		m.ShareCapital = round2(m.ShareCapital - amount)
		fromBal = m.ShareCapital
	default:
		return SavingsActionResult{OK: false, Error: "Invalid source account."}
	}
	switch toAcct {
	case "share_capital":
		m.ShareCapital = round2(m.ShareCapital + amount)
		toBal = m.ShareCapital
	case "regular_savings":
		m.RegularSavings = round2(m.RegularSavings + amount)
		toBal = m.RegularSavings
	case "time_deposit":
		m.TimeDeposit = round2(m.TimeDeposit + amount)
		toBal = m.TimeDeposit
	default:
		return SavingsActionResult{OK: false, Error: "Invalid destination account."}
	}
	ref := fmt.Sprintf("TRF-%04d", d.NextIDs.Txn)
	appendTxn(d, m, fromAcct, "transfer_out", -amount, fromBal, ref, "Transfer to "+toAcct)
	appendTxn(d, m, toAcct, "transfer_in", amount, toBal, ref, "Transfer from "+fromAcct)
	appendAudit(d, m.Name, "ACCOUNT_TRANSFER", m.MemberCode, fmt.Sprintf("Transferred ₱%s from %s to %s", lyn.FormatNumber(amount, 2), fromAcct, toAcct))
	saveLocked(d)
	return SavingsActionResult{OK: true, Data: getSavingsPageDataLocked(d, memberID)}
}

func DistributeDividends(actorID int, savingsPct, cbuPct float64) SavingsActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	actor := findMemberPtr(d, actorID)
	if !isStaff(actor) {
		return SavingsActionResult{OK: false, Error: "Staff or Board authorization required."}
	}
	if savingsPct < 0 || cbuPct < 0 || (savingsPct == 0 && cbuPct == 0) {
		return SavingsActionResult{OK: false, Error: "Enter a positive interest or dividend percentage."}
	}
	var totalPosted float64
	ref := "DIV-" + strings.ReplaceAll(todayStr(), "-", "")
	for i := range d.Members {
		m := &d.Members[i]
		if m.Status != "active" {
			continue
		}
		savInt := round2(m.RegularSavings * (savingsPct / 100.0))
		if savInt > 0 {
			m.RegularSavings = round2(m.RegularSavings + savInt)
			totalPosted = round2(totalPosted + savInt)
			appendTxn(d, m, "regular_savings", "interest", savInt, m.RegularSavings, ref, fmt.Sprintf("Savings interest (%.2f%%)", savingsPct))
		}
		cbuDiv := round2(m.ShareCapital * (cbuPct / 100.0))
		if cbuDiv > 0 {
			m.RegularSavings = round2(m.RegularSavings + cbuDiv)
			totalPosted = round2(totalPosted + cbuDiv)
			appendTxn(d, m, "regular_savings", "dividend", cbuDiv, m.RegularSavings, ref, fmt.Sprintf("CBU dividend credit (%.2f%%)", cbuPct))
		}
	}
	d.Treasury.DividendsPaid = round2(d.Treasury.DividendsPaid + totalPosted)
	appendAudit(d, actor.Name, "DIVIDENDS_POSTED", ref, fmt.Sprintf("Credited ₱%s across active members", lyn.FormatNumber(totalPosted, 2)))
	saveLocked(d)
	return SavingsActionResult{OK: true, TotalPosted: totalPosted, Data: getSavingsPageDataLocked(d, actorID)}
}

// --- Loans & Co-Makers ---

func PreviewLoanQuote(configID int, principal float64, termMonths int, downPayment float64) LoanQuoteResponse {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	cfg := findLoanConfigPtr(d, configID)
	if cfg == nil {
		return LoanQuoteResponse{HasQuote: false, Schedule: []ScheduleRow{}}
	}
	q := computeQuoteInternal(*cfg, principal, termMonths, downPayment)
	sched := buildScheduleInternal(q, todayStr())
	return LoanQuoteResponse{HasQuote: true, Quote: q, Schedule: sched}
}

func getLoanPageDataLocked(d *dbFile, memberID int) LoanPageData {
	m := findMemberPtr(d, memberID)
	if m == nil {
		return LoanPageData{}
	}
	configs := append([]LoanConfig{}, d.LoanConfigs...)
	myLoans := make([]Loan, 0)
	for i := len(d.Loans) - 1; i >= 0; i-- {
		if d.Loans[i].MemberID == memberID {
			l := d.Loans[i]
			if l.BoardVotes == nil {
				l.BoardVotes = []BoardVote{}
			}
			if l.Schedule == nil {
				l.Schedule = []ScheduleRow{}
			}
			myLoans = append(myLoans, l)
		}
	}
	incoming := make([]CoMakerRequest, 0)
	details := make([]CoMakerRequest, 0)
	for i := len(d.CoMakerRequests) - 1; i >= 0; i-- {
		r := d.CoMakerRequests[i]
		if r.CoMakerID == memberID {
			incoming = append(incoming, r)
		}
		if r.BorrowerID == memberID {
			details = append(details, r)
		}
	}
	peers := make([]Member, 0)
	for _, mem := range d.Members {
		if mem.Status == "active" && mem.ID != memberID {
			peers = append(peers, sanitizeMember(mem))
		}
	}
	appliances := make([]StoreProduct, 0)
	for _, p := range d.StoreProducts {
		if p.ApplianceEligible {
			appliances = append(appliances, p)
		}
	}
	return LoanPageData{
		Member:          sanitizeMember(*m),
		Configs:         configs,
		MyLoans:         myLoans,
		IncomingCoMaker: incoming,
		CoMakerDetails:  details,
		Peers:           peers,
		Appliances:      appliances,
	}
}

func GetLoanPageData(memberID int) LoanPageData {
	storeMu.Lock()
	defer storeMu.Unlock()
	return getLoanPageDataLocked(loadLocked(), memberID)
}

func applyLoanLocked(d *dbFile, memberID, configID, applianceProductID, orderID int, principal float64, termMonths int, downPayment float64, purpose string, coMakerIDs []int) (Loan, string) {
	m := findMemberPtr(d, memberID)
	if m == nil || m.Status != "active" {
		return Loan{}, "Active member account required."
	}
	cfg := findLoanConfigPtr(d, configID)
	if cfg == nil || !cfg.Active {
		return Loan{}, "Selected loan product is unavailable."
	}
	principal = round2(principal)
	if principal < cfg.MinAmount || principal > cfg.MaxAmount {
		return Loan{}, fmt.Sprintf("Loan amount must be between ₱%s and ₱%s.", lyn.FormatNumber(cfg.MinAmount, 2), lyn.FormatNumber(cfg.MaxAmount, 2))
	}
	if termMonths < cfg.MinTermMonths || termMonths > cfg.MaxTermMonths {
		return Loan{}, fmt.Sprintf("Term must be between %d and %d months.", cfg.MinTermMonths, cfg.MaxTermMonths)
	}
	minCBU := round2(principal * cfg.MinShareCapitalRatio)
	if m.ShareCapital < minCBU {
		return Loan{}, fmt.Sprintf("Requires at least ₱%s Share Capital (you have ₱%s).", lyn.FormatNumber(minCBU, 2), lyn.FormatNumber(m.ShareCapital, 2))
	}

	// Deduplicate valid co-makers
	validCMs := make([]*Member, 0)
	seenCM := map[int]bool{}
	for _, cid := range coMakerIDs {
		if cid == memberID || seenCM[cid] {
			continue
		}
		if cm := findMemberPtr(d, cid); cm != nil && cm.Status == "active" {
			seenCM[cid] = true
			validCMs = append(validCMs, cm)
		}
	}
	if len(validCMs) < cfg.RequiredCoMakers {
		return Loan{}, fmt.Sprintf("This loan requires at least %d co-maker(s).", cfg.RequiredCoMakers)
	}

	var applianceName string
	var cashPrice float64
	if applianceProductID > 0 {
		prod := findProductPtr(d, applianceProductID)
		if prod == nil || !prod.ApplianceEligible {
			return Loan{}, "Selected appliance is not eligible."
		}
		if prod.Stock <= 0 {
			return Loan{}, "Selected appliance is out of stock."
		}
		applianceName = prod.Name
		cashPrice = prod.MemberPrice
		if strings.TrimSpace(purpose) == "" {
			purpose = "Appliance Loan: " + prod.Name
		}
	}
	if strings.TrimSpace(purpose) == "" {
		return Loan{}, "Please specify the loan purpose."
	}

	q := computeQuoteInternal(*cfg, principal, termMonths, downPayment)
	id := d.NextIDs.Loan
	d.NextIDs.Loan++
	loanNo := fmt.Sprintf("LN-2026-%04d", id)
	status := "pending_staff"
	if len(validCMs) > 0 {
		status = "awaiting_comakers"
	}
	delivStatus := ""
	if cfg.IsAppliance || applianceProductID > 0 {
		delivStatus = "pending_approval"
	}

	loan := Loan{
		ID:                 id,
		LoanNumber:         loanNo,
		MemberID:           m.ID,
		MemberName:         m.Name,
		ConfigID:           cfg.ID,
		ConfigCode:         cfg.Code,
		ConfigName:         cfg.Name,
		IsAppliance:        cfg.IsAppliance || applianceProductID > 0,
		ApplianceProductID: applianceProductID,
		ApplianceName:      applianceName,
		OrderID:            orderID,
		CashPrice:          cashPrice,
		DownPayment:        round2(math.Max(0, downPayment)),
		Principal:          q.Principal,
		TermMonths:         q.TermMonths,
		InterestRateAnnual: q.InterestRateAnnual,
		InterestMethod:     q.InterestMethod,
		ProcessingFee:      q.ProcessingFee,
		NetProceeds:        q.NetProceeds,
		MonthlyPayment:     q.MonthlyPayment,
		TotalInterest:      q.TotalInterest,
		TotalPayable:       q.TotalPayable,
		RemainingBalance:   q.TotalPayable,
		Purpose:            strings.TrimSpace(purpose),
		Status:             status,
		DeliveryStatus:     delivStatus,
		BoardVotes:         []BoardVote{},
		Schedule:           []ScheduleRow{},
		CreatedAt:          nowISO(),
	}
	d.Loans = append(d.Loans, loan)

	if len(validCMs) > 0 {
		share := round2(q.Principal / float64(len(validCMs)))
		for _, cm := range validCMs {
			cmID := d.NextIDs.CoMaker
			d.NextIDs.CoMaker++
			d.CoMakerRequests = append(d.CoMakerRequests, CoMakerRequest{
				ID:               cmID,
				LoanID:           loan.ID,
				LoanNumber:       loan.LoanNumber,
				BorrowerID:       m.ID,
				BorrowerName:     m.Name,
				CoMakerID:        cm.ID,
				CoMakerName:      cm.Name,
				GuaranteedAmount: share,
				Status:           "pending",
			})
		}
	}
	appendAudit(d, m.Name, "LOAN_APPLIED", loan.LoanNumber, fmt.Sprintf("%s for ₱%s (%d mos)", cfg.Code, lyn.FormatNumber(q.Principal, 2), q.TermMonths))
	return loan, ""
}

func ApplyForLoan(memberID, configID, applianceProductID int, principal float64, termMonths int, downPayment float64, purpose string, coMakerIDs []int) LoanActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	loan, errMsg := applyLoanLocked(d, memberID, configID, applianceProductID, 0, principal, termMonths, downPayment, purpose, coMakerIDs)
	if errMsg != "" {
		return LoanActionResult{OK: false, Error: errMsg}
	}
	saveLocked(d)
	return LoanActionResult{OK: true, LoanNumber: loan.LoanNumber, Data: getLoanPageDataLocked(d, memberID)}
}

func RespondCoMaker(memberID, requestID int, decision, note string) LoanActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	m := findMemberPtr(d, memberID)
	if m == nil || m.Status != "active" {
		return LoanActionResult{OK: false, Error: "Active member required."}
	}
	var req *CoMakerRequest
	for i := range d.CoMakerRequests {
		if d.CoMakerRequests[i].ID == requestID {
			req = &d.CoMakerRequests[i]
			break
		}
	}
	if req == nil || req.CoMakerID != memberID {
		return LoanActionResult{OK: false, Error: "Co-maker request not found."}
	}
	if req.Status != "pending" {
		return LoanActionResult{OK: false, Error: "Co-maker request already answered."}
	}
	if decision != "accept" && decision != "decline" {
		return LoanActionResult{OK: false, Error: "Invalid decision."}
	}
	if decision == "accept" {
		req.Status = "accepted"
	} else {
		req.Status = "declined"
	}
	req.Note = strings.TrimSpace(note)
	req.RespondedAt = nowISO()

	if loan := findLoanPtr(d, req.LoanID); loan != nil && loan.Status == "awaiting_comakers" {
		if decision == "decline" {
			loan.Status = "rejected"
			loan.RejectionReason = fmt.Sprintf("Co-maker %s declined the guarantee request.", m.Name)
		} else {
			allAccepted := true
			for _, other := range d.CoMakerRequests {
				if other.LoanID == loan.ID && other.Status != "accepted" {
					allAccepted = false
					break
				}
			}
			if allAccepted {
				loan.Status = "pending_staff"
			}
		}
	}
	appendAudit(d, m.Name, "COMAKER_"+strings.ToUpper(decision), req.LoanNumber, fmt.Sprintf("Co-maker %s by %s", req.Status, m.Name))
	saveLocked(d)
	return LoanActionResult{OK: true, Data: getLoanPageDataLocked(d, memberID)}
}

func RepayLoanInstallment(memberID, loanID int, source string) LoanActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	m := findMemberPtr(d, memberID)
	if m == nil || m.Status != "active" {
		return LoanActionResult{OK: false, Error: "Active member required."}
	}
	loan := findLoanPtr(d, loanID)
	if loan == nil || loan.MemberID != memberID {
		return LoanActionResult{OK: false, Error: "Loan not found."}
	}
	if loan.Status != "active" {
		return LoanActionResult{OK: false, Error: "Loan is not active."}
	}
	idx := -1
	for i := range loan.Schedule {
		if !loan.Schedule[i].Paid {
			idx = i
			break
		}
	}
	if idx < 0 {
		return LoanActionResult{OK: false, Error: "All installments are already paid."}
	}
	row := &loan.Schedule[idx]
	if source == "savings" {
		if m.RegularSavings < row.Total {
			return LoanActionResult{OK: false, Error: fmt.Sprintf("Insufficient Regular Savings (need ₱%s).", lyn.FormatNumber(row.Total, 2))}
		}
		m.RegularSavings = round2(m.RegularSavings - row.Total)
		appendTxn(d, m, "regular_savings", "loan_repayment", -row.Total, m.RegularSavings, loan.LoanNumber, fmt.Sprintf("Installment #%d payment from savings", row.Installment))
	} else {
		d.Treasury.CashOnHand = round2(d.Treasury.CashOnHand + row.Total)
		appendTxn(d, m, "regular_savings", "loan_repayment_cash", 0, m.RegularSavings, loan.LoanNumber, fmt.Sprintf("Installment #%d paid at counter (₱%s)", row.Installment, lyn.FormatNumber(row.Total, 2)))
	}
	row.Paid = true
	row.PaidAt = nowISO()
	loan.RemainingBalance = round2(math.Max(0, loan.RemainingBalance-row.Total))
	d.Treasury.InterestEarned = round2(d.Treasury.InterestEarned + row.Interest)

	allPaid := true
	for _, s := range loan.Schedule {
		if !s.Paid {
			allPaid = false
			break
		}
	}
	if allPaid {
		loan.RemainingBalance = 0
		loan.Status = "paid"
	}
	m.RewardPoints += 15
	appendAudit(d, m.Name, "LOAN_REPAYMENT", loan.LoanNumber, fmt.Sprintf("Paid installment #%d (₱%s via %s)", row.Installment, lyn.FormatNumber(row.Total, 2), source))
	saveLocked(d)
	return LoanActionResult{OK: true, Data: getLoanPageDataLocked(d, memberID)}
}

func MarkApplianceDelivered(actorID, loanID int) LoanActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	actor := findMemberPtr(d, actorID)
	if !isStaff(actor) {
		return LoanActionResult{OK: false, Error: "Staff authorization required."}
	}
	loan := findLoanPtr(d, loanID)
	if loan == nil || !loan.IsAppliance {
		return LoanActionResult{OK: false, Error: "Appliance loan not found."}
	}
	loan.DeliveryStatus = "delivered"
	if loan.OrderID > 0 {
		for i := range d.StoreOrders {
			if d.StoreOrders[i].ID == loan.OrderID {
				d.StoreOrders[i].Status = "completed"
				break
			}
		}
	}
	appendAudit(d, actor.Name, "APPLIANCE_DELIVERED", loan.LoanNumber, "Released "+loan.ApplianceName)
	saveLocked(d)
	return LoanActionResult{OK: true, Data: getLoanPageDataLocked(d, actorID)}
}

// Helper kept exported for tests/slices
func containsInt(s []int, v int) bool {
	return slices.Contains(s, v)
}
