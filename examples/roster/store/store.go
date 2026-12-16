package store

import (
	"fmt"
	"strings"
	"sync"
)

// Note on JSON field names:
// UI-facing structs intentionally use Go's default PascalCase JSON keys so `.lyng`
// expressions match identically in Go SSR and browser JS.

// Department models a clinical hospital department.
type Department struct {
	Code          string // "ER", "ICU", "PEDS", "SURG"
	Name          string
	Color         string
	MinDailyStaff int
	StaffCount    int
	OpenCount     int
	WeeklyHours   int
}

// DaySlot represents one column (Mon..Sun) in the weekly schedule grid.
type DaySlot struct {
	Key       string // "mon".."sun"
	Label     string // "Mon".."Sun"
	DateLabel string // "Dec 14".."Dec 20"
	IsWeekend bool
	IsToday   bool
	Assigned  int
	Open      int
	Target    int
}

// StaffMember models a hospital clinician or operations lead.
type StaffMember struct {
	ID          int
	Name        string
	Initials    string
	Role        string // "manager", "charge", "staff"
	RoleLabel   string // "Operations Manager", "Charge Nurse", "Staff"
	Title       string
	Department  string // "ER", "ICU", "PEDS", "SURG"
	DeptColor   string
	Skills      []string
	SkillsText  string
	WeeklyHours int
	OvertimeHrs int
	IsOvertime  bool
	UtilPct     int
}

// Shift represents an assigned or open hospital shift.
type Shift struct {
	ID         int
	StaffID    int // 0 means Open / Unassigned shift
	StaffName  string
	Department string // "ER", "ICU", "PEDS", "SURG"
	DeptColor  string
	Day        string // "mon".."sun"
	StartTime  string // e.g. "07:00"
	EndTime    string // e.g. "19:00"
	ShiftType  string // "day", "evening", "night"
	Hours      int
	Notes      string
}

// ApprovalRequest represents a Shift Swap or Time-Off approval queue item.
type ApprovalRequest struct {
	ID            int
	Kind          string // "swap" or "pto"
	Status        string // "pending", "approved", "rejected"
	RequesterID   int
	RequesterName string
	Department    string
	DeptColor     string
	ShiftID       int    // used for swap requests
	TargetStaffID int    // 0 = release to open pool
	TargetName    string // swap target or leave type label
	Summary       string // e.g. "Wed 07:00-19:00 (12h)" or "Fri Dec 18 - Sat Dec 19"
	Reason        string
	ReviewedBy    string
}

// RosterSnapshot is the complete read model rendered by the Weekly Schedule page.
type RosterSnapshot struct {
	WeekLabel     string
	Departments   []Department
	Days          []DaySlot
	Staff         []StaffMember
	Shifts        []Shift
	AssignedCount int
	OpenCount     int
	TotalHours    int
	OvertimeStaff int
	PendingCount  int
}

// RequestsSnapshot is the complete read model for the /requests page.
type RequestsSnapshot struct {
	Requests     []ApprovalRequest
	Staff        []StaffMember
	Shifts       []Shift
	PendingCount int
	PendingSwaps int
	PendingPTO   int
}

// StaffSnapshot is the complete read model for the /staff directory page.
type StaffSnapshot struct {
	Departments   []Department
	Staff         []StaffMember
	TotalStaff    int
	TotalHours    int
	OvertimeCount int
	AvgHours      int
}

// MutationResult wraps a roster state mutation with feedback.
type MutationResult struct {
	OK      bool
	Message string
	Error   string
	Roster  RosterSnapshot
}

// RequestResult wraps a request approval/submission mutation.
type RequestResult struct {
	OK       bool
	Message  string
	Error    string
	Snapshot RequestsSnapshot
}

type hospitalStore struct {
	mu          sync.RWMutex
	nextShiftID int
	nextReqID   int
	nextStaffID int
	departments []Department
	staff       []StaffMember
	shifts      []Shift
	requests    []ApprovalRequest
}

var defaultStore = newSeededStore()

var weekDays = []DaySlot{
	{Key: "mon", Label: "Mon", DateLabel: "Dec 14", Target: 5},
	{Key: "tue", Label: "Tue", DateLabel: "Dec 15", Target: 5},
	{Key: "wed", Label: "Wed", DateLabel: "Dec 16", IsToday: true, Target: 5},
	{Key: "thu", Label: "Thu", DateLabel: "Dec 17", Target: 5},
	{Key: "fri", Label: "Fri", DateLabel: "Dec 18", Target: 5},
	{Key: "sat", Label: "Sat", DateLabel: "Dec 19", IsWeekend: true, Target: 4},
	{Key: "sun", Label: "Sun", DateLabel: "Dec 20", IsWeekend: true, Target: 4},
}

func deptColorOf(code string) string {
	switch code {
	case "ER":
		return "#ef4444"
	case "ICU":
		return "#6366f1"
	case "PEDS":
		return "#0ea5e9"
	case "SURG":
		return "#10b981"
	default:
		return "#64748b"
	}
}

