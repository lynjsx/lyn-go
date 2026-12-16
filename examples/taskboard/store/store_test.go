package store

import (
	"sync"
	"testing"
)

func TestTaskStoreLifecycle(t *testing.T) {
	initial := Reset()
	if len(initial) != 8 {
		t.Fatalf("expected 8 seeded tasks, got %d", len(initial))
	}

	bad := Create("x", "high", "Elena Vance")
	if bad.OK || bad.Error == "" {
		t.Fatalf("expected short title to fail validation")
	}

	created := Create("Ship zero-CGO taskboard", "high", "Marcus Chen")
	if !created.OK {
		t.Fatalf("expected create to succeed, got error: %s", created.Error)
	}
	if len(created.Tasks) != 9 || created.Tasks[0].Title != "Ship zero-CGO taskboard" || created.Tasks[0].Column != "todo" {
		t.Fatalf("unexpected created task list: %+v", created.Tasks[0])
	}
	newID := created.Tasks[0].ID

	moved := Move(newID, "doing")
	if !moved.OK {
		t.Fatalf("expected move to succeed: %s", moved.Error)
	}
	if moved.Tasks[0].Column != "doing" {
		t.Fatalf("expected column doing, got %s", moved.Tasks[0].Column)
	}

	badCol := Move(newID, "archived")
	if badCol.OK {
		t.Fatalf("expected invalid column to fail")
	}

	deleted := Delete(newID)
	if !deleted.OK || len(deleted.Tasks) != 8 {
		t.Fatalf("expected delete to restore 8 tasks, got ok=%v len=%d", deleted.OK, len(deleted.Tasks))
	}
}

func TestTaskStoreConcurrency(t *testing.T) {
	Reset()
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res := Create("Concurrent task item", "low", "Bot")
			if res.OK && len(res.Tasks) > 0 {
				_ = Move(res.Tasks[0].ID, "done")
			}
			_ = List()
		}()
	}
	wg.Wait()
	Reset()
}
