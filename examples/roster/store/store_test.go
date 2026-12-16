package store

import (
	"sync"
	"testing"
)

func TestRosterStoreSeedAndMutations(t *testing.T) {
	snap := Reset()
	if len(snap.Departments) != 4 {
		t.Fatalf("expected 4 departments, got %d", len(snap.Departments))
	}
	if len(snap.Days) != 7 {
		t.Fatalf("expected 7 days Mon-Sun, got %d", len(snap.Days))
	}
	if snap.OpenCount != 5 {
		t.Fatalf("expected 5 seeded open shifts, got %d", snap.OpenCount)
	}
	if snap.OvertimeStaff < 2 {
		t.Fatalf("expected at least 2 seeded overtime (>40h) staff, got %d", snap.OvertimeStaff)
	}
	if snap.PendingCount != 3 {
		t.Fatalf("expected 3 pending requests, got %d", snap.PendingCount)
	}

	// Claim an open shift
	claimed := ClaimOpenShift(36, "staff")
	if !claimed.OK || claimed.Roster.OpenCount != 4 {
		t.Fatalf("expected claim to reduce open shifts to 4, got ok=%v open=%d err=%s", claimed.OK, claimed.Roster.OpenCount, claimed.Error)
	}

	// Add and delete a shift
	added := AddShift(3, "ER", "fri", "day12", "Surge cover")
	if !added.OK {
		t.Fatalf("expected add shift to succeed: %s", added.Error)
	}
	lastID := added.Roster.Shifts[len(added.Roster.Shifts)-1].ID

	unassigned := UnassignShift(lastID)
	if !unassigned.OK || unassigned.Roster.OpenCount != 5 {
		t.Fatalf("expected unassign to return shift to open pool, got ok=%v open=%d", unassigned.OK, unassigned.Roster.OpenCount)
	}

	deleted := DeleteShift(lastID)
	if !deleted.OK || deleted.Roster.OpenCount != 4 {
		t.Fatalf("expected delete to remove open shift, got ok=%v open=%d", deleted.OK, deleted.Roster.OpenCount)
	}

	// Staff cannot approve requests; manager can
	denied := DecideRequest(1, "approved", "staff")
	if denied.OK {
		t.Fatalf("expected staff approval to be rejected")
	}
	approved := DecideRequest(1, "approved", "manager")
	if !approved.OK || approved.Snapshot.PendingCount != 2 {
		t.Fatalf("expected manager approval to reduce pending count to 2, got ok=%v pending=%d", approved.OK, approved.Snapshot.PendingCount)
	}

	// Submit new PTO request
	sub := SubmitTimeOffRequest("PTO", "Mon Dec 21 - Tue Dec 22", "Holiday travel", "staff")
	if !sub.OK || sub.Snapshot.PendingCount != 3 {
		t.Fatalf("expected PTO submission to bring pending count to 3, got ok=%v pending=%d", sub.OK, sub.Snapshot.PendingCount)
	}

	// Staff directory compliance check
	dir := GetStaffDirectory()
	if dir.TotalStaff != 10 || dir.TotalHours <= 0 {
		t.Fatalf("unexpected directory summary: %+v", dir)
	}

	Reset()
}

func TestRosterStoreConcurrency(t *testing.T) {
	Reset()
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = GetRoster()
			_ = GetRequests()
			_ = GetStaffDirectory()
			_ = PendingCount()
		}()
	}
	wg.Wait()
	Reset()
}
