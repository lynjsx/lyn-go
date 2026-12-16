package lyn_test

import (
	"strings"
	"testing"

	"github.com/lyn-framework/lyn-go/lyn"
	"github.com/lyn-framework/lyn-go/src/ui"
)

func TestZIndexDefaultsStackingConfigureAndCSSVars(t *testing.T) {
	lyn.ZIndexReset()
	t.Cleanup(lyn.ZIndexReset)

	// Default semantic hierarchy (matches phpeir)
	want := map[string]int{
		"base":     0,
		"sticky":   100,
		"dropdown": 200,
		"overlay":  300,
		"drawer":   400,
		"modal":    500,
		"popover":  600,
		"toast":    700,
		"tooltip":  800,
	}
	for name, expected := range want {
		if got := lyn.ZIndex(name); got != expected {
			t.Fatalf("ZIndex(%q) = %d, want %d", name, got, expected)
		}
	}
	if got := lyn.ZIndex("modal", 10); got != 510 {
		t.Fatalf("ZIndex(modal, 10) = %d, want 510", got)
	}

	// Dynamic stacking via ZIndexNext / ZIndexCurrent / ZIndexRelease / ZIndexStack
	if got := ui.ZIndexCurrent("modal"); got != 500 {
		t.Fatalf("empty modal current = %d, want 500", got)
	}
	z1 := ui.ZIndexNext("modal")
	z2 := ui.ZIndexNext("modal")
	if z1 != 501 || z2 != 502 || ui.ZIndexCurrent("modal") != 502 {
		t.Fatalf("stack mismatch: z1=%d z2=%d cur=%d", z1, z2, ui.ZIndexCurrent("modal"))
	}
	st := lyn.ZIndexStack("modal")
	if len(st) != 2 || st[0] != 501 || st[1] != 502 {
		t.Fatalf("unexpected stack: %v", st)
	}
	if !lyn.ZIndexRelease("modal", 502) || lyn.ZIndexCurrent("modal") != 501 {
		t.Fatalf("release top failed, cur=%d", lyn.ZIndexCurrent("modal"))
	}
	if lyn.ZIndexRelease("modal", 999) {
		t.Fatal("release missing value should return false")
	}
	if z3 := lyn.ZIndexNext("modal"); z3 != 502 {
		t.Fatalf("next after top release = %d, want 502", z3)
	}
	lyn.ZIndexRelease("modal", 501)
	lyn.ZIndexRelease("modal", 502)
	if lyn.ZIndexCurrent("modal") != 500 {
		t.Fatalf("expected 500 after releasing all, got %d", lyn.ZIndexCurrent("modal"))
	}

	// Configure merge & CSS custom properties
	if err := lyn.ZIndexConfigure(map[string]int{"banner": 150, "modal": 1000}); err != nil {
		t.Fatal(err)
	}
	if lyn.ZIndex("banner") != 150 || lyn.ZIndex("modal") != 1000 || lyn.ZIndex("tooltip") != 800 {
		t.Fatalf("merge configure mismatch: layers=%v", lyn.ZIndexLayers())
	}
	css := lyn.ZIndexCSSVars()
	if !strings.HasPrefix(css, ":root{") || !strings.Contains(css, "--z-banner:150") || !strings.Contains(css, "--z-modal:1000") {
		t.Fatalf("unexpected ZIndexCSSVars: %s", css)
	}

	// Invalid layer name rejected
	if err := lyn.ZIndexConfigure(map[string]int{"123bad!": 10}); err == nil {
		t.Fatal("expected error for invalid layer name")
	}

	// Replace mode
	if err := lyn.ZIndexConfigure(map[string]int{"only": 50}, true); err != nil {
		t.Fatal(err)
	}
	if layers := lyn.ZIndexLayers(); len(layers) != 1 || layers["only"] != 50 {
		t.Fatalf("expected replace layers, got %v", layers)
	}

	// Reset restores defaults
	lyn.ZIndexReset()
	if lyn.ZIndex("modal") != 500 {
		t.Fatalf("reset failed, modal=%d", lyn.ZIndex("modal"))
	}
}