func roleLabelOf(role string) string {
	switch role {
	case "manager":
		return "Operations Manager"
	case "charge":
		return "Charge Nurse"
	default:
		return "Staff"
	}
}

func dayLabelOf(day string) string {
	for _, d := range weekDays {
		if d.Key == day {
			return d.Label + " " + d.DateLabel
		}
	}
	return strings.ToUpper(day)
}

func initialsOf(name string) string {
	clean := strings.TrimPrefix(strings.TrimSpace(name), "Dr. ")
	parts := strings.Fields(clean)
	if len(parts) == 0 {
		return "ST"
	}
	if len(parts) == 1 {
		u := strings.ToUpper(parts[0])
		if len(u) >= 2 {
			return u[:2]
		}
		return u
	}
	return strings.ToUpper(parts[0][:1] + parts[len(parts)-1][:1])
}

// RolePersonaID returns the default staff ID represented by a sidebar role.
func RolePersonaID(role string) int {
	switch role {
	case "manager":
		return 1 // Elena Vance
	case "charge":
		return 2 // Maya Patel
	default:
		return 3 // Jordan Rivera
	}
}

// RoleReviewerName returns the human display name for the active role switcher persona.
func RoleReviewerName(role string) string {
	switch role {
	case "manager":
		return "Elena Vance (Operations Manager)"
	case "charge":
		return "Maya Patel (Charge Nurse)"
	default:
		return "Jordan Rivera (Staff)"
	}
}

func newSeededStore() *hospitalStore {
	s := &hospitalStore{}
	s.resetLocked()
	return s
}

