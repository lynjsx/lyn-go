package data

// Note on JSON field names:
// UI-facing structs intentionally use Go's default PascalCase JSON keys (except PasswordHash `json:"-"`)
// so `.lyng` expressions like `member.ShareCapital` and `loan.LoanNumber` match identically in Go SSR and browser JS.

type NextIDs struct {
	Member        int
	LoanConfig    int
	Loan          int
	CoMaker       int
	Product       int
	Order         int
	Voucher       int
	Replenishment int
	Resolution    int
	Raffle        int
	Ticket        int
	Txn           int
	Audit         int
}

type Treasury struct {
	CashOnHand     float64
	InterestEarned float64
	FeesEarned     float64
	StoreRevenue   float64
	DividendsPaid  float64
}

type SessionRecord struct {
	MemberID  int
	CreatedAt string
}

type Member struct {
	ID                  int
	MemberCode          string
	Name                string
	Email               string
	PasswordHash        string `json:"-"`
	PasswordHashStored  string // persisted only in coop-db.json via persistedMember
	Phone               string
	Department          string
	Address             string
	Status              string // "active", "pending", "rejected"
	IsEmployee          bool
	StaffRole           string // "none", "teller", "loan_officer", "store_clerk", "accountant", "manager"
	MonthlySalary       float64
	IsDirector          bool
	BoardRole           string // "none", "director", "secretary", "treasurer", "vice_chair", "chair"
	ShareCapital        float64
	RegularSavings      float64
	TimeDeposit         float64
	RewardPoints        int
	PledgedShareCapital float64
	CreatedAt           string
	ApprovedBy          string
	ApprovedAt          string
}

type LoanConfig struct {
	ID                   int
	Code                 string
	Name                 string
	Description          string
	InterestRateAnnual   float64
	InterestMethod       string // "diminishing" or "flat"
	MinAmount            float64
	MaxAmount            float64
	MinTermMonths        int
	MaxTermMonths        int
	ProcessingFeePct     float64
	RequiredCoMakers     int
	MinShareCapitalRatio float64
	BoardApprovalAbove   float64
	IsAppliance          bool
	Active               bool
}

type LoanQuote struct {
	Principal          float64
	TermMonths         int
	DownPayment        float64
	InterestRateAnnual float64
	InterestMethod     string
	ProcessingFee      float64
	NetProceeds        float64
	MonthlyPayment     float64
	TotalInterest      float64
	TotalPayable       float64
}

type ScheduleRow struct {
	Installment int
	DueDate     string
	Principal   float64
	Interest    float64
	Total       float64
	Paid        bool
	PaidAt      string
}

type LoanQuoteResponse struct {
	HasQuote bool
	Quote    LoanQuote
	Schedule []ScheduleRow
}

type BoardVote struct {
	MemberID   int
	MemberName string
	Vote       string // "approve", "reject", "abstain"
	Note       string
	VotedAt    string
}

type Loan struct {
	ID                 int
	LoanNumber         string
	MemberID           int
	MemberName         string
	ConfigID           int
	ConfigCode         string
	ConfigName         string
	IsAppliance        bool
	ApplianceProductID int
	ApplianceName      string
	OrderID            int
	CashPrice          float64
	DownPayment        float64
	Principal          float64
	TermMonths         int
	InterestRateAnnual float64
	InterestMethod     string
	ProcessingFee      float64
	NetProceeds        float64
	MonthlyPayment     float64
	TotalInterest      float64
	TotalPayable       float64
	RemainingBalance   float64
	Purpose            string
	Status             string // "awaiting_comakers", "pending_staff", "pending_board", "approved", "active", "paid", "rejected"
	DeliveryStatus     string // "", "pending_approval", "approved_for_release", "delivered"
	StaffReviewedBy    string
	BoardVotes         []BoardVote
	RejectionReason    string
	Schedule           []ScheduleRow
	CreatedAt          string
	DisbursedAt        string
}

type CoMakerRequest struct {
	ID               int
	LoanID           int
	LoanNumber       string
	BorrowerID       int
	BorrowerName     string
	CoMakerID        int
	CoMakerName      string
	GuaranteedAmount float64
	Status           string // "pending", "accepted", "declined"
	Note             string
	RespondedAt      string
}

type StoreProduct struct {
	ID                int
	SKU               string
	Name              string
	Category          string
	RetailPrice       float64
	MemberPrice       float64
	Stock             int
	ApplianceEligible bool
	WarrantyMonths    int
	Description       string
}

type OrderItem struct {
	ProductID         int
	Name              string
	Qty               int
	UnitPrice         float64
	Subtotal          float64
	ApplianceEligible bool
}

type CartItem struct {
	ProductID         int
	Name              string
	UnitPrice         float64
	Qty               int
	ApplianceEligible bool
}

type StoreOrder struct {
	ID              int
	OrderNumber     string
	MemberID        int
	MemberName      string
	Items           []OrderItem
	TotalAmount     float64
	PaymentMethod   string // "savings_deduct", "cash_pickup", "appliance_loan"
	FulfillmentType string // "pickup", "delivery"
	DeliveryAddress string
	Status          string // "pending_fulfillment", "awaiting_loan_approval", "ready_for_release", "completed", "cancelled"
	LoanID          int
	CreatedAt       string
}

type PettyCashVoucher struct {
	ID              int
	VoucherNo       string
	RequestedByID   int
	RequestedByName string
	Payee           string
	Category        string
	Purpose         string
	Amount          float64
	HasActualSpent  bool
	ActualSpent     float64
	ReceiptRef      string
	Status          string // "requested", "approved", "disbursed", "liquidated", "rejected"
	ApprovedBy      string
	CreatedAt       string
	UpdatedAt       string
}

