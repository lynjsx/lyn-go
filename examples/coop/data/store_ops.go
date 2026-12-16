package data

import (
	"crypto/rand"
	"fmt"
	"math"
	"math/big"
	"strings"

	"github.com/lyn-framework/lyn-go/lyn"
	"github.com/lyn-framework/lyn-go/src/auth"
)

// --- Online Store (Coop Mart) ---

func getStoreDataLocked(d *dbFile, memberID int) StorePageData {
	m := findMemberPtr(d, memberID)
	if m == nil {
		return StorePageData{}
	}
	prods := append([]StoreProduct{}, d.StoreProducts...)
	orders := make([]StoreOrder, 0)
	allOrders := make([]StoreOrder, 0)
	for i := len(d.StoreOrders) - 1; i >= 0; i-- {
		o := d.StoreOrders[i]
		allOrders = append(allOrders, o)
		if o.MemberID == memberID {
			orders = append(orders, o)
		}
	}
	peers := make([]Member, 0)
	for _, mem := range d.Members {
		if mem.Status == "active" && mem.ID != memberID {
			peers = append(peers, sanitizeMember(mem))
		}
	}
	var appCfg LoanConfig
	for _, c := range d.LoanConfigs {
		if c.IsAppliance && c.Active {
			appCfg = c
			break
		}
	}
	return StorePageData{
		Member:          sanitizeMember(*m),
		Products:        prods,
		Orders:          orders,
		AllOrders:       allOrders,
		Peers:           peers,
		ApplianceConfig: appCfg,
	}
}

func GetStoreData(memberID int) StorePageData {
	storeMu.Lock()
	defer storeMu.Unlock()
	return getStoreDataLocked(loadLocked(), memberID)
}

func PlaceStoreOrder(memberID int, items []CartItem, paymentMethod, fulfillmentType, deliveryAddress string, loanTermMonths int, downPayment float64, coMakerIDs []int) StoreActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	m := findMemberPtr(d, memberID)
	if m == nil || m.Status != "active" {
		return StoreActionResult{OK: false, Error: "Active member required."}
	}
	if len(items) == 0 {
		return StoreActionResult{OK: false, Error: "Your cart is empty."}
	}
	orderItems := make([]OrderItem, 0, len(items))
	var total float64
	for _, ci := range items {
		if ci.Qty <= 0 {
			continue
		}
		prod := findProductPtr(d, ci.ProductID)
		if prod == nil {
			return StoreActionResult{OK: false, Error: "One or more cart items no longer exist."}
		}
		if prod.Stock < ci.Qty {
			return StoreActionResult{OK: false, Error: fmt.Sprintf("Not enough stock for %s (%d left).", prod.Name, prod.Stock)}
		}
		sub := round2(prod.MemberPrice * float64(ci.Qty))
		total = round2(total + sub)
		orderItems = append(orderItems, OrderItem{
			ProductID:         prod.ID,
			Name:              prod.Name,
			Qty:               ci.Qty,
			UnitPrice:         prod.MemberPrice,
			Subtotal:          sub,
			ApplianceEligible: prod.ApplianceEligible,
		})
	}
	if len(orderItems) == 0 {
		return StoreActionResult{OK: false, Error: "Your cart is empty."}
	}

	addr := strings.TrimSpace(deliveryAddress)
	if fulfillmentType != "delivery" {
		fulfillmentType = "pickup"
		addr = "Coop Mart Counter"
	} else if addr == "" {
		addr = m.Address
	}

	orderID := d.NextIDs.Order
	d.NextIDs.Order++
	orderNo := fmt.Sprintf("ORD-2026-%03d", orderID)

	orderStatus := "pending_fulfillment"
	var loanID int
	var loanNo string

	switch paymentMethod {
	case "savings_deduct":
		if m.RegularSavings < total {
			return StoreActionResult{OK: false, Error: fmt.Sprintf("Insufficient Regular Savings (need ₱%s, have ₱%s).", lyn.FormatNumber(total, 2), lyn.FormatNumber(m.RegularSavings, 2))}
		}
		m.RegularSavings = round2(m.RegularSavings - total)
		d.Treasury.StoreRevenue = round2(d.Treasury.StoreRevenue + total)
		appendTxn(d, m, "regular_savings", "store_purchase", -total, m.RegularSavings, orderNo, "Coop Mart order "+orderNo)
	case "cash_pickup":
		d.Treasury.StoreRevenue = round2(d.Treasury.StoreRevenue + total)
		d.Treasury.CashOnHand = round2(d.Treasury.CashOnHand + total)
	case "appliance_loan":
		if len(orderItems) != 1 || orderItems[0].Qty != 1 || !orderItems[0].ApplianceEligible {
			return StoreActionResult{OK: false, Error: "Appliance loan checkout applies to a single eligible appliance."}
		}
		var appCfgID int
		for _, c := range d.LoanConfigs {
			if c.IsAppliance && c.Active {
				appCfgID = c.ID
				break
			}
		}
		if appCfgID == 0 {
			return StoreActionResult{OK: false, Error: "No active Appliance Loan product configured."}
		}
		financed := round2(math.Max(1000, total-downPayment))
		loan, errMsg := applyLoanLocked(d, memberID, appCfgID, orderItems[0].ProductID, orderID, financed, loanTermMonths, downPayment, "Coop Mart Appliance: "+orderItems[0].Name, coMakerIDs)
		if errMsg != "" {
			d.NextIDs.Order-- // roll back order sequence
			return StoreActionResult{OK: false, Error: errMsg}
		}
		loanID = loan.ID
		loanNo = loan.LoanNumber
		orderStatus = "awaiting_loan_approval"
	default:
		return StoreActionResult{OK: false, Error: "Invalid payment method."}
	}

	// Deduct inventory
	for _, oi := range orderItems {
		if prod := findProductPtr(d, oi.ProductID); prod != nil {
			prod.Stock -= oi.Qty
		}
	}
	m.RewardPoints += int(total / 100)

	order := StoreOrder{
		ID:              orderID,
		OrderNumber:     orderNo,
		MemberID:        m.ID,
		MemberName:      m.Name,
		Items:           orderItems,
		TotalAmount:     total,
		PaymentMethod:   paymentMethod,
		FulfillmentType: fulfillmentType,
		DeliveryAddress: addr,
		Status:          orderStatus,
		LoanID:          loanID,
		CreatedAt:       nowISO(),
	}
	d.StoreOrders = append(d.StoreOrders, order)
	appendAudit(d, m.Name, "STORE_ORDER", orderNo, fmt.Sprintf("Placed order for ₱%s (%s)", lyn.FormatNumber(total, 2), paymentMethod))
	saveLocked(d)
	return StoreActionResult{OK: true, OrderNumber: orderNo, LoanNumber: loanNo, Data: getStoreDataLocked(d, memberID)}
}