func (s *hospitalStore) resetLocked() {
	s.departments = []Department{
		{Code: "ER", Name: "Emergency", Color: "#ef4444", MinDailyStaff: 2},
		{Code: "ICU", Name: "Intensive Care", Color: "#6366f1", MinDailyStaff: 2},
		{Code: "PEDS", Name: "Pediatrics", Color: "#0ea5e9", MinDailyStaff: 1},
		{Code: "SURG", Name: "Surgery", Color: "#10b981", MinDailyStaff: 1},
	}

	s.staff = []StaffMember{
		{ID: 1, Name: "Elena Vance", Initials: "EV", Role: "manager", RoleLabel: "Operations Manager", Title: "Director of Nursing Ops", Department: "ER", DeptColor: "#ef4444", Skills: []string{"Operations", "ACLS", "Incident Cmd"}, SkillsText: "Operations ACLS Incident Cmd"},
		{ID: 2, Name: "Maya Patel", Initials: "MP", Role: "charge", RoleLabel: "Charge Nurse", Title: "ICU Charge RN, BSN", Department: "ICU", DeptColor: "#6366f1", Skills: []string{"CCRN", "Ventilator", "CRRT"}, SkillsText: "CCRN Ventilator CRRT"},
		{ID: 3, Name: "Jordan Rivera", Initials: "JR", Role: "staff", RoleLabel: "Staff", Title: "Emergency RN", Department: "ER", DeptColor: "#ef4444", Skills: []string{"TNCC", "Triage", "ACLS"}, SkillsText: "TNCC Triage ACLS"},
		{ID: 4, Name: "Dr. Marcus Chen", Initials: "MC", Role: "staff", RoleLabel: "Staff", Title: "Attending Trauma MD", Department: "ER", DeptColor: "#ef4444", Skills: []string{"ATLS", "Trauma", "Airway"}, SkillsText: "ATLS Trauma Airway"},
		{ID: 5, Name: "Priya Nair", Initials: "PN", Role: "staff", RoleLabel: "Staff", Title: "Critical Care RN", Department: "ICU", DeptColor: "#6366f1", Skills: []string{"CCRN", "ECMO", "ACLS"}, SkillsText: "CCRN ECMO ACLS"},
		{ID: 6, Name: "Devon Brooks", Initials: "DB", Role: "staff", RoleLabel: "Staff", Title: "Respiratory Therapist", Department: "ICU", DeptColor: "#6366f1", Skills: []string{"RRT", "Ventilator", "ABG"}, SkillsText: "RRT Ventilator ABG"},
		{ID: 7, Name: "Sofia Reyes", Initials: "SR", Role: "charge", RoleLabel: "Charge Nurse", Title: "Pediatrics Charge RN", Department: "PEDS", DeptColor: "#0ea5e9", Skills: []string{"PALS", "NICU", "Triage"}, SkillsText: "PALS NICU Triage"},
		{ID: 8, Name: "Liam O'Connor", Initials: "LO", Role: "staff", RoleLabel: "Staff", Title: "Pediatric RN", Department: "PEDS", DeptColor: "#0ea5e9", Skills: []string{"PALS", "IV Therapy", "Family Care"}, SkillsText: "PALS IV Therapy Family Care"},
		{ID: 9, Name: "Hannah Kim", Initials: "HK", Role: "charge", RoleLabel: "Charge Nurse", Title: "OR Charge Nurse", Department: "SURG", DeptColor: "#10b981", Skills: []string{"CNOR", "Sterile Core", "Trauma OR"}, SkillsText: "CNOR Sterile Core Trauma OR"},
		{ID: 10, Name: "Carlos Mendez", Initials: "CM", Role: "staff", RoleLabel: "Staff", Title: "Surgical Scrub RN", Department: "SURG", DeptColor: "#10b981", Skills: []string{"CNOR", "Ortho", "Cardio OR"}, SkillsText: "CNOR Ortho Cardio OR"},
	}

	s.shifts = []Shift{
		// Elena Vance (ER) - 32h
		{ID: 1, StaffID: 1, Department: "ER", Day: "mon", StartTime: "08:00", EndTime: "16:00", ShiftType: "day", Hours: 8, Notes: "Ops Huddle"},
		{ID: 2, StaffID: 1, Department: "ER", Day: "tue", StartTime: "08:00", EndTime: "16:00", ShiftType: "day", Hours: 8, Notes: "Staffing Audit"},
		{ID: 3, StaffID: 1, Department: "ER", Day: "wed", StartTime: "08:00", EndTime: "16:00", ShiftType: "day", Hours: 8, Notes: "Floor Rounding"},
		{ID: 4, StaffID: 1, Department: "ER", Day: "thu", StartTime: "08:00", EndTime: "16:00", ShiftType: "day", Hours: 8, Notes: "Budget Review"},

		// Maya Patel (ICU Charge) - 44h (>40h OVERTIME compliance badge)
		{ID: 5, StaffID: 2, Department: "ICU", Day: "mon", StartTime: "07:00", EndTime: "19:00", ShiftType: "day", Hours: 12, Notes: "Pod A Charge"},
		{ID: 6, StaffID: 2, Department: "ICU", Day: "tue", StartTime: "07:00", EndTime: "19:00", ShiftType: "day", Hours: 12, Notes: "Pod A Charge"},
		{ID: 7, StaffID: 2, Department: "ICU", Day: "thu", StartTime: "07:00", EndTime: "19:00", ShiftType: "day", Hours: 12, Notes: "CRRT Lead"},
		{ID: 8, StaffID: 2, Department: "ICU", Day: "sat", StartTime: "07:00", EndTime: "15:00", ShiftType: "day", Hours: 8, Notes: "Weekend Float"},

		// Jordan Rivera (ER Staff) - 24h (open to claim shifts)
		{ID: 9, StaffID: 3, Department: "ER", Day: "mon", StartTime: "07:00", EndTime: "19:00", ShiftType: "day", Hours: 12, Notes: "Fast Track"},
		{ID: 10, StaffID: 3, Department: "ER", Day: "wed", StartTime: "07:00", EndTime: "19:00", ShiftType: "day", Hours: 12, Notes: "Triage Bay 2"},

		// Dr. Marcus Chen (ER Staff) - 48h (>40h OVERTIME compliance badge)
		{ID: 11, StaffID: 4, Department: "ER", Day: "tue", StartTime: "07:00", EndTime: "19:00", ShiftType: "day", Hours: 12, Notes: "Trauma Bay 1"},
		{ID: 12, StaffID: 4, Department: "ER", Day: "wed", StartTime: "19:00", EndTime: "07:00", ShiftType: "night", Hours: 12, Notes: "Night Trauma"},
		{ID: 13, StaffID: 4, Department: "ER", Day: "fri", StartTime: "07:00", EndTime: "19:00", ShiftType: "day", Hours: 12, Notes: "Resuscitation"},
		{ID: 14, StaffID: 4, Department: "ER", Day: "sun", StartTime: "07:00", EndTime: "19:00", ShiftType: "day", Hours: 12, Notes: "Weekend Lead"},

		// Priya Nair (ICU Staff) - 36h
		{ID: 15, StaffID: 5, Department: "ICU", Day: "wed", StartTime: "07:00", EndTime: "19:00", ShiftType: "day", Hours: 12, Notes: "ECMO Bed 4"},
		{ID: 16, StaffID: 5, Department: "ICU", Day: "fri", StartTime: "19:00", EndTime: "07:00", ShiftType: "night", Hours: 12, Notes: "Night ICU"},
		{ID: 17, StaffID: 5, Department: "ICU", Day: "sat", StartTime: "19:00", EndTime: "07:00", ShiftType: "night", Hours: 12, Notes: "Night ICU"},

		// Devon Brooks (ICU RT) - 32h
		{ID: 18, StaffID: 6, Department: "ICU", Day: "mon", StartTime: "15:00", EndTime: "23:00", ShiftType: "evening", Hours: 8, Notes: "Vent Rounds"},
		{ID: 19, StaffID: 6, Department: "ICU", Day: "tue", StartTime: "15:00", EndTime: "23:00", ShiftType: "evening", Hours: 8, Notes: "Vent Rounds"},
		{ID: 20, StaffID: 6, Department: "ICU", Day: "thu", StartTime: "15:00", EndTime: "23:00", ShiftType: "evening", Hours: 8, Notes: "Airway Team"},
		{ID: 21, StaffID: 6, Department: "ICU", Day: "fri", StartTime: "15:00", EndTime: "23:00", ShiftType: "evening", Hours: 8, Notes: "Airway Team"},

		// Sofia Reyes (PEDS Charge) - 36h
		{ID: 22, StaffID: 7, Department: "PEDS", Day: "mon", StartTime: "07:00", EndTime: "19:00", ShiftType: "day", Hours: 12, Notes: "Peds Ward"},
		{ID: 23, StaffID: 7, Department: "PEDS", Day: "wed", StartTime: "07:00", EndTime: "19:00", ShiftType: "day", Hours: 12, Notes: "NICU Support"},
		{ID: 24, StaffID: 7, Department: "PEDS", Day: "fri", StartTime: "07:00", EndTime: "19:00", ShiftType: "day", Hours: 12, Notes: "Peds Charge"},

		// Liam O'Connor (PEDS Staff) - 24h
		{ID: 25, StaffID: 8, Department: "PEDS", Day: "tue", StartTime: "07:00", EndTime: "19:00", ShiftType: "day", Hours: 12, Notes: "Acute Peds"},
		{ID: 26, StaffID: 8, Department: "PEDS", Day: "sat", StartTime: "07:00", EndTime: "19:00", ShiftType: "day", Hours: 12, Notes: "Weekend Ward"},

		// Hannah Kim (SURG Charge) - 40h
		{ID: 27, StaffID: 9, Department: "SURG", Day: "mon", StartTime: "07:00", EndTime: "15:00", ShiftType: "day", Hours: 8, Notes: "OR #1 Lead"},
		{ID: 28, StaffID: 9, Department: "SURG", Day: "tue", StartTime: "07:00", EndTime: "15:00", ShiftType: "day", Hours: 8, Notes: "OR #1 Lead"},
		{ID: 29, StaffID: 9, Department: "SURG", Day: "wed", StartTime: "07:00", EndTime: "15:00", ShiftType: "day", Hours: 8, Notes: "OR #2 Lead"},
		{ID: 30, StaffID: 9, Department: "SURG", Day: "thu", StartTime: "07:00", EndTime: "15:00", ShiftType: "day", Hours: 8, Notes: "OR Schedule"},
		{ID: 31, StaffID: 9, Department: "SURG", Day: "fri", StartTime: "07:00", EndTime: "15:00", ShiftType: "day", Hours: 8, Notes: "Pre-Op Audit"},

		// Carlos Mendez (SURG Staff) - 32h
		{ID: 32, StaffID: 10, Department: "SURG", Day: "mon", StartTime: "15:00", EndTime: "23:00", ShiftType: "evening", Hours: 8, Notes: "Ortho OR #3"},
		{ID: 33, StaffID: 10, Department: "SURG", Day: "wed", StartTime: "15:00", EndTime: "23:00", ShiftType: "evening", Hours: 8, Notes: "Cardio OR #2"},
		{ID: 34, StaffID: 10, Department: "SURG", Day: "thu", StartTime: "15:00", EndTime: "23:00", ShiftType: "evening", Hours: 8, Notes: "Emergency OR"},
		{ID: 35, StaffID: 10, Department: "SURG", Day: "sun", StartTime: "07:00", EndTime: "15:00", ShiftType: "day", Hours: 8, Notes: "On-Call Scrub"},

		// Open / Unassigned shifts ready to claim across departments
		{ID: 36, StaffID: 0, Department: "ER", Day: "thu", StartTime: "19:00", EndTime: "07:00", ShiftType: "night", Hours: 12, Notes: "Trauma Triage Open"},
		{ID: 37, StaffID: 0, Department: "ICU", Day: "wed", StartTime: "19:00", EndTime: "07:00", ShiftType: "night", Hours: 12, Notes: "ICU Float Coverage"},
		{ID: 38, StaffID: 0, Department: "PEDS", Day: "thu", StartTime: "07:00", EndTime: "19:00", ShiftType: "day", Hours: 12, Notes: "Peds Day Float"},
		{ID: 39, StaffID: 0, Department: "SURG", Day: "sat", StartTime: "07:00", EndTime: "15:00", ShiftType: "day", Hours: 8, Notes: "Weekend OR Scrub"},
		{ID: 40, StaffID: 0, Department: "ER", Day: "sun", StartTime: "15:00", EndTime: "23:00", ShiftType: "evening", Hours: 8, Notes: "Evening Surge"},
	}

	s.requests = []ApprovalRequest{
		{
			ID:            1,
			Kind:          "swap",
			Status:        "pending",
			RequesterID:   4,
			RequesterName: "Dr. Marcus Chen",
			Department:    "ER",
			DeptColor:     "#ef4444",
			ShiftID:       14,
			TargetStaffID: 3,
			TargetName:    "Jordan Rivera",
			Summary:       "Sun Dec 20 · 07:00-19:00 (12h ER)",
			Reason:        "Reduces weekly load from 48h to 36h to clear overtime compliance.",
		},
		{
			ID:            2,
			Kind:          "swap",
			Status:        "pending",
			RequesterID:   2,
			RequesterName: "Maya Patel",
			Department:    "ICU",
			DeptColor:     "#6366f1",
			ShiftID:       8,
			TargetStaffID: 6,
			TargetName:    "Devon Brooks",
			Summary:       "Sat Dec 19 · 07:00-15:00 (8h ICU)",
			Reason:        "Handing off Saturday float shift to stay under 40h cap.",
		},
		{
			ID:            3,
			Kind:          "pto",
			Status:        "pending",
			RequesterID:   8,
			RequesterName: "Liam O'Connor",
			Department:    "PEDS",
			DeptColor:     "#0ea5e9",
			TargetName:    "PTO",
			Summary:       "Thu Dec 17 - Fri Dec 18 (2 days)",
			Reason:        "Pediatric conference travel and family visit.",
		},
		{
			ID:            4,
			Kind:          "pto",
			Status:        "approved",
			RequesterID:   5,
			RequesterName: "Priya Nair",
			Department:    "ICU",
			DeptColor:     "#6366f1",
			TargetName:    "CME Leave",
			Summary:       "Mon Dec 14 - Tue Dec 15 (2 days)",
			Reason:        "CCRN recertification workshop.",
			ReviewedBy:    "Elena Vance (Operations Manager)",
		},
		{
			ID:            5,
			Kind:          "swap",
			Status:        "rejected",
			RequesterID:   10,
			RequesterName: "Carlos Mendez",
			Department:    "SURG",
			DeptColor:     "#10b981",
			ShiftID:       33,
			TargetStaffID: 9,
			TargetName:    "Hannah Kim",
			Summary:       "Wed Dec 16 · 15:00-23:00 (8h SURG)",
			Reason:        "Requested double shift handover; declined to prevent >40h overtime.",
			ReviewedBy:    "Elena Vance (Operations Manager)",
		},
	}

	s.nextStaffID = len(s.staff) + 1
	s.nextShiftID = len(s.shifts) + 1
	s.nextReqID = len(s.requests) + 1
}