type PettyCashReplenishment struct {
	ID        int
	Amount    float64
	ByName    string
	Note      string
	CreatedAt string
}

type PettyCashState struct {
	FundLimit      float64
	Balance        float64
	LowThreshold   float64
	CustodianName  string
	Vouchers       []PettyCashVoucher
	Replenishments []PettyCashReplenishment
}

type BoardResolution struct {
	ID         int
	Code       string
	Title      string
	Category   string
	Summary    string
	ProposedBy string
	Status     string // "open", "passed", "rejected"
	Votes      []BoardVote
	CreatedAt  string
}

type RafflePrize struct {
	Tier           string
	PrizeName      string
	WinnerTicketNo string
	WinnerMemberID int
	WinnerName     string
	DrawnAt        string
}

type RaffleTicket struct {
	ID         int
	TicketNo   string
	MemberID   int
	MemberName string
	Reason     string
	IssuedAt   string
}

type RaffleCampaign struct {
	ID          int
	Title       string
	Description string
	DrawDate    string
	Status      string // "open", "completed"
	Prizes      []RafflePrize
	Tickets     []RaffleTicket
}

type SavingsTxn struct {
	ID           int
	MemberID     int
	MemberName   string
	AccountType  string // "share_capital", "regular_savings", "time_deposit"
	TxnType      string
	Amount       float64
	BalanceAfter float64
	Reference    string
	Note         string
	CreatedAt    string
}

type AuditLog struct {
	ID        int
	ActorName string
	Action    string
	Target    string
	Detail    string
	CreatedAt string
}

type NavBadges struct {
	PendingCoMaker   int
	PendingApprovals int
	PendingBoard     int
	PendingOrders    int
}

type CoopBalanceSheet struct {
	ActiveMemberCount    int
	ActiveLoanCount      int
	CashOnHand           float64
	PettyCashBalance     float64
	LoansReceivable      float64
	StoreInventoryValue  float64
	TotalAssets          float64
	MemberShareCapital   float64
	MemberRegularSavings float64
	MemberTimeDeposits   float64
	TotalLiabilities     float64
	InterestEarned       float64
	FeesEarned           float64
	StoreRevenue         float64
	PettyCashSpent       float64
	DividendsPaid        float64
	NetSurplus           float64
}

// --- Page View Data Transfer Structs ---

type DashboardData struct {
	Member              Member
	Badges              NavBadges
	LoanBalance         float64
	CoMakerExposure     float64
	PendingCoMakerCount int
	MyTicketCount       int
	PendingCoMakerList  []CoMakerRequest
	OpenResolutions     []BoardResolution
	RecentTxns          []SavingsTxn
	RecentAudit         []AuditLog
}

type BalanceViewData struct {
	Member           Member
	ActiveLoans      []Loan
	TotalLoanBalance float64
	NetEquity        float64
	CoMakerLiability float64
	Transactions     []SavingsTxn
}

type SavingsPageData struct {
	Member       Member
	AllMembers   []Member
	Transactions []SavingsTxn
}

type LoanPageData struct {
	Member          Member
	Configs         []LoanConfig
	MyLoans         []Loan
	IncomingCoMaker []CoMakerRequest
	CoMakerDetails  []CoMakerRequest
	Peers           []Member
	Appliances      []StoreProduct
}

type StorePageData struct {
	Member          Member
	Products        []StoreProduct
	Orders          []StoreOrder
	AllOrders       []StoreOrder
	Peers           []Member
	ApplianceConfig LoanConfig
}

type RafflesPageData struct {
	Actor         Member
	Raffles       []RaffleCampaign
	ActiveMembers []Member
}

type ApprovalsPageData struct {
	Actor               Member
	PendingMembers      []Member
	StaffLoanQueue      []Loan
	BoardLoanQueue      []Loan
	PettyCashQueue      []PettyCashVoucher
	AwaitingCoMakerLoan []Loan
	CoMakerRequests     []CoMakerRequest
}

type EmployeesPageData struct {
	Actor         Member
	LoanConfigs   []LoanConfig
	Employees     []Member
	AllMembers    []Member
	StoreProducts []StoreProduct
	AuditLogs     []AuditLog
}

type BoardPageData struct {
	Actor        Member
	Directors    []Member
	BalanceSheet CoopBalanceSheet
	BoardLoans   []Loan
	Resolutions  []BoardResolution
}

type PettyCashPageData struct {
	Actor     Member
	PettyCash PettyCashState
}

// --- Action / RPC Results ---

type AuthActionResult struct {
	OK       bool
	SID      string
	Redirect string
	Member   Member
	Error    string
}

type SimpleResult struct {
	OK    bool
	Error string
}

type SavingsActionResult struct {
	OK          bool
	Error       string
	TotalPosted float64
	Data        SavingsPageData
}

type LoanActionResult struct {
	OK         bool
	Error      string
	LoanNumber string
	Data       LoanPageData
}

type StoreActionResult struct {
	OK          bool
	Error       string
	OrderNumber string
	LoanNumber  string
	Data        StorePageData
}

type RaffleActionResult struct {
	OK             bool
	Error          string
	Issued         int
	TotalIssued    int
	WinnerTicketNo string
	WinnerName     string
	WinnerPrize    string
	Data           RafflesPageData
}

type ApprovalsActionResult struct {
	OK    bool
	Error string
	Data  ApprovalsPageData
}

type EmployeesActionResult struct {
	OK    bool
	Error string
	Data  EmployeesPageData
}

type BoardActionResult struct {
	OK    bool
	Error string
	Data  BoardPageData
}

type PettyCashActionResult struct {
	OK    bool
	Error string
	Data  PettyCashPageData
}
