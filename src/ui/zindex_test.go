package ui

import (
	"testing"
)

func TestUIZIndexAliases(t *testing.T) {
	defer ZIndexReset()
	ZIndexReset()

	if got := ZIndex("modal"); got != 500 {
		t.Fatalf("expected 500, got %d", got)
	}
	if got := ZIndex("modal", 5); got != 505 {
		t.Fatalf("expected 505, got %d", got)
	}
	if got := ZIndexNext("modal"); got != 501 {
		t.Fatalf("expected 501, got %d", got)
	}
	if got := ZIndexCurrent("modal"); got != 501 {
		t.Fatalf("expected 501, got %d", got)
	}
	if !ZIndexRelease("modal", 501) {
		t.Fatalf("expected release to succeed")
	}
	if got := ZIndexCurrent("modal"); got != 500 {
		t.Fatalf("expected 500 after release, got %d", got)
	}

	// Ensure unknown-layer panic does not leak the read lock.
	func() {
		defer func() {
			if r := recover(); r == nil {
				t.Fatalf("expected panic for unknown layer")
			}
		}()
		_ = ZIndex("nonexistent")
	}()
	// This acquires a write lock; it would deadlock if the panic leaked RLock.
	if err := ZIndexConfigure(map[string]int{"tour": 900}); err != nil {
		t.Fatalf("configure after recovered panic failed: %v", err)
	}
	if got := ZIndex("tour"); got != 900 {
		t.Fatalf("expected tour=900, got %d", got)
	}

	layers := ZIndexLayers()
	if layers["tour"] != 900 {
		t.Fatalf("expected tour in ZIndexLayers, got %+v", layers)
	}
	ZIndexNext("modal")
	stack := ZIndexStack("modal")
	if len(stack) == 0 {
		t.Fatalf("expected non-empty ZIndexStack for modal")
	}
	css := ZIndexCSSVars(":root")
	if css == "" {
		t.Fatalf("expected non-empty ZIndexCSSVars output")
	}
}