func (s *hospitalStore) staffByIDLocked(id int) (StaffMember, bool) {
	for _, st := range s.staff {
		if st.ID == id {
			return st, true
		}
	}
	return StaffMember{}, false
}

func (s *hospitalStore) pendingCountLocked() int {
	n := 0
	for _, r := range s.requests {
		if r.Status == "pending" {
			n++
		}
	}
	return n
}

func (s *hospitalStore) computeStaffLocked() []StaffMember {
	hoursByStaff := make(map[int]int, len(s.staff))
	for _, sh := range s.shifts {
		if sh.StaffID > 0 {
			hoursByStaff[sh.StaffID] += sh.Hours
		}
	}
	out := make([]StaffMember, len(s.staff))
	for i, st := range s.staff {
		hrs := hoursByStaff[st.ID]
		ot := 0
		if hrs > 40 {
			ot = hrs - 40
		}
		pct := (hrs * 100) / 40
		st.WeeklyHours = hrs
		st.OvertimeHrs = ot
		st.IsOvertime = hrs > 40
		st.UtilPct = pct
		st.DeptColor = deptColorOf(st.Department)
		st.RoleLabel = roleLabelOf(st.Role)
		skillsCopy := make([]string, len(st.Skills))
		copy(skillsCopy, st.Skills)
		st.Skills = skillsCopy
		out[i] = st
	}
	return out
}

