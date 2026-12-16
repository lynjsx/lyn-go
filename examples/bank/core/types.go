package core

import "time"

// Role constants for Meridian Core Bank.
const (
	RoleCustomer = "customer"
	RoleClerk    = "clerk"
	RoleManager  = "manager"
)

// Note (see reports/feedback1.md F1-03):
// Structs read inside .lyng reactive JS expressions omit camelCase `json:"..."` tags
// so encoding/json emits PascalCase keys matching lyn-go's JS field emitter (which
// currently only indexes `json:"..."` tags declared in .lyng files, not plain .go packages).

// BankUser represents a customer, clerk, or branch manager.
type BankUser struct {
	ID           string
	Email        string
	Name         string
	Role         string
	Branch       string
	Title        string
	KYCStatus    string // "verified", "pending", "rejected", "unsubmitted"
	Abilities    []string
	PasswordHash string `json:"-"`
	WebhookURL   string
}

// Account represents a customer deposit account.
type Account struct {
	ID           string
	Number       string
	OwnerID      string
	OwnerName    string
	Type         string // "checking", "savings", "cd"
	Currency     string
	Balance      float64
	HeldAmount   float64
	Status       string // "active", "frozen"
	FreezeReason string
	CardFrozen   bool
	InterestAPR  float64
	CreatedAt    string
}

// Available returns balance minus active dual-control holds.
func (a Account) Available() float64 {
	av := a.Balance - a.HeldAmount
	if av < 0 {
		return 0
	}
	return av
}

// LedgerEntry records every debit/credit movement.
type LedgerEntry struct {
	ID           string
	AccountID    string
	AccountNo    string
	OwnerID      string
	Type         string // "deposit", "withdrawal", "transfer_out", "transfer_in", "wire_out", "wire_in", "interest", "loan_disbursement"
	Amount       float64
	BalanceAfter float64
	Reference    string
	Counterparty string
	Memo         string
	ActorID      string
	ActorRole    string
	RiskScore    int
	Flagged      bool
	CreatedAt    string
}

// WireTransfer tracks a high-value or flagged transfer orchestrated by src/workflow.
type WireTransfer struct {
	ID            string
	WorkflowRunID string
	FromAccountID string
	FromAccountNo string
	ToAccountID   string
	ToAccountNo   string
	InitiatorID   string
	InitiatorName string
	RecipientName string
	Amount        float64
	Memo          string
	RiskScore     int
	RiskLevel     string
	RiskReasons   []string
	Status        string // "awaiting_clerk", "awaiting_manager", "settled", "rejected"
	ClerkID       string
	ClerkNote     string
	ManagerID     string
	ManagerNote   string
	CreatedAt     string
	UpdatedAt     string
}

// LoanApplication tracks a multi-stage customer loan orchestrated by src/workflow.
type LoanApplication struct {
	ID             string
	WorkflowRunID  string
	ApplicantID    string
	ApplicantName  string
	TargetAccount  string
	Purpose        string
	Principal      float64
	TermMonths     int
	APR            float64
	MonthlyPayment float64
	CreditScore    int
	Status         string // "awaiting_clerk", "awaiting_manager", "disbursed", "declined"
	ClerkID        string
	ClerkNote      string
	ManagerID      string
	ManagerNote    string
	CreatedAt      string
	UpdatedAt      string
}

// KYCDocument tracks uploaded identity documents stored in src/storage.
type KYCDocument struct {
	ID          string
	UserID      string
	UserName    string
	DocType     string // "passport", "national_id", "utility_bill"
	DocNumber   string
	StorageKey  string
	SignedURL   string
	Status      string // "pending", "verified", "rejected"
	ReviewerID  string
	ReviewNote  string
	SubmittedAt string
	ReviewedAt  string
}

// StatementExport tracks background-generated CSV statements stored in src/storage.
type StatementExport struct {
	ID         string
	JobID      string
	UserID     string
	AccountID  string
	AccountNo  string
	StorageKey string
	SignedURL  string
	RowCount   int
	Status     string // "queued", "ready", "failed"
	CreatedAt  string
}

// FraudAlert represents an AML/compliance alert reviewed by clerks and managers.
type FraudAlert struct {
	ID          string
	ReferenceID string
	AccountID   string
	AccountNo   string
	Amount      float64
	RiskScore   int
	Severity    string // "low", "medium", "high"
	Reason      string
	ReportedBy  string
	Status      string // "open", "cleared", "escalated"
	Resolution  string
	ResolvedBy  string
	CreatedAt   string
	UpdatedAt   string
}

