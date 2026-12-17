package lyn_test

import (
	"context"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
)

// A condition decided ahead of its statement that panics is neither true nor false: nothing its branches need is sent.
// The panic comes back where the component's own code reads it.
func TestDecidePanics(t *testing.T) {
	rc := lyn.NewRenderContext(context.Background())
	var user *struct{ Admin bool }
	rc.Decide(0, func() bool { return user.Admin })
	if rc.Is(0) || rc.IsNot(0) {
		t.Error("a condition that panicked has an outcome")
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("Decided didn't panic")
			}
		}()
		rc.Decided(0)
	}()
	rc.Decide(1, func() bool { return false })
	if rc.Is(1) || !rc.IsNot(1) || rc.Decided(1) {
		t.Error("condition 1 is false")
	}
	rc.DecideCase(0, func() int { panic("x") })
	if rc.Took(0) != 0 {
		t.Error("a switch that panicked took a case")
	}
}

func TestConditionsInLoops(t *testing.T) {
	rc := lyn.NewRenderContext(context.Background())
	for _, role := range []string{"a", "guest"} {
		rc.Cond(0, role == "guest")
	}
	if !rc.Was(0, true) || !rc.Was(0, false) || !rc.Is(0) {
		t.Error("the condition was false, then true")
	}
	if rc.Was(1, true) || rc.Was(1, false) {
		t.Error("a condition that never ran had a value")
	}
}

// What is captured later can depend on the markup the render made.
func TestCaptureLater(t *testing.T) {
	rc := lyn.NewRenderContext(context.Background()).BeginIsland("demo.X")
	for _, slot := range []string{"t0", "t1"} {
		slot := slot
		rc.CaptureLater(func() {
			if rc.Shown(slot) {
				rc.Capture(map[string]any{"of_" + slot: true})
			}
		})
	}
	html := lyn.Render(rc.FinishIsland(lyn.Element("p", nil, lyn.Show(rc, "t0", rc.ReactiveText(0, "x")))))
	if !strings.Contains(html, `"of_t0":true`) || strings.Contains(html, "of_t1") {
		t.Errorf("wrong captures: %s", html)
	}
}