func (s *hospitalStore) computeDeptsLocked(staff []StaffMember) []Department {
	out := make([]Department, len(s.departments))
	copy(out, s.departments)
	idx := make(map[string]int, len(out))
	for i, d := range out {
		idx[d.Code] = i
	}
	for _, st := range staff {
		if i, ok := idx[st.Department]; ok {
			out[i].StaffCount++
			out[i].WeeklyHours += st.WeeklyHours
		}
	}
	for _, sh := range s.shifts {
		if sh.StaffID == 0 {
			if i, ok := idx[sh.Department]; ok {
				out[i].OpenCount++
			}
		}
	}
	return out
}

func (s *hospitalStore) buildRosterLocked() RosterSnapshot {
	staff := s.computeStaffLocked()
	depts := s.computeDeptsLocked(staff)
	staffNames := make(map[int]string, len(staff))
	overtimeStaff := 0
	totalHours := 0
	for _, st := range staff {
		staffNames[st.ID] = st.Name
		totalHours += st.WeeklyHours
		if st.IsOvertime {
			overtimeStaff++
		}
	}

	days := make([]DaySlot, len(weekDays))
	copy(days, weekDays)
	dayIdx := make(map[string]int, len(days))
	for i, d := range days {
		dayIdx[d.Key] = i
	}

	shifts := make([]Shift, len(s.shifts))
	assignedCount := 0
	openCount := 0
	for i, sh := range s.shifts {
		sh.DeptColor = deptColorOf(sh.Department)
		if sh.StaffID > 0 {
			sh.StaffName = staffNames[sh.StaffID]
			assignedCount++
			if di, ok := dayIdx[sh.Day]; ok {
				days[di].Assigned++
			}
		} else {
			sh.StaffName = "Open Shift"
			openCount++
			if di, ok := dayIdx[sh.Day]; ok {
				days[di].Open++
			}
		}
		shifts[i] = sh
	}

	return RosterSnapshot{
		WeekLabel:     "Dec 14 – Dec 20, 2026",
		Departments:   depts,
		Days:          days,
		Staff:         staff,
		Shifts:        shifts,
		AssignedCount: assignedCount,
		OpenCount:     openCount,
		TotalHours:    totalHours,
		OvertimeStaff: overtimeStaff,
		PendingCount:  s.pendingCountLocked(),
	}
}