// AuditEntry logs sensitive banking actions.
type AuditEntry struct {
	ID        string
	ActorID   string
	ActorRole string
	Action    string
	Target    string
	Detail    string
	CreatedAt string
}

// NotificationItem is an in-app notification feed item (also persisted to SQL _lyn_notifications).
type NotificationItem struct {
	ID        string
	UserID    string
	Type      string
	Title     string
	Body      string
	CreatedAt string
}

// RiskScore is returned by the HMAC-authenticated fraud-engine microservice (src/service).
type RiskScore struct {
	Score        int
	Level        string // "low", "medium", "high"
	Reasons      []string
	RequiresDual bool
	EvaluatedBy  string
}

// SanctionsResult is returned by fraud.CheckSanctions over src/service.
type SanctionsResult struct {
	Match   bool
	Subject string
	Note    string
}

// --- Validated Request DTOs (src/validate) ---

type TransferInput struct {
	FromAccountID string  `json:"fromAccountId" validate:"required|string"`
	ToAccountNo   string  `json:"toAccountNo"   validate:"required|string|min:4"`
	Amount        float64 `json:"amount"        validate:"required|numeric|min:1|max:500000"`
	Memo          string  `json:"memo"          validate:"required|string|min:2|max:140"`
}

type CashDeskInput struct {
	AccountID string  `json:"accountId" validate:"required|string"`
	Amount    float64 `json:"amount"    validate:"required|numeric|min:1|max:250000"`
	Memo      string  `json:"memo"      validate:"required|string|min:2|max:140"`
}

type KYCSubmitInput struct {
	DocType   string `json:"docType"   validate:"required|in:passport,national_id,utility_bill"`
	DocNumber string `json:"docNumber" validate:"required|string|min:4|max:40"`
	Content   string `json:"content"   validate:"required|string|min:5|max:4000"`
}

type LoanApplyInput struct {
	TargetAccountID string  `json:"targetAccountId" validate:"required|string"`
	Purpose         string  `json:"purpose"         validate:"required|string|min:4|max:120"`
	Principal       float64 `json:"principal"       validate:"required|numeric|min:1000|max:250000"`
	TermMonths      int     `json:"termMonths"      validate:"required|int|min:6|max:60"`
}

type OpenAccountInput struct {
	OwnerID        string  `json:"ownerId"        validate:"required|string"`
	Type           string  `json:"type"           validate:"required|in:checking,savings,cd"`
	InitialDeposit float64 `json:"initialDeposit" validate:"numeric|min:0|max:500000"`
}

type FlagTransactionInput struct {
	AccountID string  `json:"accountId" validate:"required|string"`
	Reference string  `json:"reference" validate:"required|string|min:3|max:64"`
	Amount    float64 `json:"amount"    validate:"required|numeric|min:1"`
	Severity  string  `json:"severity"  validate:"required|in:low,medium,high"`
	Reason    string  `json:"reason"    validate:"required|string|min:5|max:200"`
}

type BankPolicyInput struct {
	WireDualLimit float64 `json:"wireDualLimit" validate:"required|numeric|min:500|max:250000"`
	SavingsAPR    float64 `json:"savingsApr"    validate:"required|numeric|min:0.1|max:20"`
}

type TokenRequestInput struct {
	Email    string `json:"email"    validate:"required|email"`
	Password string `json:"password" validate:"required|string|min:4"`
}

// --- Workflow Input & Signal Payloads (src/workflow) ---

type WireWorkflowInput struct {
	WireID string `json:"wireId"`
}

type LoanWorkflowInput struct {
	LoanID string `json:"loanId"`
}

type StageDecision struct {
	Approved bool   `json:"approved"`
	ActorID  string `json:"actorId"`
	Note     string `json:"note"`
}

// --- Background Queue Job Payloads (src/queue) ---

type GenerateStatementJob struct {
	ExportID  string `json:"exportId"`
	UserID    string `json:"userId"`
	AccountID string `json:"accountId"`
}

type SendReceiptEmailJob struct {
	ToEmail  string  `json:"toEmail"`
	ToName   string  `json:"toName"`
	Subject  string  `json:"subject"`
	Headline string  `json:"headline"`
	Amount   float64 `json:"amount"`
	Ref      string  `json:"ref"`
	Detail   string  `json:"detail"`
}