func UpdateOrderStatus(actorID, orderID int, status string) StoreActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	actor := findMemberPtr(d, actorID)
	if !isStaff(actor) {
		return StoreActionResult{OK: false, Error: "Staff authorization required."}
	}
	var order *StoreOrder
	for i := range d.StoreOrders {
		if d.StoreOrders[i].ID == orderID {
			order = &d.StoreOrders[i]
			break
		}
	}
	if order == nil {
		return StoreActionResult{OK: false, Error: "Order not found."}
	}
	order.Status = status
	appendAudit(d, actor.Name, "ORDER_STATUS", order.OrderNumber, "Updated order status to "+status)
	saveLocked(d)
	return StoreActionResult{OK: true, Data: getStoreDataLocked(d, actorID)}
}

// --- Raffle Draws (crypto/rand) ---

func getRafflesDataLocked(d *dbFile, memberID int) RafflesPageData {
	actor := findMemberPtr(d, memberID)
	if actor == nil {
		return RafflesPageData{}
	}
	raffles := make([]RaffleCampaign, 0, len(d.Raffles))
	for _, r := range d.Raffles {
		if r.Prizes == nil {
			r.Prizes = []RafflePrize{}
		}
		if r.Tickets == nil {
			r.Tickets = []RaffleTicket{}
		}
		raffles = append(raffles, r)
	}
	active := make([]Member, 0)
	for _, m := range d.Members {
		if m.Status == "active" {
			active = append(active, sanitizeMember(m))
		}
	}
	return RafflesPageData{
		Actor:         sanitizeMember(*actor),
		Raffles:       raffles,
		ActiveMembers: active,
	}
}

func GetRafflesData(memberID int) RafflesPageData {
	storeMu.Lock()
	defer storeMu.Unlock()
	return getRafflesDataLocked(loadLocked(), memberID)
}

func CreateRaffleCampaign(actorID int, title, description, drawDate, prizesText string) RaffleActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	actor := findMemberPtr(d, actorID)
	if !isStaff(actor) {
		return RaffleActionResult{OK: false, Error: "Staff or Board authorization required."}
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return RaffleActionResult{OK: false, Error: "Campaign title is required."}
	}
	prizes := make([]RafflePrize, 0)
	for idx, line := range strings.Split(prizesText, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		tier := fmt.Sprintf("Prize #%d", idx+1)
		name := line
		if left, right, ok := strings.Cut(line, ":"); ok {
			tier = strings.TrimSpace(left)
			name = strings.TrimSpace(right)
		}
		prizes = append(prizes, RafflePrize{Tier: tier, PrizeName: name})
	}
	if len(prizes) == 0 {
		return RaffleActionResult{OK: false, Error: "Specify at least one prize."}
	}
	id := d.NextIDs.Raffle
	d.NextIDs.Raffle++
	d.Raffles = append([]RaffleCampaign{{
		ID:          id,
		Title:       title,
		Description: strings.TrimSpace(description),
		DrawDate:    strings.TrimSpace(drawDate),
		Status:      "open",
		Prizes:      prizes,
		Tickets:     []RaffleTicket{},
	}}, d.Raffles...)
	appendAudit(d, actor.Name, "RAFFLE_CREATED", fmt.Sprintf("RAFFLE-%d", id), title)
	saveLocked(d)
	return RaffleActionResult{OK: true, Data: getRafflesDataLocked(d, actorID)}
}

func IssueRaffleTickets(actorID, campaignID, targetMemberID, count int, reason string) RaffleActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	actor := findMemberPtr(d, actorID)
	if !isStaff(actor) {
		return RaffleActionResult{OK: false, Error: "Staff or Board authorization required."}
	}
	if count < 1 || count > 50 {
		return RaffleActionResult{OK: false, Error: "Ticket count must be between 1 and 50."}
	}
	target := findMemberPtr(d, targetMemberID)
	if target == nil || target.Status != "active" {
		return RaffleActionResult{OK: false, Error: "Active target member not found."}
	}
	var camp *RaffleCampaign
	for i := range d.Raffles {
		if d.Raffles[i].ID == campaignID {
			camp = &d.Raffles[i]
			break
		}
	}
	if camp == nil || camp.Status != "open" {
		return RaffleActionResult{OK: false, Error: "Open raffle campaign not found."}
	}
	if strings.TrimSpace(reason) == "" {
		reason = "Member Promo Bonus"
	}
	for i := 0; i < count; i++ {
		tid := d.NextIDs.Ticket
		d.NextIDs.Ticket++
		camp.Tickets = append(camp.Tickets, RaffleTicket{
			ID:         tid,
			TicketNo:   fmt.Sprintf("RF%d-%04d", camp.ID, tid),
			MemberID:   target.ID,
			MemberName: target.Name,
			Reason:     strings.TrimSpace(reason),
			IssuedAt:   nowISO(),
		})
	}
	appendAudit(d, actor.Name, "RAFFLE_TICKETS", camp.Title, fmt.Sprintf("Issued %d stub(s) to %s", count, target.Name))
	saveLocked(d)
	return RaffleActionResult{OK: true, Issued: count, Data: getRafflesDataLocked(d, actorID)}
}

