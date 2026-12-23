package auth

import (
	"context"
	"reflect"
	"testing"
)

func TestPermissionInternalHelpers(t *testing.T) {
	// PermissionCategoryOf
	if got := PermissionCategoryOf("*"); got != "System" {
		t.Fatalf("expected System, got %q", got)
	}
	if got := PermissionCategoryOf("billing_ops:refund"); got != "Billing Ops" {
		t.Fatalf("expected Billing Ops, got %q", got)
	}
	if got := PermissionCategoryOf("plain"); got != "General" {
		t.Fatalf("expected General, got %q", got)
	}

	// HumanizePermissionKey & humanizePermWord
	if got := HumanizePermissionKey("*"); got != "Full Access (All Permissions)" {
		t.Fatalf("unexpected wildcard label: %q", got)
	}
	if got := HumanizePermissionKey("..."); got != "..." {
		t.Fatalf("expected raw key when no parts, got %q", got)
	}
	if got := HumanizePermissionKey("billingOps.export-csv_rows"); got != "Billing Ops — Export Csv Rows" {
		t.Fatalf("unexpected humanized key: %q", got)
	}

	// slugifyPerm
	if got := slugifyPerm("!!!  --- "); got != "custom" {
		t.Fatalf("expected custom fallback slug, got %q", got)
	}
	if got := slugifyPerm("  Sales & Ops 2026! "); got != "sales_ops_2026" {
		t.Fatalf("unexpected slug: %q", got)
	}

	// parsePermissionDirectiveLine & splitQuotedTokens
	meta := parsePermissionDirectiveLine(`key="Orders.Refund" label="Refund \"VIP\" Order" group='Billing' desc="Allow refunds" fallback="None" enforce=false`)
	if meta.Key != "orders.refund" || meta.Label != `Refund "VIP" Order` || meta.Group != "Billing" ||
		meta.Description != "Allow refunds" || meta.Fallback != "None" || meta.Enforce {
		t.Fatalf("unexpected parsed directive meta: %+v", meta)
	}
	meta2 := parsePermissionDirectiveLine(`"tasks.view" category="Tasks" description="See tasks" enforce=0`)
	if meta2.Key != "tasks.view" || meta2.Group != "Tasks" || meta2.Description != "See tasks" || meta2.Enforce {
		t.Fatalf("unexpected parsed directive meta2: %+v", meta2)
	}

	// enclosingFuncAtLine & nextFuncAfterLine
	fnMap := []fnLine{{name: "First", line: 10}, {name: "Second", line: 30}}
	if got := enclosingFuncAtLine(fnMap, 5); got != "" {
		t.Fatalf("expected empty before first func, got %q", got)
	}
	if got := enclosingFuncAtLine(fnMap, 15); got != "First" {
		t.Fatalf("expected First, got %q", got)
	}
	if got := nextFuncAfterLine(fnMap, 8); got != "First" {
		t.Fatalf("expected First within 8 lines, got %q", got)
	}
	if got := nextFuncAfterLine(fnMap, 15); got != "" {
		t.Fatalf("expected empty when next func > 8 lines away, got %q", got)
	}

	// isInsideJSXReturn
	if isInsideJSXReturn("func X() {}", 999) {
		t.Fatal("expected false without return")
	}
	code := "func X() {\n return (\n <div>{isAllowed(\"a\")}</div>\n )\n}"
	if !isInsideJSXReturn(code, len(code)-5) {
		t.Fatal("expected true inside JSX return")
	}

	// toInt64
	intCases := []struct {
		in   any
		want int64
	}{
		{int64(7), 7},
		{int(8), 8},
		{int32(9), 9},
		{uint64(10), 10},
		{float64(11), 11},
		{" 12 ", 12},
		{[]byte("13"), 13},
		{struct{}{}, 0},
	}
	for _, tc := range intCases {
		if got := toInt64(tc.in); got != tc.want {
			t.Errorf("toInt64(%T %v) = %d, want %d", tc.in, tc.in, got, tc.want)
		}
	}

	// toBool
	boolCases := []struct {
		in   any
		def  bool
		want bool
	}{
		{nil, true, true},
		{true, false, true},
		{false, true, false},
		{int64(1), false, true},
		{int64(0), true, false},
		{int(2), false, true},
		{"yes", false, true},
		{"TRUE", false, true},
		{"0", true, false},
		{struct{}{}, true, true},
	}
	for _, tc := range boolCases {
		if got := toBool(tc.in, tc.def); got != tc.want {
			t.Errorf("toBool(%T %v, %v) = %v, want %v", tc.in, tc.in, tc.def, got, tc.want)
		}
	}

	// strField
	if strField(nil) != "" || strField("abc") != "abc" || strField([]byte("xyz")) != "xyz" || strField(42) != "42" {
		t.Fatal("strField failed for one or more input types")
	}

	// userRoleIDsMemLocked / userRoleIDsDB nil user
	pm := NewPermissionManager(nil)
	if got := pm.userRoleIDsMemLocked(nil); got != nil {
		t.Fatalf("expected nil, got %v", got)
	}
	if got, err := pm.userRoleIDsDB(context.Background(), nil, nil); got != nil || err != nil {
		t.Fatalf("expected nil, got %v", got)
	}

	// Verify uniqueInt64s & uniqueStrings
	if got := uniqueInt64s([]int64{3, 0, -1, 1, 3}); !reflect.DeepEqual(got, []int64{1, 3}) {
		t.Fatalf("unexpected uniqueInt64s: %v", got)
	}
	if got := uniqueStrings([]string{" a ", "", "b", "a"}); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("unexpected uniqueStrings: %v", got)
	}
}