type ComplianceScreenJob struct {
	ReferenceID string  `json:"referenceId"`
	AccountID   string  `json:"accountId"`
	Amount      float64 `json:"amount"`
	ForceFail   bool    `json:"forceFail,omitempty"`
}

// --- Domain Events (src/events) ---

type TransferCompletedEvent struct {
	Entry     LedgerEntry
	UserID    string
	UserEmail string
	UserName  string
}

type WireEscalatedEvent struct {
	Wire WireTransfer
}

type WireSettledEvent struct {
	Wire     WireTransfer
	Approved bool
}

type LoanDisbursedEvent struct {
	Loan     LoanApplication
	Approved bool
}

type AccountStatusChangedEvent struct {
	Account Account
	ActorID string
	Reason  string
}

type KYCReviewedEvent struct {
	Doc KYCDocument
}

type AlertCreatedEvent struct {
	Alert FraudAlert
}

// --- View / Snapshot DTOs ---

type BranchSummary struct {
	TotalDeposits     float64
	TotalHeld         float64
	ActiveAccounts    int
	FrozenAccounts    int
	PendingWires      int
	PendingLoans      int
	PendingKYC        int
	OpenAlerts        int
	WireDualLimit     float64
	SavingsAPR        float64
	DailyLimit        float64
	InterestRunsCount int
	CachedAt          string
}

type WorkflowRunView struct {
	ID           string
	Name         string
	Status       string
	WaitingEvent string
	StepsCount   int
	UpdatedAt    string
}

type SpanView struct {
	TraceID    string
	SpanID     string
	Name       string
	Kind       string
	Status     string
	DurationMs float64
}

type MailOutboxView struct {
	To      string
	Subject string
	Preview string
	HasHTML bool
}

type ScheduleTaskView struct {
	Name      string
	Expr      string
	LastRun   string
	LastError string
}

type FailedJobView struct {
	ID        string
	Queue     string
	JobName   string
	LastError string
	Attempts  int
}

type QueryLogView struct {
	SQL        string
	DurationMs float64
}

type CustomerDashboard struct {
	User              BankUser
	Accounts          []Account
	AllAccounts       []Account
	Ledger            []LedgerEntry
	Wires             []WireTransfer
	Loans             []LoanApplication
	KYCDocs           []KYCDocument
	Exports           []StatementExport
	Notifications     []NotificationItem
	DailyVelocityUsed float64
	DailyLimit        float64
	WireDualLimit     float64
	SavingsAPR        float64
}

type ClerkDashboard struct {
	User         BankUser
	Summary      BranchSummary
	Customers    []BankUser
	Accounts     []Account
	PendingKYC   []KYCDocument
	ClerkWires   []WireTransfer
	ClerkLoans   []LoanApplication
	RecentLedger []LedgerEntry
	Alerts       []FraudAlert
}

type ManagerDashboard struct {
	User          BankUser
	Impersonating string
	Summary       BranchSummary
	Users         []BankUser
	Accounts      []Account
	Wires         []WireTransfer
	Loans         []LoanApplication
	Alerts        []FraudAlert
	Audit         []AuditEntry
	Workflows     []WorkflowRunView
	MailOutbox    []MailOutboxView
	ScheduleTasks []ScheduleTaskView
	FailedJobs    []FailedJobView
	Traces        []SpanView
	SQLQueries    []QueryLogView
	SQLTables     []string
	Broadcast     map[string]int
	StorageFiles  []string
	QueuedCount   int
}

// TransferOutcome summarizes either an instant settlement or a workflow escalation.
type TransferOutcome struct {
	Settled       bool
	Escalated     bool
	Message       string
	Risk          RiskScore
	Entry         *LedgerEntry
	Wire          *WireTransfer
	WorkflowRunID string
}

type persistedState struct {
	Accounts          []Account          `json:"accounts"`
	Ledger            []LedgerEntry      `json:"ledger"`
	Wires             []WireTransfer     `json:"wires"`
	Loans             []LoanApplication  `json:"loans"`
	KYCDocs           []KYCDocument      `json:"kycDocs"`
	Exports           []StatementExport  `json:"exports"`
	Alerts            []FraudAlert       `json:"alerts"`
	Audit             []AuditEntry       `json:"audit"`
	Notifications     []NotificationItem `json:"notifications"`
	KYCByUser         map[string]string  `json:"kycByUser"`
	Seq               int                `json:"seq"`
	InterestRunsCount int                `json:"interestRunsCount"`
	UpdatedAt         time.Time          `json:"updatedAt"`
}