func BulkIssueSavingsTickets(actorID, campaignID int, amountPerTicket float64) RaffleActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	actor := findMemberPtr(d, actorID)
	if !isStaff(actor) {
		return RaffleActionResult{OK: false, Error: "Staff or Board authorization required."}
	}
	if amountPerTicket < 500 {
		amountPerTicket = 10000
	}
	var camp *RaffleCampaign
	for i := range d.Raffles {
		if d.Raffles[i].ID == campaignID {
			camp = &d.Raffles[i]
			break
		}
	}
	if camp == nil || camp.Status != "open" {
		return RaffleActionResult{OK: false, Error: "Open raffle campaign not found."}
	}
	totalIssued := 0
	for _, m := range d.Members {
		if m.Status != "active" {
			continue
		}
		elig := int((m.ShareCapital + m.RegularSavings) / amountPerTicket)
		if elig < 1 {
			continue
		}
		if elig > 10 {
			elig = 10
		}
		for i := 0; i < elig; i++ {
			tid := d.NextIDs.Ticket
			d.NextIDs.Ticket++
			camp.Tickets = append(camp.Tickets, RaffleTicket{
				ID:         tid,
				TicketNo:   fmt.Sprintf("RF%d-%04d", camp.ID, tid),
				MemberID:   m.ID,
				MemberName: m.Name,
				Reason:     fmt.Sprintf("Bulk Savings (1 per ₱%s)", lyn.FormatNumber(amountPerTicket, 0)),
				IssuedAt:   nowISO(),
			})
			totalIssued++
		}
	}
	appendAudit(d, actor.Name, "RAFFLE_BULK_ISSUE", camp.Title, fmt.Sprintf("Bulk-issued %d tickets", totalIssued))
	saveLocked(d)
	return RaffleActionResult{OK: true, TotalIssued: totalIssued, Data: getRafflesDataLocked(d, actorID)}
}

func DrawRafflePrize(actorID, campaignID, prizeIdx int) RaffleActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	actor := findMemberPtr(d, actorID)
	if !isStaff(actor) {
		return RaffleActionResult{OK: false, Error: "Staff or Board authorization required."}
	}
	var camp *RaffleCampaign
	for i := range d.Raffles {
		if d.Raffles[i].ID == campaignID {
			camp = &d.Raffles[i]
			break
		}
	}
	if camp == nil || prizeIdx < 0 || prizeIdx >= len(camp.Prizes) {
		return RaffleActionResult{OK: false, Error: "Raffle prize not found."}
	}
	prize := &camp.Prizes[prizeIdx]
	if prize.WinnerTicketNo != "" {
		return RaffleActionResult{OK: false, Error: "This prize has already been drawn."}
	}
	usedTickets := map[string]bool{}
	for _, p := range camp.Prizes {
		if p.WinnerTicketNo != "" {
			usedTickets[p.WinnerTicketNo] = true
		}
	}
	pool := make([]RaffleTicket, 0, len(camp.Tickets))
	for _, t := range camp.Tickets {
		if !usedTickets[t.TicketNo] {
			pool = append(pool, t)
		}
	}
	if len(pool) == 0 {
		return RaffleActionResult{OK: false, Error: "No eligible raffle tickets remaining in drum."}
	}
	nBig, err := rand.Int(rand.Reader, big.NewInt(int64(len(pool))))
	if err != nil {
		return RaffleActionResult{OK: false, Error: "Random generator error."}
	}
	pick := pool[int(nBig.Int64())]
	prize.WinnerTicketNo = pick.TicketNo
	prize.WinnerMemberID = pick.MemberID
	prize.WinnerName = pick.MemberName
	prize.DrawnAt = nowISO()

	allDrawn := true
	for _, p := range camp.Prizes {
		if p.WinnerTicketNo == "" {
			allDrawn = false
			break
		}
	}
	if allDrawn {
		camp.Status = "completed"
	}
	appendAudit(d, actor.Name, "RAFFLE_DRAW", pick.TicketNo, fmt.Sprintf("%s won %s (%s)", pick.MemberName, prize.PrizeName, prize.Tier))
	saveLocked(d)
	return RaffleActionResult{
		OK:             true,
		WinnerTicketNo: pick.TicketNo,
		WinnerName:     pick.MemberName,
		WinnerPrize:    prize.PrizeName,
		Data:           getRafflesDataLocked(d, actorID),
	}
}

// --- Approvals Queue ---

func getApprovalsDataLocked(d *dbFile, memberID int) ApprovalsPageData {
	actor := findMemberPtr(d, memberID)
	if actor == nil {
		return ApprovalsPageData{}
	}
	pendingM := make([]Member, 0)
	for _, m := range d.Members {
		if m.Status == "pending" {
			pendingM = append(pendingM, sanitizeMember(m))
		}
	}
	staffLoans := make([]Loan, 0)
	boardLoans := make([]Loan, 0)
	awaitingCM := make([]Loan, 0)
	for i := len(d.Loans) - 1; i >= 0; i-- {
		l := d.Loans[i]
		if l.BoardVotes == nil {
			l.BoardVotes = []BoardVote{}
		}
		if l.Schedule == nil {
			l.Schedule = []ScheduleRow{}
		}
		switch l.Status {
		case "pending_staff", "approved":
			staffLoans = append(staffLoans, l)
		case "pending_board":
			boardLoans = append(boardLoans, l)
		case "awaiting_comakers":
			awaitingCM = append(awaitingCM, l)
		}
	}
	pcQueue := make([]PettyCashVoucher, 0)
	for _, v := range d.PettyCash.Vouchers {
		if v.Status == "requested" || v.Status == "approved" {
			pcQueue = append(pcQueue, v)
		}
	}
	return ApprovalsPageData{
		Actor:               sanitizeMember(*actor),
		PendingMembers:      pendingM,
		StaffLoanQueue:      staffLoans,
		BoardLoanQueue:      boardLoans,
		PettyCashQueue:      pcQueue,
		AwaitingCoMakerLoan: awaitingCM,
		CoMakerRequests:     append([]CoMakerRequest{}, d.CoMakerRequests...),
	}
}