func (s *hospitalStore) buildRequestsLocked() RequestsSnapshot {
	staff := s.computeStaffLocked()
	staffNames := make(map[int]string, len(staff))
	for _, st := range staff {
		staffNames[st.ID] = st.Name
	}

	reqs := make([]ApprovalRequest, len(s.requests))
	copy(reqs, s.requests)

	pending := 0
	pendingSwaps := 0
	pendingPTO := 0
	for _, r := range reqs {
		if r.Status == "pending" {
			pending++
			if r.Kind == "swap" {
				pendingSwaps++
			} else {
				pendingPTO++
			}
		}
	}

	shifts := make([]Shift, 0, len(s.shifts))
	for _, sh := range s.shifts {
		if sh.StaffID > 0 {
			sh.DeptColor = deptColorOf(sh.Department)
			sh.StaffName = staffNames[sh.StaffID]
			shifts = append(shifts, sh)
		}
	}

	return RequestsSnapshot{
		Requests:     reqs,
		Staff:        staff,
		Shifts:       shifts,
		PendingCount: pending,
		PendingSwaps: pendingSwaps,
		PendingPTO:   pendingPTO,
	}
}

// GetRoster returns the full weekly schedule snapshot.
func GetRoster() RosterSnapshot {
	defaultStore.mu.RLock()
	defer defaultStore.mu.RUnlock()
	return defaultStore.buildRosterLocked()
}

// PendingCount returns the current number of pending approval requests.
func PendingCount() int {
	defaultStore.mu.RLock()
	defer defaultStore.mu.RUnlock()
	return defaultStore.pendingCountLocked()
}

// GetRequests returns the approvals queue snapshot.
func GetRequests() RequestsSnapshot {
	defaultStore.mu.RLock()
	defer defaultStore.mu.RUnlock()
	return defaultStore.buildRequestsLocked()
}

// GetStaffDirectory returns the staff directory snapshot with live weekly hours & overtime compliance.
func GetStaffDirectory() StaffSnapshot {
	defaultStore.mu.RLock()
	defer defaultStore.mu.RUnlock()
	staff := defaultStore.computeStaffLocked()
	depts := defaultStore.computeDeptsLocked(staff)
	totalHrs := 0
	otCount := 0
	for _, st := range staff {
		totalHrs += st.WeeklyHours
		if st.IsOvertime {
			otCount++
		}
	}
	avg := 0
	if len(staff) > 0 {
		avg = totalHrs / len(staff)
	}
	return StaffSnapshot{
		Departments:   depts,
		Staff:         staff,
		TotalStaff:    len(staff),
		TotalHours:    totalHrs,
		OvertimeCount: otCount,
		AvgHours:      avg,
	}
}

// AddShift validates and creates a new assigned or open shift.
func AddShift(staffID int, dept, day, preset, notes string) MutationResult {
	deptCode := strings.ToUpper(strings.TrimSpace(dept))
	switch deptCode {
	case "ER", "ICU", "PEDS", "SURG":
	default:
		return MutationResult{OK: false, Error: "Select a valid department (ER, ICU, PEDS, SURG).", Roster: GetRoster()}
	}

	dayKey := strings.ToLower(strings.TrimSpace(day))
	validDay := false
	for _, d := range weekDays {
		if d.Key == dayKey {
			validDay = true
			break
		}
	}
	if !validDay {
		return MutationResult{OK: false, Error: "Select a valid day of the week.", Roster: GetRoster()}
	}

	startTime, endTime, shiftType, hours := "07:00", "15:00", "day", 8
	switch preset {
	case "day12":
		startTime, endTime, shiftType, hours = "07:00", "19:00", "day", 12
	case "evening8":
		startTime, endTime, shiftType, hours = "15:00", "23:00", "evening", 8
	case "night12":
		startTime, endTime, shiftType, hours = "19:00", "07:00", "night", 12
	case "night8":
		startTime, endTime, shiftType, hours = "23:00", "07:00", "night", 8
	default:
		startTime, endTime, shiftType, hours = "07:00", "15:00", "day", 8
	}

	cleanNotes := strings.TrimSpace(notes)
	if len(cleanNotes) > 64 {
		cleanNotes = cleanNotes[:64]
	}

	defaultStore.mu.Lock()
	defer defaultStore.mu.Unlock()

	msg := fmt.Sprintf("Added open %s shift on %s.", deptCode, dayLabelOf(dayKey))
	if staffID > 0 {
		st, ok := defaultStore.staffByIDLocked(staffID)
		if !ok {
			return MutationResult{OK: false, Error: "Selected staff member does not exist.", Roster: defaultStore.buildRosterLocked()}
		}
		msg = fmt.Sprintf("Scheduled %s (%s) on %s.", st.Name, deptCode, dayLabelOf(dayKey))
	}

	sh := Shift{
		ID:         defaultStore.nextShiftID,
		StaffID:    staffID,
		Department: deptCode,
		DeptColor:  deptColorOf(deptCode),
		Day:        dayKey,
		StartTime:  startTime,
		EndTime:    endTime,
		ShiftType:  shiftType,
		Hours:      hours,
		Notes:      cleanNotes,
	}
	defaultStore.nextShiftID++
	defaultStore.shifts = append(defaultStore.shifts, sh)

	return MutationResult{OK: true, Message: msg, Roster: defaultStore.buildRosterLocked()}
}

