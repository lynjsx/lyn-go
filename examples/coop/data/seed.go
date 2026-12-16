package data

import (
	"math"
	"time"

	"github.com/lynjsx/lyn-go/src/auth"
)

type dbFile struct {
	NextIDs          NextIDs
	Treasury         Treasury
	Sessions         map[string]SessionRecord
	Members          []Member
	LoanConfigs      []LoanConfig
	Loans            []Loan
	CoMakerRequests  []CoMakerRequest
	StoreProducts    []StoreProduct
	StoreOrders      []StoreOrder
	PettyCash        PettyCashState
	BoardResolutions []BoardResolution
	Raffles          []RaffleCampaign
	SavingsTxns      []SavingsTxn
	AuditLogs        []AuditLog
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func computeQuoteInternal(cfg LoanConfig, principal float64, termMonths int, downPayment float64) LoanQuote {
	financed := math.Max(0, round2(principal))
	if termMonths < 1 {
		termMonths = 1
	}
	annualRate := cfg.InterestRateAnnual / 100.0
	processingFee := round2(financed * (cfg.ProcessingFeePct / 100.0))
	netProceeds := round2(financed - processingFee)

	var monthlyPayment, totalInterest float64
	if cfg.InterestMethod == "flat" {
		totalInterest = round2(financed * annualRate * (float64(termMonths) / 12.0))
		monthlyPayment = round2((financed + totalInterest) / float64(termMonths))
	} else {
		r := annualRate / 12.0
		if r == 0 {
			monthlyPayment = round2(financed / float64(termMonths))
			totalInterest = 0
		} else {
			factor := math.Pow(1+r, float64(termMonths))
			monthlyPayment = round2((financed * r * factor) / (factor - 1))
			totalInterest = round2(monthlyPayment*float64(termMonths) - financed)
		}
	}
	totalPayable := round2(financed + totalInterest)
	return LoanQuote{
		Principal:          financed,
		TermMonths:         termMonths,
		DownPayment:        round2(math.Max(0, downPayment)),
		InterestRateAnnual: cfg.InterestRateAnnual,
		InterestMethod:     cfg.InterestMethod,
		ProcessingFee:      processingFee,
		NetProceeds:        netProceeds,
		MonthlyPayment:     monthlyPayment,
		TotalInterest:      totalInterest,
		TotalPayable:       totalPayable,
	}
}

func buildScheduleInternal(q LoanQuote, startDate string) []ScheduleRow {
	base, err := time.Parse("2006-01-02", startDate)
	if err != nil {
		base = time.Now().UTC()
	}
	rows := make([]ScheduleRow, 0, q.TermMonths)
	remPrincipal := q.Principal
	monthlyRate := (q.InterestRateAnnual / 100.0) / 12.0

	for i := 1; i <= q.TermMonths; i++ {
		due := base.AddDate(0, i, 0).Format("2006-01-02")
		var prin, intr float64
		if q.InterestMethod == "flat" {
			intr = round2(q.TotalInterest / float64(q.TermMonths))
			if i == q.TermMonths {
				prin = round2(remPrincipal)
			} else {
				prin = round2(q.Principal / float64(q.TermMonths))
			}
		} else {
			intr = round2(remPrincipal * monthlyRate)
			if i == q.TermMonths {
				prin = round2(remPrincipal)
			} else {
				prin = round2(q.MonthlyPayment - intr)
				if prin > remPrincipal {
					prin = round2(remPrincipal)
				}
			}
		}
		remPrincipal = round2(math.Max(0, remPrincipal-prin))
		rows = append(rows, ScheduleRow{
			Installment: i,
			DueDate:     due,
			Principal:   prin,
			Interest:    intr,
			Total:       round2(prin + intr),
		})
	}
	return rows
}

func createSeedData() *dbFile {
	demoHash, _ := auth.HashPassword("coop1234")

	members := []Member{
		{
			ID: 1, MemberCode: "COOP-2026-001", Name: "Elena Santos", Email: "elena@coop.local",
			PasswordHashStored: demoHash, Phone: "0917-555-0101", Department: "Executive Governance",
			Address: "14 Mabini St, Quezon City", Status: "active", IsEmployee: false, StaffRole: "none",
			IsDirector: true, BoardRole: "chair", ShareCapital: 85000, RegularSavings: 42000, TimeDeposit: 50000,
			RewardPoints: 420, CreatedAt: "2025-01-10T09:00:00.000Z", ApprovedBy: "Founding Assembly", ApprovedAt: "2025-01-10T09:00:00.000Z",
		},
		{
			ID: 2, MemberCode: "COOP-2026-002", Name: "Marco Reyes", Email: "marco@coop.local",
			PasswordHashStored: demoHash, Phone: "0917-555-0102", Department: "Credit & Loans Desk",
			Address: "88 Rizal Ave, Pasig City", Status: "active", IsEmployee: true, StaffRole: "loan_officer",
			MonthlySalary: 38000, IsDirector: false, BoardRole: "none", ShareCapital: 45000, RegularSavings: 26500, TimeDeposit: 15000,
			RewardPoints: 210, CreatedAt: "2025-02-01T09:00:00.000Z", ApprovedBy: "Elena Santos", ApprovedAt: "2025-02-01T10:00:00.000Z",
		},
		{
			ID: 3, MemberCode: "COOP-2026-003", Name: "Carla Mendoza", Email: "carla@coop.local",
			PasswordHashStored: demoHash, Phone: "0917-555-0103", Department: "Operations",
			Address: "22 Katipunan Rd, Quezon City", Status: "active", IsEmployee: false, StaffRole: "none",
			IsDirector: false, BoardRole: "none", ShareCapital: 32000, RegularSavings: 19800, TimeDeposit: 10000,
			RewardPoints: 185, CreatedAt: "2025-03-14T09:00:00.000Z", ApprovedBy: "Marco Reyes", ApprovedAt: "2025-03-14T11:30:00.000Z",
		},
		{
			ID: 4, MemberCode: "COOP-2026-004", Name: "David Lim", Email: "david@coop.local",
			PasswordHashStored: demoHash, Phone: "0917-555-0104", Department: "Treasury & Audit",
			Address: "5 Ayala Ext, Makati City", Status: "active", IsEmployee: true, StaffRole: "accountant",
			MonthlySalary: 44000, IsDirector: true, BoardRole: "treasurer", ShareCapital: 72000, RegularSavings: 54000, TimeDeposit: 40000,
			RewardPoints: 340, CreatedAt: "2025-01-15T09:00:00.000Z", ApprovedBy: "Founding Assembly", ApprovedAt: "2025-01-15T09:00:00.000Z",
		},
		{
			ID: 5, MemberCode: "COOP-2026-005", Name: "Sofia Cruz", Email: "sofia@coop.local",
			PasswordHashStored: demoHash, Phone: "0917-555-0105", Department: "Coop Mart & Petty Cash",
			Address: "41 Shaw Blvd, Mandaluyong", Status: "active", IsEmployee: true, StaffRole: "store_clerk",
			MonthlySalary: 29500, IsDirector: false, BoardRole: "none", ShareCapital: 28000, RegularSavings: 14200, TimeDeposit: 0,
			RewardPoints: 160, CreatedAt: "2025-04-02T09:00:00.000Z", ApprovedBy: "Elena Santos", ApprovedAt: "2025-04-02T12:00:00.000Z",
		},
		{
			ID: 6, MemberCode: "COOP-2026-006", Name: "Ramon Torres", Email: "ramon@coop.local",
			PasswordHashStored: demoHash, Phone: "0917-555-0106", Department: "Engineering",
			Address: "9 Ortigas Ave, San Juan", Status: "active", IsEmployee: false, StaffRole: "none",
			IsDirector: true, BoardRole: "director", ShareCapital: 60000, RegularSavings: 31000, TimeDeposit: 25000,
			RewardPoints: 260, CreatedAt: "2025-02-20T09:00:00.000Z", ApprovedBy: "Elena Santos", ApprovedAt: "2025-02-20T10:00:00.000Z",
		},
		{
			ID: 7, MemberCode: "COOP-2026-007", Name: "Lia Navarro", Email: "lia@coop.local",
			PasswordHashStored: demoHash, Phone: "0917-555-0107", Department: "Customer Care",
			Address: "77 Taft Ave, Manila", Status: "pending", IsEmployee: false, StaffRole: "none",
			IsDirector: false, BoardRole: "none", PledgedShareCapital: 5000,
			CreatedAt: "2026-11-29T14:20:00.000Z",
		},
	}

	loanConfigs := []LoanConfig{
		{
			ID: 1, Code: "REG", Name: "Regular Multi-Purpose Loan",
			Description:        "Flexible member loan for education, home repair, or personal needs.",
			InterestRateAnnual: 12, InterestMethod: "diminishing", MinAmount: 5000, MaxAmount: 150000,
			MinTermMonths: 3, MaxTermMonths: 24, ProcessingFeePct: 2, RequiredCoMakers: 2,
			MinShareCapitalRatio: 0.25, BoardApprovalAbove: 50000, IsAppliance: false, Active: true,
		},
		{
			ID: 2, Code: "EMG", Name: "Emergency Assistance Loan",
			Description:        "Fast-track assistance for medical or urgent family needs.",
			InterestRateAnnual: 6, InterestMethod: "flat", MinAmount: 2000, MaxAmount: 30000,
			MinTermMonths: 3, MaxTermMonths: 12, ProcessingFeePct: 1, RequiredCoMakers: 1,
			MinShareCapitalRatio: 0.1, BoardApprovalAbove: 25000, IsAppliance: false, Active: true,
		},
		{
			ID: 3, Code: "APP", Name: "Appliance & Gadget Loan",
			Description:        "Zero-hassle financing for Coop Mart appliances and laptops.",
			InterestRateAnnual: 10, InterestMethod: "flat", MinAmount: 5000, MaxAmount: 100000,
			MinTermMonths: 6, MaxTermMonths: 24, ProcessingFeePct: 1.5, RequiredCoMakers: 1,
			MinShareCapitalRatio: 0.15, BoardApprovalAbove: 40000, IsAppliance: true, Active: true,
		},
		{
			ID: 4, Code: "CAL", Name: "Calamity & Livelihood Loan",
			Description:        "Low-rate recovery and small-enterprise support for active members.",
			InterestRateAnnual: 4, InterestMethod: "diminishing", MinAmount: 5000, MaxAmount: 80000,
			MinTermMonths: 6, MaxTermMonths: 36, ProcessingFeePct: 0.5, RequiredCoMakers: 1,
			MinShareCapitalRatio: 0.1, BoardApprovalAbove: 50000, IsAppliance: false, Active: true,
		},
	}

	storeProducts := []StoreProduct{
		{ID: 1, SKU: "APP-REF-230", Name: "FrostFree Inverter Refrigerator 8.2 cu.ft", Category: "Appliances", RetailPrice: 24990, MemberPrice: 22490, Stock: 8, ApplianceEligible: true, WarrantyMonths: 24, Description: "Energy-saving dual-cooling inverter refrigerator with tempered glass shelves."},
		{ID: 2, SKU: "APP-AC-150", Name: "EcoCool Split-Type Inverter Aircon 1.5HP", Category: "Appliances", RetailPrice: 32500, MemberPrice: 29500, Stock: 6, ApplianceEligible: true, WarrantyMonths: 36, Description: "Whisper-quiet 1.5HP inverter air conditioner with fast cool mode."},
		{ID: 3, SKU: "APP-WM-080", Name: "TurboWash Automatic Washing Machine 8.5kg", Category: "Appliances", RetailPrice: 18500, MemberPrice: 16800, Stock: 10, ApplianceEligible: true, WarrantyMonths: 24, Description: "Top-load fully automatic washer with tub clean and air-dry spin."},
		{ID: 4, SKU: "APP-TV-055", Name: "VisionPlus 55\" 4K UHD Google Smart TV", Category: "Appliances", RetailPrice: 27900, MemberPrice: 24900, Stock: 5, ApplianceEligible: true, WarrantyMonths: 24, Description: "4K HDR display with Dolby Audio and built-in streaming apps."},
		{ID: 5, SKU: "TECH-LT-014", Name: "WorkPro 14\" Ryzen 5 Laptop (16GB / 512GB)", Category: "Tech & Work", RetailPrice: 36900, MemberPrice: 33500, Stock: 7, ApplianceEligible: true, WarrantyMonths: 12, Description: "Lightweight productivity laptop suitable for work-from-home & students."},
		{ID: 6, SKU: "GRO-RICE-25", Name: "Dinorado Premium Rice (25kg Sack)", Category: "Groceries", RetailPrice: 1650, MemberPrice: 1480, Stock: 65, ApplianceEligible: false, WarrantyMonths: 0, Description: "Fresh harvest aromatic white rice sourced directly from partner farmers."},
		{ID: 7, SKU: "GRO-OIL-05", Name: "Coop Harvest Cooking Oil (5L)", Category: "Groceries", RetailPrice: 540, MemberPrice: 485, Stock: 42, ApplianceEligible: false, WarrantyMonths: 0, Description: "Pure fortified vegetable cooking oil for household kitchens."},
		{ID: 8, SKU: "HOM-FAN-016", Name: "BreezeMax DC Inverter Stand Fan 16\"", Category: "Home & Living", RetailPrice: 2890, MemberPrice: 2490, Stock: 18, ApplianceEligible: false, WarrantyMonths: 12, Description: "12-speed brushless DC stand fan with remote control and timer."},
	}

	activeQuote := computeQuoteInternal(loanConfigs[0], 30000, 6, 0)
	activeSched := buildScheduleInternal(activeQuote, "2026-09-01")
	activeSched[0].Paid = true
	activeSched[0].PaidAt = "2026-10-01T10:15:00.000Z"
	activeSched[1].Paid = true
	activeSched[1].PaidAt = "2026-11-01T10:15:00.000Z"

	loans := []Loan{
		{
			ID: 1, LoanNumber: "LN-2026-0001", MemberID: 3, MemberName: "Carla Mendoza",
			ConfigID: 1, ConfigCode: "REG", ConfigName: "Regular Multi-Purpose Loan",
			Principal: 30000, TermMonths: 6, InterestRateAnnual: 12, InterestMethod: "diminishing",
			ProcessingFee: activeQuote.ProcessingFee, NetProceeds: activeQuote.NetProceeds,
			MonthlyPayment: activeQuote.MonthlyPayment, TotalInterest: activeQuote.TotalInterest,
			TotalPayable:     activeQuote.TotalPayable,
			RemainingBalance: round2(activeQuote.TotalPayable - activeSched[0].Total - activeSched[1].Total),
			Purpose:          "Tuition & semester books", Status: "active", StaffReviewedBy: "Marco Reyes",
			BoardVotes: []BoardVote{}, Schedule: activeSched,
			CreatedAt: "2026-08-25T09:30:00.000Z", DisbursedAt: "2026-09-01T09:00:00.000Z",
		},
		{
			ID: 2, LoanNumber: "LN-2026-0002", MemberID: 5, MemberName: "Sofia Cruz",
			ConfigID: 3, ConfigCode: "APP", ConfigName: "Appliance & Gadget Loan",
			IsAppliance: true, ApplianceProductID: 1, ApplianceName: "FrostFree Inverter Refrigerator 8.2 cu.ft", OrderID: 2,
			CashPrice: 22490, DownPayment: 2490, Principal: 20000, TermMonths: 12,
			InterestRateAnnual: 10, InterestMethod: "flat", ProcessingFee: 300, NetProceeds: 19700,
			MonthlyPayment: 1833.33, TotalInterest: 2000, TotalPayable: 22000, RemainingBalance: 22000,
			Purpose: "Appliance Loan: FrostFree Inverter Refrigerator 8.2 cu.ft",
			Status:  "awaiting_comakers", DeliveryStatus: "pending_approval",
			BoardVotes: []BoardVote{}, Schedule: []ScheduleRow{},
			CreatedAt: "2026-11-28T11:00:00.000Z",
		},
		{
			ID: 3, LoanNumber: "LN-2026-0003", MemberID: 3, MemberName: "Carla Mendoza",
			ConfigID: 1, ConfigCode: "REG", ConfigName: "Regular Multi-Purpose Loan",
			Principal: 65000, TermMonths: 12, InterestRateAnnual: 12, InterestMethod: "diminishing",
			ProcessingFee: 1300, NetProceeds: 63700, MonthlyPayment: 5775.17,
			TotalInterest: 4302.04, TotalPayable: 69302.04, RemainingBalance: 69302.04,
			Purpose: "Home solar backup installation", Status: "pending_board", StaffReviewedBy: "Marco Reyes",
			BoardVotes: []BoardVote{
				{MemberID: 1, MemberName: "Elena Santos", Vote: "approve", Note: "Good standing & ample CBU.", VotedAt: "2026-11-30T10:00:00.000Z"},
			},
			Schedule: []ScheduleRow{}, CreatedAt: "2026-11-27T15:00:00.000Z",
		},
	}

	coMakerReqs := []CoMakerRequest{
		{ID: 1, LoanID: 1, LoanNumber: "LN-2026-0001", BorrowerID: 3, BorrowerName: "Carla Mendoza", CoMakerID: 2, CoMakerName: "Marco Reyes", GuaranteedAmount: 15000, Status: "accepted", Note: "Approved co-maker commitment.", RespondedAt: "2026-08-26T08:00:00.000Z"},
		{ID: 2, LoanID: 1, LoanNumber: "LN-2026-0001", BorrowerID: 3, BorrowerName: "Carla Mendoza", CoMakerID: 6, CoMakerName: "Ramon Torres", GuaranteedAmount: 15000, Status: "accepted", Note: "Happy to co-make.", RespondedAt: "2026-08-26T09:15:00.000Z"},
		{ID: 3, LoanID: 2, LoanNumber: "LN-2026-0002", BorrowerID: 5, BorrowerName: "Sofia Cruz", CoMakerID: 3, CoMakerName: "Carla Mendoza", GuaranteedAmount: 20000, Status: "pending"},
		{ID: 4, LoanID: 3, LoanNumber: "LN-2026-0003", BorrowerID: 3, BorrowerName: "Carla Mendoza", CoMakerID: 2, CoMakerName: "Marco Reyes", GuaranteedAmount: 32500, Status: "accepted", Note: "Verified repayment capacity.", RespondedAt: "2026-11-28T09:00:00.000Z"},
		{ID: 5, LoanID: 3, LoanNumber: "LN-2026-0003", BorrowerID: 3, BorrowerName: "Carla Mendoza", CoMakerID: 4, CoMakerName: "David Lim", GuaranteedAmount: 32500, Status: "accepted", Note: "CBU ratio verified.", RespondedAt: "2026-11-28T11:30:00.000Z"},
	}

	storeOrders := []StoreOrder{
		{
			ID: 1, OrderNumber: "ORD-2026-001", MemberID: 3, MemberName: "Carla Mendoza",
			Items: []OrderItem{
				{ProductID: 6, Name: "Dinorado Premium Rice (25kg Sack)", Qty: 2, UnitPrice: 1480, Subtotal: 2960},
				{ProductID: 7, Name: "Coop Harvest Cooking Oil (5L)", Qty: 1, UnitPrice: 485, Subtotal: 485},
			},
			TotalAmount: 3445, PaymentMethod: "savings_deduct", FulfillmentType: "pickup",
			DeliveryAddress: "Coop Mart Counter", Status: "completed", CreatedAt: "2026-11-15T10:30:00.000Z",
		},
		{
			ID: 2, OrderNumber: "ORD-2026-002", MemberID: 5, MemberName: "Sofia Cruz",
			Items: []OrderItem{
				{ProductID: 1, Name: "FrostFree Inverter Refrigerator 8.2 cu.ft", Qty: 1, UnitPrice: 22490, Subtotal: 22490, ApplianceEligible: true},
			},
			TotalAmount: 22490, PaymentMethod: "appliance_loan", FulfillmentType: "delivery",
			DeliveryAddress: "41 Shaw Blvd, Mandaluyong", Status: "awaiting_loan_approval", LoanID: 2, CreatedAt: "2026-11-28T11:00:00.000Z",
		},
	}

	pettyCash := PettyCashState{
		FundLimit: 25000, Balance: 18450, LowThreshold: 5000, CustodianName: "Sofia Cruz",
		Vouchers: []PettyCashVoucher{
			{ID: 1, VoucherNo: "PCV-2026-011", RequestedByID: 2, RequestedByName: "Marco Reyes", Payee: "Metro Office Depot", Category: "Office Supplies", Purpose: "Loan voucher forms, thermal paper rolls, and toner", Amount: 3200, HasActualSpent: true, ActualSpent: 3150, ReceiptRef: "OR-88412", Status: "liquidated", ApprovedBy: "David Lim", CreatedAt: "2026-11-10T09:00:00.000Z", UpdatedAt: "2026-11-11T15:00:00.000Z"},
			{ID: 2, VoucherNo: "PCV-2026-012", RequestedByID: 5, RequestedByName: "Sofia Cruz", Payee: "QuickFix Logistics", Category: "Delivery Fuel", Purpose: "Appliance van fuel & toll for member deliveries", Amount: 3400, ReceiptRef: "TMP-9920", Status: "disbursed", ApprovedBy: "David Lim", CreatedAt: "2026-11-24T13:20:00.000Z", UpdatedAt: "2026-11-24T14:00:00.000Z"},
			{ID: 3, VoucherNo: "PCV-2026-013", RequestedByID: 5, RequestedByName: "Sofia Cruz", Payee: "Bayanihan Catering", Category: "Board Meeting", Purpose: "Refreshments for December Board & Credit Committee review", Amount: 2400, ReceiptRef: "EST-104", Status: "requested", CreatedAt: "2026-12-01T09:10:00.000Z", UpdatedAt: "2026-12-01T09:10:00.000Z"},
		},
		Replenishments: []PettyCashReplenishment{
			{ID: 1, Amount: 12000, ByName: "David Lim", Note: "November mid-month replenishment", CreatedAt: "2026-11-05T16:00:00.000Z"},
		},
	}

	resolutions := []BoardResolution{
		{
			ID: 1, Code: "RES-2026-01", Title: "Adopt 4.5% Annual Share Capital Dividend Target",
			Category: "Dividends & Savings", Summary: "Authorize Treasurer to target a 4.5% annual share capital dividend and 2.5% regular savings interest rate for year-end distribution.",
			ProposedBy: "David Lim", Status: "passed", CreatedAt: "2026-11-11T09:00:00.000Z",
			Votes: []BoardVote{
				{MemberID: 1, MemberName: "Elena Santos", Vote: "approve", Note: "Supports member retention.", VotedAt: "2026-11-12T10:00:00.000Z"},
				{MemberID: 4, MemberName: "David Lim", Vote: "approve", Note: "Covered by net surplus.", VotedAt: "2026-11-12T10:05:00.000Z"},
				{MemberID: 6, MemberName: "Ramon Torres", Vote: "approve", Note: "Concur.", VotedAt: "2026-11-12T10:20:00.000Z"},
			},
		},
		{
			ID: 2, Code: "RES-2026-02", Title: "Increase Petty Cash Fund Ceiling from ₱25,000 to ₱35,000",
			Category: "Treasury & Petty Cash", Summary: "Expand revolving petty cash fund ceiling to accommodate higher Coop Mart delivery volume.",
			ProposedBy: "Elena Santos", Status: "open", CreatedAt: "2026-11-29T09:00:00.000Z",
			Votes: []BoardVote{
				{MemberID: 1, MemberName: "Elena Santos", Vote: "approve", Note: "Necessary for Q4 delivery volume.", VotedAt: "2026-11-29T09:30:00.000Z"},
			},
		},
		{
			ID: 3, Code: "RES-2026-03", Title: "Approve 2026 General Assembly Raffle Budget (₱60,000)",
			Category: "Member Engagement", Summary: "Allocate ₱60,000 from Member Welfare Reserve for prizes in the Annual General Assembly Grand Raffle.",
			ProposedBy: "Ramon Torres", Status: "open", CreatedAt: "2026-11-30T10:45:00.000Z",
			Votes: []BoardVote{
				{MemberID: 6, MemberName: "Ramon Torres", Vote: "approve", Note: "Boosts savings & store patronage.", VotedAt: "2026-11-30T11:00:00.000Z"},
			},
		},
	}

	raffles := []RaffleCampaign{
		{
			ID: 1, Title: "Annual General Assembly Grand Raffle 2026",
			Description: "Every ₱5,000 in Share Capital or Savings earns 1 official raffle stub!",
			DrawDate:    "2026-12-20", Status: "open",
			Prizes: []RafflePrize{
				{Tier: "Grand Prize", PrizeName: "55\" 4K UHD Google Smart TV"},
				{Tier: "2nd Prize", PrizeName: "₱15,000 Savings Credit"},
				{Tier: "3rd Prize", PrizeName: "Coop Mart ₱5,000 Grocery Basket"},
			},
			Tickets: []RaffleTicket{
				{ID: 1, TicketNo: "GA26-0001", MemberID: 1, MemberName: "Elena Santos", Reason: "Share Capital Loyalty", IssuedAt: "2026-11-20T09:00:00.000Z"},
				{ID: 2, TicketNo: "GA26-0002", MemberID: 1, MemberName: "Elena Santos", Reason: "Share Capital Loyalty", IssuedAt: "2026-11-20T09:00:00.000Z"},
				{ID: 3, TicketNo: "GA26-0003", MemberID: 2, MemberName: "Marco Reyes", Reason: "Early Bird Member", IssuedAt: "2026-11-20T09:05:00.000Z"},
				{ID: 4, TicketNo: "GA26-0004", MemberID: 3, MemberName: "Carla Mendoza", Reason: "Store Patronage", IssuedAt: "2026-11-20T09:10:00.000Z"},
				{ID: 5, TicketNo: "GA26-0005", MemberID: 3, MemberName: "Carla Mendoza", Reason: "On-Time Loan Payor", IssuedAt: "2026-11-20T09:12:00.000Z"},
				{ID: 6, TicketNo: "GA26-0006", MemberID: 4, MemberName: "David Lim", Reason: "Share Capital Loyalty", IssuedAt: "2026-11-20T09:15:00.000Z"},
				{ID: 7, TicketNo: "GA26-0007", MemberID: 5, MemberName: "Sofia Cruz", Reason: "Staff Welfare Bonus", IssuedAt: "2026-11-20T09:20:00.000Z"},
				{ID: 8, TicketNo: "GA26-0008", MemberID: 6, MemberName: "Ramon Torres", Reason: "Share Capital Loyalty", IssuedAt: "2026-11-20T09:25:00.000Z"},
			},
		},
		{
			ID: 2, Title: "Mid-Year Savers Loyalty Draw",
			Description: "Mid-year appreciation draw for active savers with zero late loan payments.",
			DrawDate:    "2026-07-15", Status: "completed",
			Prizes: []RafflePrize{
				{Tier: "1st Prize", PrizeName: "₱10,000 Time Deposit Boost", WinnerTicketNo: "MY26-0004", WinnerMemberID: 3, WinnerName: "Carla Mendoza", DrawnAt: "2026-07-15T16:00:00.000Z"},
				{Tier: "2nd Prize", PrizeName: "BreezeMax DC Inverter Stand Fan", WinnerTicketNo: "MY26-0002", WinnerMemberID: 2, WinnerName: "Marco Reyes", DrawnAt: "2026-07-15T16:05:00.000Z"},
			},
			Tickets: []RaffleTicket{
				{ID: 1, TicketNo: "MY26-0001", MemberID: 1, MemberName: "Elena Santos", Reason: "Mid-Year Saver", IssuedAt: "2026-07-01T09:00:00.000Z"},
				{ID: 2, TicketNo: "MY26-0002", MemberID: 2, MemberName: "Marco Reyes", Reason: "Mid-Year Saver", IssuedAt: "2026-07-01T09:00:00.000Z"},
				{ID: 3, TicketNo: "MY26-0003", MemberID: 6, MemberName: "Ramon Torres", Reason: "Mid-Year Saver", IssuedAt: "2026-07-01T09:00:00.000Z"},
				{ID: 4, TicketNo: "MY26-0004", MemberID: 3, MemberName: "Carla Mendoza", Reason: "Mid-Year Saver", IssuedAt: "2026-07-01T09:00:00.000Z"},
			},
		},
	}

	savingsTxns := []SavingsTxn{
		{ID: 1, MemberID: 3, MemberName: "Carla Mendoza", AccountType: "share_capital", TxnType: "deposit", Amount: 32000, BalanceAfter: 32000, Reference: "CBU-INIT", Note: "Initial & monthly CBU buildup", CreatedAt: "2026-08-01T09:00:00.000Z"},
		{ID: 2, MemberID: 3, MemberName: "Carla Mendoza", AccountType: "regular_savings", TxnType: "loan_disbursement", Amount: 29400, BalanceAfter: 29400, Reference: "LN-2026-0001", Note: "Net proceeds credited (fee ₱600)", CreatedAt: "2026-09-01T09:00:00.000Z"},
		{ID: 3, MemberID: 3, MemberName: "Carla Mendoza", AccountType: "regular_savings", TxnType: "loan_repayment", Amount: -5176.45, BalanceAfter: 24223.55, Reference: "LN-2026-0001", Note: "Installment #1 payment from savings", CreatedAt: "2026-10-01T10:15:00.000Z"},
		{ID: 4, MemberID: 3, MemberName: "Carla Mendoza", AccountType: "regular_savings", TxnType: "loan_repayment", Amount: -5176.45, BalanceAfter: 19047.10, Reference: "LN-2026-0001", Note: "Installment #2 payment from savings", CreatedAt: "2026-11-01T10:15:00.000Z"},
		{ID: 5, MemberID: 3, MemberName: "Carla Mendoza", AccountType: "regular_savings", TxnType: "store_purchase", Amount: -3445, BalanceAfter: 19800, Reference: "ORD-2026-001", Note: "Coop Mart rice & cooking oil", CreatedAt: "2026-11-15T10:30:00.000Z"},
		{ID: 6, MemberID: 1, MemberName: "Elena Santos", AccountType: "share_capital", TxnType: "deposit", Amount: 85000, BalanceAfter: 85000, Reference: "CBU-2026", Note: "Share capital contributions", CreatedAt: "2026-10-10T09:00:00.000Z"},
		{ID: 7, MemberID: 2, MemberName: "Marco Reyes", AccountType: "regular_savings", TxnType: "deposit", Amount: 26500, BalanceAfter: 26500, Reference: "SAV-2026", Note: "Payroll savings allocation", CreatedAt: "2026-11-05T09:00:00.000Z"},
	}

	auditLogs := []AuditLog{
		{ID: 1, ActorName: "Elena Santos", Action: "BOARD_RESOLUTION", Target: "RES-2026-01", Detail: "Passed 4.5% dividend target resolution", CreatedAt: "2026-11-12T10:20:00.000Z"},
		{ID: 2, ActorName: "Marco Reyes", Action: "LOAN_REVIEW", Target: "LN-2026-0003", Detail: "Endorsed ₱65,000 loan to Board for approval", CreatedAt: "2026-11-29T16:10:00.000Z"},
		{ID: 3, ActorName: "Lia Navarro", Action: "MEMBER_SIGNUP", Target: "COOP-2026-007", Detail: "New membership application submitted", CreatedAt: "2026-11-29T14:20:00.000Z"},
	}

	return &dbFile{
		NextIDs: NextIDs{
			Member: 8, LoanConfig: 5, Loan: 4, CoMaker: 6, Product: 9, Order: 3,
			Voucher: 4, Replenishment: 2, Resolution: 4, Raffle: 3, Ticket: 15, Txn: 8, Audit: 4,
		},
		Treasury: Treasury{
			CashOnHand: 420000, InterestEarned: 18450, FeesEarned: 3250, StoreRevenue: 48920, DividendsPaid: 12400,
		},
		Sessions:         map[string]SessionRecord{},
		Members:          members,
		LoanConfigs:      loanConfigs,
		Loans:            loans,
		CoMakerRequests:  coMakerReqs,
		StoreProducts:    storeProducts,
		StoreOrders:      storeOrders,
		PettyCash:        pettyCash,
		BoardResolutions: resolutions,
		Raffles:          raffles,
		SavingsTxns:      savingsTxns,
		AuditLogs:        auditLogs,
	}
}