func GetApprovalsData(memberID int) ApprovalsPageData {
	storeMu.Lock()
	defer storeMu.Unlock()
	return getApprovalsDataLocked(loadLocked(), memberID)
}

func ApproveMemberSignup(actorID, targetID int, decision string) ApprovalsActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	actor := findMemberPtr(d, actorID)
	if !isStaff(actor) {
		return ApprovalsActionResult{OK: false, Error: "Staff or Board authorization required."}
	}
	target := findMemberPtr(d, targetID)
	if target == nil || target.Status != "pending" {
		return ApprovalsActionResult{OK: false, Error: "Pending member application not found."}
	}
	if decision == "approve" {
		target.Status = "active"
		target.ApprovedBy = actor.Name
		target.ApprovedAt = nowISO()
		if target.PledgedShareCapital > 0 {
			target.ShareCapital = round2(target.ShareCapital + target.PledgedShareCapital)
			d.Treasury.CashOnHand = round2(d.Treasury.CashOnHand + target.PledgedShareCapital)
			appendTxn(d, target, "share_capital", "deposit", target.PledgedShareCapital, target.ShareCapital, "CBU-INIT", "Initial membership Share Capital")
		}
		appendAudit(d, actor.Name, "MEMBER_APPROVED", target.MemberCode, "Approved "+target.Name)
	} else {
		target.Status = "rejected"
		appendAudit(d, actor.Name, "MEMBER_REJECTED", target.MemberCode, "Rejected "+target.Name)
	}
	saveLocked(d)
	return ApprovalsActionResult{OK: true, Data: getApprovalsDataLocked(d, actorID)}
}

func ReviewLoanStaff(actorID, loanID int, decision, note string) ApprovalsActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	actor := findMemberPtr(d, actorID)
	if !isStaff(actor) {
		return ApprovalsActionResult{OK: false, Error: "Staff or Board authorization required."}
	}
	loan := findLoanPtr(d, loanID)
	if loan == nil || loan.Status != "pending_staff" {
		return ApprovalsActionResult{OK: false, Error: "Loan is not awaiting staff review."}
	}
	loan.StaffReviewedBy = actor.Name
	if decision == "reject" {
		loan.Status = "rejected"
		if strings.TrimSpace(note) != "" {
			loan.RejectionReason = strings.TrimSpace(note)
		} else {
			loan.RejectionReason = "Declined by Credit Officer " + actor.Name
		}
		appendAudit(d, actor.Name, "LOAN_REJECTED", loan.LoanNumber, loan.RejectionReason)
	} else {
		cfg := findLoanConfigPtr(d, loan.ConfigID)
		if cfg != nil && loan.Principal > cfg.BoardApprovalAbove {
			loan.Status = "pending_board"
			appendAudit(d, actor.Name, "LOAN_TO_BOARD", loan.LoanNumber, "Endorsed to Board of Directors")
		} else {
			loan.Status = "approved"
			if loan.IsAppliance {
				loan.DeliveryStatus = "approved_for_release"
			}
			appendAudit(d, actor.Name, "LOAN_APPROVED", loan.LoanNumber, "Approved by staff "+actor.Name)
		}
	}
	saveLocked(d)
	return ApprovalsActionResult{OK: true, Data: getApprovalsDataLocked(d, actorID)}
}

func reviewLoanBoardLocked(d *dbFile, actorID, loanID int, vote, note string) string {
	actor := findMemberPtr(d, actorID)
	if actor == nil || !actor.IsDirector {
		return "Only elected Board Directors can cast loan votes."
	}
	loan := findLoanPtr(d, loanID)
	if loan == nil || loan.Status != "pending_board" {
		return "Loan is not awaiting Board vote."
	}
	for _, v := range loan.BoardVotes {
		if v.MemberID == actorID {
			return "You have already voted on this loan."
		}
	}
	loan.BoardVotes = append(loan.BoardVotes, BoardVote{
		MemberID:   actor.ID,
		MemberName: actor.Name,
		Vote:       vote,
		Note:       strings.TrimSpace(note),
		VotedAt:    nowISO(),
	})
	quorum := directorQuorum(d)
	approves, rejects := 0, 0
	for _, v := range loan.BoardVotes {
		if v.Vote == "approve" {
			approves++
		} else if v.Vote == "reject" {
			rejects++
		}
	}
	if approves >= quorum {
		loan.Status = "approved"
		if loan.IsAppliance {
			loan.DeliveryStatus = "approved_for_release"
		}
		appendAudit(d, actor.Name, "BOARD_LOAN_APPROVED", loan.LoanNumber, fmt.Sprintf("Board quorum reached (%d/%d)", approves, quorum))
	} else if rejects >= quorum {
		loan.Status = "rejected"
		loan.RejectionReason = "Rejected by Board majority vote."
		appendAudit(d, actor.Name, "BOARD_LOAN_REJECTED", loan.LoanNumber, "Rejected by Board majority")
	} else {
		appendAudit(d, actor.Name, "BOARD_LOAN_VOTE", loan.LoanNumber, fmt.Sprintf("%s voted %s", actor.Name, vote))
	}
	return ""
}