// ClaimOpenShift assigns an open shift to the staff member matching the active role persona.
func ClaimOpenShift(shiftID int, role string) MutationResult {
	claimerID := RolePersonaID(role)

	defaultStore.mu.Lock()
	defer defaultStore.mu.Unlock()

	st, ok := defaultStore.staffByIDLocked(claimerID)
	if !ok {
		return MutationResult{OK: false, Error: "Active staff profile not found.", Roster: defaultStore.buildRosterLocked()}
	}

	for i := range defaultStore.shifts {
		if defaultStore.shifts[i].ID == shiftID {
			if defaultStore.shifts[i].StaffID != 0 {
				return MutationResult{OK: false, Error: "This shift has already been claimed.", Roster: defaultStore.buildRosterLocked()}
			}
			defaultStore.shifts[i].StaffID = claimerID
			msg := fmt.Sprintf("%s claimed %s shift (%s %s-%s).", st.Name, defaultStore.shifts[i].Department, dayLabelOf(defaultStore.shifts[i].Day), defaultStore.shifts[i].StartTime, defaultStore.shifts[i].EndTime)
			return MutationResult{OK: true, Message: msg, Roster: defaultStore.buildRosterLocked()}
		}
	}
	return MutationResult{OK: false, Error: "Shift not found.", Roster: defaultStore.buildRosterLocked()}
}

// UnassignShift moves an assigned shift back into the Open Shifts pool.
func UnassignShift(shiftID int) MutationResult {
	defaultStore.mu.Lock()
	defer defaultStore.mu.Unlock()

	for i := range defaultStore.shifts {
		if defaultStore.shifts[i].ID == shiftID {
			defaultStore.shifts[i].StaffID = 0
			msg := fmt.Sprintf("Released %s shift on %s back to Open Shifts.", defaultStore.shifts[i].Department, dayLabelOf(defaultStore.shifts[i].Day))
			return MutationResult{OK: true, Message: msg, Roster: defaultStore.buildRosterLocked()}
		}
	}
	return MutationResult{OK: false, Error: "Shift not found.", Roster: defaultStore.buildRosterLocked()}
}

// DeleteShift removes a shift completely from the weekly schedule.
func DeleteShift(shiftID int) MutationResult {
	defaultStore.mu.Lock()
	defer defaultStore.mu.Unlock()

	for i := range defaultStore.shifts {
		if defaultStore.shifts[i].ID == shiftID {
			dept := defaultStore.shifts[i].Department
			day := dayLabelOf(defaultStore.shifts[i].Day)
			defaultStore.shifts = append(defaultStore.shifts[:i], defaultStore.shifts[i+1:]...)
			return MutationResult{OK: true, Message: fmt.Sprintf("Removed %s shift on %s.", dept, day), Roster: defaultStore.buildRosterLocked()}
		}
	}
	return MutationResult{OK: false, Error: "Shift not found.", Roster: defaultStore.buildRosterLocked()}
}

// DecideRequest approves or rejects a pending Shift Swap or Time-Off request.
func DecideRequest(reqID int, decision, reviewerRole string) RequestResult {
	if reviewerRole != "manager" && reviewerRole != "charge" {
		return RequestResult{
			OK:       false,
			Error:    "Switch role to Operations Manager or Charge Nurse to approve or reject requests.",
			Snapshot: GetRequests(),
		}
	}
	dec := strings.ToLower(strings.TrimSpace(decision))
	if dec != "approved" && dec != "rejected" {
		return RequestResult{OK: false, Error: "Decision must be approved or rejected.", Snapshot: GetRequests()}
	}

	defaultStore.mu.Lock()
	defer defaultStore.mu.Unlock()

	for i := range defaultStore.requests {
		if defaultStore.requests[i].ID == reqID {
			if defaultStore.requests[i].Status != "pending" {
				return RequestResult{OK: false, Error: "This request has already been decided.", Snapshot: defaultStore.buildRequestsLocked()}
			}
			defaultStore.requests[i].Status = dec
			defaultStore.requests[i].ReviewedBy = RoleReviewerName(reviewerRole)

			// If approving a shift swap, apply the reassignment in the live schedule!
			if dec == "approved" && defaultStore.requests[i].Kind == "swap" && defaultStore.requests[i].ShiftID > 0 {
				for si := range defaultStore.shifts {
					if defaultStore.shifts[si].ID == defaultStore.requests[i].ShiftID {
						defaultStore.shifts[si].StaffID = defaultStore.requests[i].TargetStaffID
						break
					}
				}
			}

			msg := fmt.Sprintf("Request #%d marked %s.", reqID, dec)
			return RequestResult{OK: true, Message: msg, Snapshot: defaultStore.buildRequestsLocked()}
		}
	}
	return RequestResult{OK: false, Error: "Request not found.", Snapshot: defaultStore.buildRequestsLocked()}
}