func ReviewLoanBoardForApprovals(actorID, loanID int, vote, note string) ApprovalsActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	if errMsg := reviewLoanBoardLocked(d, actorID, loanID, vote, note); errMsg != "" {
		return ApprovalsActionResult{OK: false, Error: errMsg}
	}
	saveLocked(d)
	return ApprovalsActionResult{OK: true, Data: getApprovalsDataLocked(d, actorID)}
}

func DisburseLoan(actorID, loanID int) ApprovalsActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	actor := findMemberPtr(d, actorID)
	if !isStaff(actor) {
		return ApprovalsActionResult{OK: false, Error: "Staff or Board authorization required."}
	}
	loan := findLoanPtr(d, loanID)
	if loan == nil || loan.Status != "approved" {
		return ApprovalsActionResult{OK: false, Error: "Loan must be approved before disbursement."}
	}
	borrower := findMemberPtr(d, loan.MemberID)
	if borrower == nil {
		return ApprovalsActionResult{OK: false, Error: "Borrower not found."}
	}
	q := LoanQuote{
		Principal:          loan.Principal,
		TermMonths:         loan.TermMonths,
		InterestRateAnnual: loan.InterestRateAnnual,
		InterestMethod:     loan.InterestMethod,
		TotalInterest:      loan.TotalInterest,
		MonthlyPayment:     loan.MonthlyPayment,
	}
	loan.Schedule = buildScheduleInternal(q, todayStr())
	loan.Status = "active"
	loan.DisbursedAt = nowISO()
	d.Treasury.FeesEarned = round2(d.Treasury.FeesEarned + loan.ProcessingFee)
	d.Treasury.CashOnHand = round2(math.Max(0, d.Treasury.CashOnHand-loan.NetProceeds))

	if loan.IsAppliance {
		loan.DeliveryStatus = "approved_for_release"
		if loan.OrderID > 0 {
			for i := range d.StoreOrders {
				if d.StoreOrders[i].ID == loan.OrderID {
					d.StoreOrders[i].Status = "ready_for_release"
					break
				}
			}
		}
		appendTxn(d, borrower, "regular_savings", "appliance_loan_release", 0, borrower.RegularSavings, loan.LoanNumber, "Appliance loan activated: "+loan.ApplianceName)
	} else {
		borrower.RegularSavings = round2(borrower.RegularSavings + loan.NetProceeds)
		appendTxn(d, borrower, "regular_savings", "loan_disbursement", loan.NetProceeds, borrower.RegularSavings, loan.LoanNumber, fmt.Sprintf("Net proceeds credited (fee ₱%s)", lyn.FormatNumber(loan.ProcessingFee, 2)))
	}
	appendAudit(d, actor.Name, "LOAN_DISBURSED", loan.LoanNumber, fmt.Sprintf("Disbursed ₱%s to %s", lyn.FormatNumber(loan.Principal, 2), borrower.Name))
	saveLocked(d)
	return ApprovalsActionResult{OK: true, Data: getApprovalsDataLocked(d, actorID)}
}

// --- Petty Cash ---

func getPettyCashDataLocked(d *dbFile, memberID int) PettyCashPageData {
	actor := findMemberPtr(d, memberID)
	if actor == nil {
		return PettyCashPageData{}
	}
	pc := d.PettyCash
	if pc.Vouchers == nil {
		pc.Vouchers = []PettyCashVoucher{}
	}
	if pc.Replenishments == nil {
		pc.Replenishments = []PettyCashReplenishment{}
	}
	return PettyCashPageData{Actor: sanitizeMember(*actor), PettyCash: pc}
}

func GetPettyCashData(memberID int) PettyCashPageData {
	storeMu.Lock()
	defer storeMu.Unlock()
	return getPettyCashDataLocked(loadLocked(), memberID)
}

func CreatePettyCashVoucher(actorID int, payee, category string, amount float64, purpose, receiptRef string) PettyCashActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	actor := findMemberPtr(d, actorID)
	if !isStaff(actor) {
		return PettyCashActionResult{OK: false, Error: "Only Employees or Directors can request petty cash vouchers."}
	}
	payee = strings.TrimSpace(payee)
	purpose = strings.TrimSpace(purpose)
	amount = round2(amount)
	if payee == "" || purpose == "" || amount < 50 {
		return PettyCashActionResult{OK: false, Error: "Enter payee, purpose, and amount ≥ ₱50."}
	}
	id := d.NextIDs.Voucher
	d.NextIDs.Voucher++
	v := PettyCashVoucher{
		ID:              id,
		VoucherNo:       fmt.Sprintf("PCV-2026-%03d", id+10),
		RequestedByID:   actor.ID,
		RequestedByName: actor.Name,
		Payee:           payee,
		Category:        strings.TrimSpace(category),
		Purpose:         purpose,
		Amount:          amount,
		ReceiptRef:      strings.TrimSpace(receiptRef),
		Status:          "requested",
		CreatedAt:       nowISO(),
		UpdatedAt:       nowISO(),
	}
	d.PettyCash.Vouchers = append([]PettyCashVoucher{v}, d.PettyCash.Vouchers...)
	appendAudit(d, actor.Name, "PCV_REQUESTED", v.VoucherNo, fmt.Sprintf("Requested ₱%s for %s", lyn.FormatNumber(amount, 2), payee))
	saveLocked(d)
	return PettyCashActionResult{OK: true, Data: getPettyCashDataLocked(d, actorID)}
}

func actionPettyCashLocked(d *dbFile, actorID, voucherID int, action string, actualSpent float64, receiptRef string) string {
	actor := findMemberPtr(d, actorID)
	if !isStaff(actor) {
		return "Staff or Board authorization required."
	}
	var v *PettyCashVoucher
	for i := range d.PettyCash.Vouchers {
		if d.PettyCash.Vouchers[i].ID == voucherID {
			v = &d.PettyCash.Vouchers[i]
			break
		}
	}
	if v == nil {
		return "Voucher not found."
	}
	switch action {
	case "approve":
		if v.Status != "requested" {
			return "Voucher is not in requested state."
		}
		v.Status = "approved"
		v.ApprovedBy = actor.Name
	case "reject":
		if v.Status != "requested" {
			return "Voucher is not in requested state."
		}
		v.Status = "rejected"
	case "disburse":
		if v.Status != "approved" {
			return "Voucher must be approved before disbursement."
		}
		if d.PettyCash.Balance < v.Amount {
			return "Insufficient petty cash balance; replenish fund first."
		}
		d.PettyCash.Balance = round2(d.PettyCash.Balance - v.Amount)
		v.Status = "disbursed"
	case "liquidate":
		if v.Status != "disbursed" {
			return "Voucher must be disbursed before liquidation."
		}
		spent := round2(actualSpent)
		if spent < 0 || spent > v.Amount*1.5 {
			return "Invalid actual spent amount."
		}
		diff := round2(v.Amount - spent)
		d.PettyCash.Balance = round2(math.Max(0, d.PettyCash.Balance+diff))
		v.HasActualSpent = true
		v.ActualSpent = spent
		if strings.TrimSpace(receiptRef) != "" {
			v.ReceiptRef = strings.TrimSpace(receiptRef)
		}
		v.Status = "liquidated"
	default:
		return "Unsupported petty cash action."
	}
	v.UpdatedAt = nowISO()
	appendAudit(d, actor.Name, "PCV_"+strings.ToUpper(action), v.VoucherNo, fmt.Sprintf("%s (%s)", v.Payee, v.Status))
	return ""
}

func ActionPettyCashVoucher(actorID, voucherID int, action string, actualSpent float64, receiptRef string) PettyCashActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	if errMsg := actionPettyCashLocked(d, actorID, voucherID, action, actualSpent, receiptRef); errMsg != "" {
		return PettyCashActionResult{OK: false, Error: errMsg}
	}
	saveLocked(d)
	return PettyCashActionResult{OK: true, Data: getPettyCashDataLocked(d, actorID)}
}

func ActionPettyCashForApprovals(actorID, voucherID int, action string) ApprovalsActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	if errMsg := actionPettyCashLocked(d, actorID, voucherID, action, 0, ""); errMsg != "" {
		return ApprovalsActionResult{OK: false, Error: errMsg}
	}
	saveLocked(d)
	return ApprovalsActionResult{OK: true, Data: getApprovalsDataLocked(d, actorID)}
}

func ReplenishPettyCash(actorID int, amount float64, note string) PettyCashActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	actor := findMemberPtr(d, actorID)
	if !isStaff(actor) {
		return PettyCashActionResult{OK: false, Error: "Staff or Board authorization required."}
	}
	amount = round2(amount)
	if amount < 100 {
		return PettyCashActionResult{OK: false, Error: "Minimum replenishment is ₱100."}
	}
	d.PettyCash.Balance = round2(d.PettyCash.Balance + amount)
	d.Treasury.CashOnHand = round2(math.Max(0, d.Treasury.CashOnHand-amount))
	id := d.NextIDs.Replenishment
	d.NextIDs.Replenishment++
	if strings.TrimSpace(note) == "" {
		note = "Treasury replenishment"
	}
	d.PettyCash.Replenishments = append([]PettyCashReplenishment{{
		ID:        id,
		Amount:    amount,
		ByName:    actor.Name,
		Note:      strings.TrimSpace(note),
		CreatedAt: nowISO(),
	}}, d.PettyCash.Replenishments...)
	appendAudit(d, actor.Name, "PCV_REPLENISH", fmt.Sprintf("REP-%03d", id), fmt.Sprintf("Replenished ₱%s", lyn.FormatNumber(amount, 2)))
	saveLocked(d)
	return PettyCashActionResult{OK: true, Data: getPettyCashDataLocked(d, actorID)}
}

// --- Board of Directors ---

func getBoardDataLocked(d *dbFile, memberID int) BoardPageData {
	actor := findMemberPtr(d, memberID)
	if actor == nil {
		return BoardPageData{}
	}
	dirs := make([]Member, 0)
	for _, m := range d.Members {
		if m.Status == "active" && m.IsDirector {
			dirs = append(dirs, sanitizeMember(m))
		}
	}
	boardLoans := make([]Loan, 0)
	for i := len(d.Loans) - 1; i >= 0; i-- {
		l := d.Loans[i]
		if l.Status == "pending_board" || len(l.BoardVotes) > 0 {
			if l.BoardVotes == nil {
				l.BoardVotes = []BoardVote{}
			}
			boardLoans = append(boardLoans, l)
		}
	}
	resList := make([]BoardResolution, 0, len(d.BoardResolutions))
	for _, r := range d.BoardResolutions {
		if r.Votes == nil {
			r.Votes = []BoardVote{}
		}
		resList = append(resList, r)
	}
	return BoardPageData{
		Actor:        sanitizeMember(*actor),
		Directors:    dirs,
		BalanceSheet: computeBalanceSheetLocked(d),
		BoardLoans:   boardLoans,
		Resolutions:  resList,
	}
}

func GetBoardData(memberID int) BoardPageData {
	storeMu.Lock()
	defer storeMu.Unlock()
	return getBoardDataLocked(loadLocked(), memberID)
}