// SubmitSwapRequest adds a new pending shift swap request to the queue.
func SubmitSwapRequest(shiftID, targetStaffID int, reason, role string) RequestResult {
	cleanReason := strings.TrimSpace(reason)
	if len(cleanReason) < 3 {
		return RequestResult{OK: false, Error: "Please provide a brief reason (at least 3 characters).", Snapshot: GetRequests()}
	}

	defaultStore.mu.Lock()
	defer defaultStore.mu.Unlock()

	var chosen *Shift
	for i := range defaultStore.shifts {
		if defaultStore.shifts[i].ID == shiftID {
			chosen = &defaultStore.shifts[i]
			break
		}
	}
	if chosen == nil || chosen.StaffID == 0 {
		return RequestResult{OK: false, Error: "Select a valid assigned shift to swap.", Snapshot: defaultStore.buildRequestsLocked()}
	}

	reqStaff, ok := defaultStore.staffByIDLocked(chosen.StaffID)
	if !ok {
		reqStaff, _ = defaultStore.staffByIDLocked(RolePersonaID(role))
	}

	targetName := "Open Shift Pool"
	if targetStaffID > 0 {
		if tgt, ok := defaultStore.staffByIDLocked(targetStaffID); ok {
			targetName = tgt.Name
		} else {
			targetStaffID = 0
		}
	}

	req := ApprovalRequest{
		ID:            defaultStore.nextReqID,
		Kind:          "swap",
		Status:        "pending",
		RequesterID:   reqStaff.ID,
		RequesterName: reqStaff.Name,
		Department:    chosen.Department,
		DeptColor:     deptColorOf(chosen.Department),
		ShiftID:       chosen.ID,
		TargetStaffID: targetStaffID,
		TargetName:    targetName,
		Summary:       fmt.Sprintf("%s · %s-%s (%dh %s)", dayLabelOf(chosen.Day), chosen.StartTime, chosen.EndTime, chosen.Hours, chosen.Department),
		Reason:        cleanReason,
	}
	defaultStore.nextReqID++
	defaultStore.requests = append([]ApprovalRequest{req}, defaultStore.requests...)

	return RequestResult{OK: true, Message: "Shift swap request submitted for approval.", Snapshot: defaultStore.buildRequestsLocked()}
}

// SubmitTimeOffRequest adds a new pending time-off request to the queue.
func SubmitTimeOffRequest(leaveType, dates, reason, role string) RequestResult {
	cleanDates := strings.TrimSpace(dates)
	cleanReason := strings.TrimSpace(reason)
	if len(cleanDates) < 3 {
		return RequestResult{OK: false, Error: "Enter requested dates (e.g. Fri Dec 18 - Sat Dec 19).", Snapshot: GetRequests()}
	}
	if len(cleanReason) < 3 {
		return RequestResult{OK: false, Error: "Please provide a brief reason.", Snapshot: GetRequests()}
	}

	lt := strings.TrimSpace(leaveType)
	if lt == "" {
		lt = "PTO"
	}

	defaultStore.mu.Lock()
	defer defaultStore.mu.Unlock()

	requester, _ := defaultStore.staffByIDLocked(RolePersonaID(role))
	req := ApprovalRequest{
		ID:            defaultStore.nextReqID,
		Kind:          "pto",
		Status:        "pending",
		RequesterID:   requester.ID,
		RequesterName: requester.Name,
		Department:    requester.Department,
		DeptColor:     deptColorOf(requester.Department),
		TargetName:    lt,
		Summary:       cleanDates,
		Reason:        cleanReason,
	}
	defaultStore.nextReqID++
	defaultStore.requests = append([]ApprovalRequest{req}, defaultStore.requests...)

	return RequestResult{OK: true, Message: "Time-off request submitted for approval.", Snapshot: defaultStore.buildRequestsLocked()}
}

// Reset restores the pre-seeded hospital schedule, staff, and approval requests.
func Reset() RosterSnapshot {
	defaultStore.mu.Lock()
	defer defaultStore.mu.Unlock()
	defaultStore.resetLocked()
	return defaultStore.buildRosterLocked()
}