func CreateBoardResolution(actorID int, title, category, summary string) BoardActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	actor := findMemberPtr(d, actorID)
	if actor == nil || !actor.IsDirector {
		return BoardActionResult{OK: false, Error: "Only Board Directors can file resolutions."}
	}
	title = strings.TrimSpace(title)
	summary = strings.TrimSpace(summary)
	if title == "" || summary == "" {
		return BoardActionResult{OK: false, Error: "Title and motion summary are required."}
	}
	id := d.NextIDs.Resolution
	d.NextIDs.Resolution++
	code := fmt.Sprintf("RES-2026-%02d", id)
	res := BoardResolution{
		ID:         id,
		Code:       code,
		Title:      title,
		Category:   strings.TrimSpace(category),
		Summary:    summary,
		ProposedBy: actor.Name,
		Status:     "open",
		Votes: []BoardVote{
			{MemberID: actor.ID, MemberName: actor.Name, Vote: "approve", Note: "Sponsor motion", VotedAt: nowISO()},
		},
		CreatedAt: nowISO(),
	}
	d.BoardResolutions = append([]BoardResolution{res}, d.BoardResolutions...)
	appendAudit(d, actor.Name, "BOARD_RESOLUTION", code, "Filed resolution: "+title)
	saveLocked(d)
	return BoardActionResult{OK: true, Data: getBoardDataLocked(d, actorID)}
}

func VoteBoardResolution(actorID, resolutionID int, vote, remark string) BoardActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	actor := findMemberPtr(d, actorID)
	if actor == nil || !actor.IsDirector {
		return BoardActionResult{OK: false, Error: "Only Board Directors can vote on resolutions."}
	}
	var res *BoardResolution
	for i := range d.BoardResolutions {
		if d.BoardResolutions[i].ID == resolutionID {
			res = &d.BoardResolutions[i]
			break
		}
	}
	if res == nil || res.Status != "open" {
		return BoardActionResult{OK: false, Error: "Open resolution not found."}
	}
	for _, v := range res.Votes {
		if v.MemberID == actorID {
			return BoardActionResult{OK: false, Error: "You have already cast a vote on this resolution."}
		}
	}
	res.Votes = append(res.Votes, BoardVote{
		MemberID:   actor.ID,
		MemberName: actor.Name,
		Vote:       vote,
		Note:       strings.TrimSpace(remark),
		VotedAt:    nowISO(),
	})
	quorum := directorQuorum(d)
	approves, rejects := 0, 0
	for _, v := range res.Votes {
		if v.Vote == "approve" {
			approves++
		} else if v.Vote == "reject" {
			rejects++
		}
	}
	if approves >= quorum {
		res.Status = "passed"
		appendAudit(d, actor.Name, "BOARD_RES_PASSED", res.Code, res.Title)
	} else if rejects >= quorum {
		res.Status = "rejected"
		appendAudit(d, actor.Name, "BOARD_RES_REJECTED", res.Code, res.Title)
	} else {
		appendAudit(d, actor.Name, "BOARD_RES_VOTE", res.Code, fmt.Sprintf("%s voted %s", actor.Name, vote))
	}
	saveLocked(d)
	return BoardActionResult{OK: true, Data: getBoardDataLocked(d, actorID)}
}

func ReviewLoanBoardForBoard(actorID, loanID int, vote, note string) BoardActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	if errMsg := reviewLoanBoardLocked(d, actorID, loanID, vote, note); errMsg != "" {
		return BoardActionResult{OK: false, Error: errMsg}
	}
	saveLocked(d)
	return BoardActionResult{OK: true, Data: getBoardDataLocked(d, actorID)}
}

// --- Employees, Loan Configs & Inventory ---

func getEmployeesPortalDataLocked(d *dbFile, memberID int) EmployeesPageData {
	actor := findMemberPtr(d, memberID)
	if actor == nil {
		return EmployeesPageData{}
	}
	emps := make([]Member, 0)
	all := make([]Member, 0)
	for _, m := range d.Members {
		if m.Status == "active" {
			sm := sanitizeMember(m)
			all = append(all, sm)
			if m.IsEmployee {
				emps = append(emps, sm)
			}
		}
	}
	return EmployeesPageData{
		Actor:         sanitizeMember(*actor),
		LoanConfigs:   append([]LoanConfig{}, d.LoanConfigs...),
		Employees:     emps,
		AllMembers:    all,
		StoreProducts: append([]StoreProduct{}, d.StoreProducts...),
		AuditLogs:     append([]AuditLog{}, d.AuditLogs...),
	}
}

func GetEmployeesPortalData(memberID int) EmployeesPageData {
	storeMu.Lock()
	defer storeMu.Unlock()
	return getEmployeesPortalDataLocked(loadLocked(), memberID)
}

func SaveLoanConfig(actorID int, cfg LoanConfig) EmployeesActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	actor := findMemberPtr(d, actorID)
	if !isStaff(actor) {
		return EmployeesActionResult{OK: false, Error: "Staff or Board authorization required."}
	}
	cfg.Code = strings.ToUpper(strings.TrimSpace(cfg.Code))
	cfg.Name = strings.TrimSpace(cfg.Name)
	if cfg.Code == "" || cfg.Name == "" {
		return EmployeesActionResult{OK: false, Error: "Code and product name are required."}
	}
	if cfg.InterestMethod != "flat" {
		cfg.InterestMethod = "diminishing"
	}
	if cfg.ID > 0 {
		existing := findLoanConfigPtr(d, cfg.ID)
		if existing == nil {
			return EmployeesActionResult{OK: false, Error: "Loan config not found."}
		}
		*existing = cfg
		appendAudit(d, actor.Name, "LOAN_CONFIG_UPDATED", cfg.Code, cfg.Name)
	} else {
		cfg.ID = d.NextIDs.LoanConfig
		d.NextIDs.LoanConfig++
		d.LoanConfigs = append(d.LoanConfigs, cfg)
		appendAudit(d, actor.Name, "LOAN_CONFIG_CREATED", cfg.Code, cfg.Name)
	}
	saveLocked(d)
	return EmployeesActionResult{OK: true, Data: getEmployeesPortalDataLocked(d, actorID)}
}

func SaveStoreProduct(actorID int, prod StoreProduct) EmployeesActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	actor := findMemberPtr(d, actorID)
	if !isStaff(actor) {
		return EmployeesActionResult{OK: false, Error: "Staff authorization required."}
	}
	prod.SKU = strings.ToUpper(strings.TrimSpace(prod.SKU))
	prod.Name = strings.TrimSpace(prod.Name)
	if prod.SKU == "" || prod.Name == "" {
		return EmployeesActionResult{OK: false, Error: "SKU and product name are required."}
	}
	if prod.ID > 0 {
		existing := findProductPtr(d, prod.ID)
		if existing == nil {
			return EmployeesActionResult{OK: false, Error: "Store product not found."}
		}
		*existing = prod
		appendAudit(d, actor.Name, "PRODUCT_UPDATED", prod.SKU, prod.Name)
	} else {
		prod.ID = d.NextIDs.Product
		d.NextIDs.Product++
		d.StoreProducts = append(d.StoreProducts, prod)
		appendAudit(d, actor.Name, "PRODUCT_CREATED", prod.SKU, prod.Name)
	}
	saveLocked(d)
	return EmployeesActionResult{OK: true, Data: getEmployeesPortalDataLocked(d, actorID)}
}

func UpdateMemberRoles(actorID, targetMemberID int, isEmp bool, staffRole string, salary float64, isDir bool, boardRole string) EmployeesActionResult {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	actor := findMemberPtr(d, actorID)
	if actor == nil || (!actor.IsDirector && actor.StaffRole != "manager") {
		return EmployeesActionResult{OK: false, Error: "Only Board Directors or General Manager can modify staff/board appointments."}
	}
	target := findMemberPtr(d, targetMemberID)
	if target == nil || target.Status != "active" {
		return EmployeesActionResult{OK: false, Error: "Active member not found."}
	}
	target.IsEmployee = isEmp
	if isEmp {
		target.StaffRole = staffRole
		target.MonthlySalary = round2(math.Max(0, salary))
	} else {
		target.StaffRole = "none"
		target.MonthlySalary = 0
	}
	target.IsDirector = isDir
	if isDir {
		target.BoardRole = boardRole
	} else {
		target.BoardRole = "none"
	}
	appendAudit(d, actor.Name, "ROLES_UPDATED", target.MemberCode, fmt.Sprintf("Staff=%v(%s), Board=%v(%s)", target.IsEmployee, target.StaffRole, target.IsDirector, target.BoardRole))
	saveLocked(d)
	return EmployeesActionResult{OK: true, Data: getEmployeesPortalDataLocked(d, actorID)}
}

// --- Public JSON API Helpers ---

func LoadSummary() map[string]any {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	sheet := computeBalanceSheetLocked(d)
	return map[string]any{
		"name":                 "BayaniCoop Multi-Purpose Cooperative",
		"activeMembers":        sheet.ActiveMemberCount,
		"activeLoans":          sheet.ActiveLoanCount,
		"totalAssets":          sheet.TotalAssets,
		"loansReceivable":      sheet.LoansReceivable,
		"memberShareCapital":   sheet.MemberShareCapital,
		"memberRegularSavings": sheet.MemberRegularSavings,
		"netSurplus":           sheet.NetSurplus,
	}
}

func GetPublicLoanConfigs() []LoanConfig {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	out := make([]LoanConfig, 0)
	for _, c := range d.LoanConfigs {
		if c.Active {
			out = append(out, c)
		}
	}
	return out
}

func GetPublicStoreProducts() []StoreProduct {
	storeMu.Lock()
	defer storeMu.Unlock()
	return append([]StoreProduct{}, loadLocked().StoreProducts...)
}

func GetPublicRaffles() []RaffleCampaign {
	storeMu.Lock()
	defer storeMu.Unlock()
	return append([]RaffleCampaign{}, loadLocked().Raffles...)
}

// --- Lyn Studio Auth Provider ---

type coopAuthProvider struct{}

func NewAuthProvider() auth.UserProvider { return coopAuthProvider{} }

func toAuthUser(m Member) *auth.User {
	role := "Member"
	if m.IsDirector {
		role = "Board: " + m.BoardRole
	} else if m.IsEmployee {
		role = "Staff: " + m.StaffRole
	}
	return &auth.User{
		ID:           fmt.Sprintf("%d", m.ID),
		Email:        m.Email,
		Name:         m.Name,
		Role:         role,
		PasswordHash: m.PasswordHashStored,
	}
}

func (coopAuthProvider) FindByEmail(email string) (*auth.User, error) {
	storeMu.Lock()
	defer storeMu.Unlock()
	m := findMemberByEmailPtr(loadLocked(), email)
	if m == nil {
		return nil, fmt.Errorf("not found")
	}
	return toAuthUser(*m), nil
}

func (coopAuthProvider) FindByID(id string) (*auth.User, error) {
	storeMu.Lock()
	defer storeMu.Unlock()
	for _, m := range loadLocked().Members {
		if fmt.Sprintf("%d", m.ID) == id {
			return toAuthUser(m), nil
		}
	}
	return nil, fmt.Errorf("not found")
}

func (coopAuthProvider) ListUsers() ([]*auth.User, error) {
	storeMu.Lock()
	defer storeMu.Unlock()
	d := loadLocked()
	out := make([]*auth.User, 0, len(d.Members))
	for _, m := range d.Members {
		out = append(out, toAuthUser(m))
	}
	return out, nil
}
