package lyn_test

import (
	"fmt"
	"math"
	"reflect"
	"sort"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
)

type customStringer struct{ s string }

func (c customStringer) String() string { return c.s }

func TestNodeTextAndChildHTML(t *testing.T) {
	// Render(nil)
	if got := lyn.Render(nil); got != "" {
		t.Fatalf("Render(nil) = %q, want empty", got)
	}

	// Text with nil, bool, empty string returns nil node
	for _, v := range []any{nil, true, false, ""} {
		if n := lyn.Text(v); n != nil {
			t.Errorf("Text(%#v) = %v, want nil", v, n)
		}
	}

	// formatText via TextString across all types
	cases := []struct {
		in   any
		want string
	}{
		{nil, ""},
		{"a < b & c", "a &lt; b &amp; c"},
		{true, ""},
		{false, ""},
		{42, "42"},
		{int64(-99), "-99"},
		{int32(7), "7"},
		{uint(8), "8"},
		{uint64(16), "16"},
		{float64(3.25), "3.25"},
		{float32(1.5), "1.5"},
		{lyn.RawHTML("<b>hi</b>"), "&lt;b&gt;hi&lt;/b&gt;"},
		{[]any{"x", 1, true, nil, "y"}, "x1y"},
		{[2]int{10, 20}, "1020"},
		{customStringer{"<ok>"}, "&lt;ok&gt;"},
	}
	for _, tc := range cases {
		if got := lyn.TextString(tc.in); got != tc.want {
			t.Errorf("TextString(%#v) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// ChildHTML: nil, Node, []Node (with nil element), scalar text
	if got := lyn.ChildHTML(nil); got != "" {
		t.Errorf("ChildHTML(nil) = %q", got)
	}
	if got := lyn.ChildHTML(lyn.Element("em", nil, lyn.Text("hi"))); got != "<em>hi</em>" {
		t.Errorf("ChildHTML(Node) = %q", got)
	}
	if got := lyn.ChildHTML([]lyn.Node{lyn.Text("a"), nil, lyn.RawHTML("<span>b</span>")}); got != "a<span>b</span>" {
		t.Errorf("ChildHTML([]Node) = %q", got)
	}
	if got := lyn.ChildHTML("1 < 2"); got != "1 &lt; 2" {
		t.Errorf("ChildHTML(scalar) = %q", got)
	}

	// Fragment with nil children
	frag := lyn.Fragment(lyn.Text("a"), nil, lyn.Element("b", nil, lyn.Text("c")))
	if got := lyn.Render(frag); got != "a<b>c</b>" {
		t.Errorf("Fragment = %q, want a<b>c</b>", got)
	}
}

func TestElementAndAttrs(t *testing.T) {
	// Void element ignores children
	img := lyn.Element("img", []lyn.Attr{{Name: "src", Value: "/a.png"}, {Name: "alt", Value: `a "quote"`}}, lyn.Text("ignored"))
	if got := lyn.Render(img); got != `<img src="/a.png" alt="a &#34;quote&#34;">` {
		t.Errorf("void img = %q", got)
	}

	// className -> class, htmlFor -> for, nil children skipped
	lbl := lyn.Element("label", []lyn.Attr{
		{Name: "className", Value: "lbl"},
		{Name: "htmlFor", Value: "email"},
	}, nil, lyn.Text("Email"))
	if got := lyn.Render(lbl); got != `<label class="lbl" for="email">Email</label>` {
		t.Errorf("label = %q", got)
	}

	// html attribute (raw inner HTML) with string, nil, false
	rawDiv := lyn.Element("div", []lyn.Attr{{Name: "html", Value: "<span>raw</span>"}}, lyn.Text("ignored"))
	if got := lyn.Render(rawDiv); got != `<div data-pe-html=""><span>raw</span></div>` {
		t.Errorf("html attr = %q", got)
	}
	nilHTMLDiv := lyn.Element("div", []lyn.Attr{{Name: "html", Value: nil}}, lyn.Text("ignored"))
	if got := lyn.Render(nilHTMLDiv); got != `<div data-pe-html=""></div>` {
		t.Errorf("nil html attr = %q", got)
	}
	falseHTMLDiv := lyn.Element("div", []lyn.Attr{{Name: "html", Value: false}})
	if got := lyn.Render(falseHTMLDiv); got != `<div data-pe-html=""></div>` {
		t.Errorf("false html attr = %q", got)
	}

	// textarea value attribute
	ta := lyn.Element("textarea", []lyn.Attr{{Name: "name", Value: "bio"}, {Name: "value", Value: "<b>hi</b>"}}, lyn.Text("ignored"))
	if got := lyn.Render(ta); got != `<textarea name="bio">&lt;b&gt;hi&lt;/b&gt;</textarea>` {
		t.Errorf("textarea = %q", got)
	}
	for _, text := range []string{"\nsecond", "\r\nsecond"} { // (browsers drop the first line break)
		if got := lyn.Render(lyn.Element("textarea", []lyn.Attr{{Name: "value", Value: text}})); got != "<textarea>\n"+text+"</textarea>" {
			t.Errorf("textarea with a line break first = %q", got)
		}
	}
	taNil := lyn.Element("textarea", []lyn.Attr{{Name: "value", Value: nil}})
	if got := lyn.Render(taNil); got != `<textarea></textarea>` {
		t.Errorf("textarea nil = %q", got)
	}

	// F1-09: select value attribute propagates selected onto direct & nested option children
	selDirect := lyn.Element("select", []lyn.Attr{{Name: "name", Value: "perPage"}, {Name: "value", Value: "25"}},
		lyn.Element("option", []lyn.Attr{{Name: "value", Value: "10"}}, lyn.Text("10")),
		lyn.Element("option", []lyn.Attr{{Name: "value", Value: "25"}}, lyn.Text("25")),
		lyn.Element("option", []lyn.Attr{{Name: "value", Value: "50"}}, lyn.Text("50")),
	)
	if got := lyn.Render(selDirect); got != `<select name="perPage"><option value="10">10</option><option value="25" selected>25</option><option value="50">50</option></select>` {
		t.Errorf("select direct = %q", got)
	}

	// Nested optgroup + Fragment + stale selected removal + escaped entity value + single/unquoted + text fallback
	selNested := lyn.Element("select", []lyn.Attr{{Name: "value", Value: "a & b"}},
		lyn.Element("optgroup", []lyn.Attr{{Name: "label", Value: "G"}},
			lyn.Fragment(
				lyn.Element("option", []lyn.Attr{{Name: "value", Value: "old"}, {Name: "selected", Value: true}}, lyn.Text("Old")),
				lyn.Element("option", []lyn.Attr{{Name: "value", Value: "a & b"}}, lyn.Text("A & B")),
			),
		),
	)
	if got := lyn.Render(selNested); got != `<select><optgroup label="G"><option value="old">Old</option><option value="a &amp; b" selected>A &amp; B</option></optgroup></select>` {
		t.Errorf("select nested = %q", got)
	}

	// Option without value attr (matches trimmed text) + raw HTML single/unquoted value attrs + option at EOF
	selText := lyn.Element("select", []lyn.Attr{{Name: "value", Value: "Banana"}},
		lyn.Element("option", nil, lyn.Text("Apple")),
		lyn.Element("option", nil, lyn.Text("  Banana  ")),
	)
	if got := lyn.Render(selText); got != `<select><option>Apple</option><option selected>  Banana  </option></select>` {
		t.Errorf("select text fallback = %q", got)
	}
	selRawQuotes := lyn.Element("select", []lyn.Attr{{Name: "value", Value: []string{"sq", "uq", "tail"}}},
		lyn.RawHTML(`<option value='sq'>SQ</option><option value=uq>UQ</option><option>tail`),
	)
	if got := lyn.Render(selRawQuotes); got != `<select><option value='sq' selected>SQ</option><option value=uq selected>UQ</option><option selected>tail</select>` {
		t.Errorf("select multi + raw quotes = %q", got)
	}
	selEmptyVal := lyn.Element("select", []lyn.Attr{{Name: "value", Value: ""}},
		lyn.Element("option", []lyn.Attr{{Name: "value", Value: ""}}, lyn.Text("All")),
		lyn.Element("option", []lyn.Attr{{Name: "value", Value: "1"}}, lyn.Text("One")),
	)
	if got := lyn.Render(selEmptyVal); got != `<select><option value="" selected>All</option><option value="1">One</option></select>` {
		t.Errorf("select empty value = %q", got)
	}
	selNoOpts := lyn.Element("select", []lyn.Attr{{Name: "value", Value: "x"}}, nil)
	if got := lyn.Render(selNoOpts); got != `<select></select>` {
		t.Errorf("select no opts = %q", got)
	}
	selNilVal := lyn.Element("select", []lyn.Attr{{Name: "value", Value: nil}},
		lyn.Element("option", []lyn.Attr{{Name: "value", Value: "a"}, {Name: "selected", Value: true}}, lyn.Text("A")),
	)
	if got := lyn.Render(selNilVal); got != `<select><option value="a">A</option></select>` {
		t.Errorf("select nil value = %q", got)
	}

	// AttrHTML across class, style, boolean, regular, className/htmlFor, strVal & truthy branches
	attrCases := []struct {
		name string
		val  any
		want string
	}{
		{"className", "btn", ` class="btn"`},
		{"htmlFor", "id1", ` for="id1"`},
		// Boolean attrs (truthy coverage)
		{"disabled", nil, ""},
		{"disabled", false, ""},
		{"disabled", true, " disabled"},
		{"disabled", "", ""},
		{"disabled", "yes", " disabled"},
		{"disabled", 0, ""},
		{"disabled", 1, " disabled"},
		{"disabled", int64(0), ""},
		{"disabled", int64(2), " disabled"},
		{"disabled", float64(0), ""},
		{"disabled", float64(0.5), " disabled"},
		{"disabled", []int{}, ""},
		{"disabled", []int{1}, " disabled"},
		{"disabled", map[string]int{}, ""},
		{"disabled", map[string]int{"a": 1}, " disabled"},
		{"disabled", [0]int{}, ""},
		{"disabled", [1]int{1}, " disabled"},
		{"disabled", customStringer{"x"}, " disabled"},
		// Class formatting
		{"class", nil, ""},
		{"class", false, ""},
		{"class", "", ""},
		{"class", "a b", ` class="a b"`},
		{"class", []string{"a", "", "b"}, ` class="a b"`},
		{"class", map[string]bool{"b": true, "a": true, "c": false}, ` class="a b"`},
		{"class", map[string]any{"b": 1, "a": "yes", "c": 0, "d": nil}, ` class="a b"`},
		{"class", 123, ` class="123"`},
		// Style formatting
		{"style", nil, ""},
		{"style", false, ""},
		{"style", "", ""},
		{"style", "color:red", ` style="color:red"`},
		{"style", map[string]string{"color": "red", "margin": "", "padding": "4px"}, ` style="color:red;padding:4px"`},
		{"style", map[string]any{"color": "blue", "z-index": 10, "empty": nil, "off": false}, ` style="color:blue;z-index:10"`},
		{"style", customStringer{"display:flex"}, ` style="display:flex"`},
		// Regular attrs + strVal coverage
		{"data-x", nil, ""},
		{"data-x", false, ""},
		{"data-x", true, " data-x"},
		{"data-x", "val", ` data-x="val"`},
		{"data-x", 42, ` data-x="42"`},
		{"data-x", int64(99), ` data-x="99"`},
		{"data-x", float64(1.5), ` data-x="1.5"`},
		{"data-x", customStringer{"str"}, ` data-x="str"`},
	}
	for _, tc := range attrCases {
		if got := lyn.AttrHTML(tc.name, tc.val); got != tc.want {
			t.Errorf("AttrHTML(%q, %#v) = %q, want %q", tc.name, tc.val, got, tc.want)
		}
	}

	// Str() covers strVal for nil, bool true/false, int, int64, float64, string, default
	strCases := []struct {
		in   any
		want string
	}{
		{nil, ""},
		{"abc", "abc"},
		{true, "true"},
		{false, "false"},
		{7, "7"},
		{int64(8), "8"},
		{float64(2.5), "2.5"},
		{customStringer{"ok"}, "ok"},
	}
	for _, tc := range strCases {
		if got := lyn.Str(tc.in); got != tc.want {
			t.Errorf("Str(%#v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestCollectionAndFormattingHelpers(t *testing.T) {
	// If
	if got := lyn.If(true, "yes", "no"); got != "yes" {
		t.Errorf("If(true) = %q", got)
	}
	if got := lyn.If(false, "yes", "no"); got != "no" {
		t.Errorf("If(false) = %q", got)
	}

	// Map & MapIndexed
	mNode := lyn.Map([]string{"a", "b"}, func(s string) lyn.Node {
		return lyn.Element("li", nil, lyn.Text(s))
	})
	if got := lyn.Render(mNode); got != "<li>a</li><li>b</li>" {
		t.Errorf("Map = %q", got)
	}
	miNode := lyn.MapIndexed([]string{"x", "y"}, func(i int, s string) lyn.Node {
		return lyn.Element("span", nil, lyn.Text(fmt.Sprintf("%d:%s", i, s)))
	})
	if got := lyn.Render(miNode); got != "<span>0:x</span><span>1:y</span>" {
		t.Errorf("MapIndexed = %q", got)
	}

	// Sum & SumSlice
	if got := lyn.Sum(map[string]int{"a": 2, "b": 3}); got != 5 {
		t.Errorf("Sum = %d", got)
	}
	if got := lyn.SumSlice([]float64{1.5, 2.5, 3.0}); got != 7.0 {
		t.Errorf("SumSlice = %v", got)
	}

	// Keys & Values
	mp := map[string]int{"c": 3, "a": 1, "b": 2}
	if got := lyn.Keys(mp); !reflect.DeepEqual(got, []string{"a", "b", "c"}) {
		t.Errorf("Keys = %v", got)
	}
	vals := lyn.Values(mp)
	sort.Ints(vals)
	if !reflect.DeepEqual(vals, []int{1, 2, 3}) {
		t.Errorf("Values = %v", vals)
	}

	// FormatNumber
	fmtCases := []struct {
		val  float64
		dec  int
		want string
	}{
		{0, 0, "0"},
		{123, 0, "123"},
		{1234, 0, "1,234"},
		{1234567.89, 2, "1,234,567.89"},
		{-123456.5, 1, "-123,456.5"},
		{1000000, -3, "1,000,000"},
		// DC-20 (feedback/doc-challenge-2026-12-17.md): not "+,Inf" and "-+,Inf"
		{math.Inf(1), 2, "+Inf"},
		{math.Inf(-1), 2, "-Inf"},
		{math.NaN(), 2, "NaN"},
		{0.125, 2, "0.12"}, // Go rounds the exact value half to even; the browser does the same (parity test)
	}
	for _, tc := range fmtCases {
		if got := lyn.FormatNumber(tc.val, tc.dec); got != tc.want {
			t.Errorf("FormatNumber(%v, %d) = %q, want %q", tc.val, tc.dec, got, tc.want)
		}
	}

	// Filter, MapSlice, FindOr, Any, Count, SumBy
	nums := []int{1, 2, 3, 4, 5}
	evens := lyn.Filter(nums, func(n int) bool { return n%2 == 0 })
	if !reflect.DeepEqual(evens, []int{2, 4}) {
		t.Errorf("Filter = %v", evens)
	}
	doubled := lyn.MapSlice(nums, func(n int) string { return fmt.Sprintf("%d", n*2) })
	if !reflect.DeepEqual(doubled, []string{"2", "4", "6", "8", "10"}) {
		t.Errorf("MapSlice = %v", doubled)
	}
	if got := lyn.FindOr(nums, func(n int) bool { return n > 3 }, -1); got != 4 {
		t.Errorf("FindOr found = %d", got)
	}
	if got := lyn.FindOr(nums, func(n int) bool { return n > 99 }, -1); got != -1 {
		t.Errorf("FindOr fallback = %d", got)
	}
	if !lyn.Any(nums, func(n int) bool { return n == 5 }) {
		t.Errorf("Any expected true")
	}
	if lyn.Any(nums, func(n int) bool { return n == 99 }) {
		t.Errorf("Any expected false")
	}
	if got := lyn.Count(nums, func(n int) bool { return n >= 3 }); got != 3 {
		t.Errorf("Count = %d", got)
	}
	if got := lyn.SumBy(nums, func(n int) float64 { return float64(n) * 0.5 }); math.Abs(got-7.5) > 1e-9 {
		t.Errorf("SumBy = %v", got)
	}

	// Float & Int across all supported types
	floatCases := []struct {
		in   any
		want float64
	}{
		{float64(3.5), 3.5},
		{float32(2.5), 2.5},
		{int(4), 4},
		{int64(5), 5},
		{int32(6), 6},
		{uint(7), 7},
		{" 8.25 ", 8.25},
		{"not-a-num", 0},
		{true, 1},
		{false, 0},
		{customStringer{"9.5"}, 9.5},
		{customStringer{"bad"}, 0},
	}
	for _, tc := range floatCases {
		if got := lyn.Float(tc.in); math.Abs(got-tc.want) > 1e-6 {
			t.Errorf("Float(%#v) = %v, want %v", tc.in, got, tc.want)
		}
	}
	if got := lyn.Int("42.9"); got != 42 {
		t.Errorf("Int = %d", got)
	}

	// Substr (normal, unicode, negative start, clamped negative start, out of range, length <= 0, clamped end)
	substrCases := []struct {
		s          string
		start, len int
		want       string
	}{
		{"hello world", 0, 5, "hello"},
		{"héllo 🌍!", 1, 5, "éllo "},
		{"abcdef", -2, 2, "ef"},
		{"abc", -10, 2, "ab"},
		{"abc", 5, 2, ""},
		{"abc", 0, 0, ""},
		{"abc", 0, -1, ""},
		{"abc", 1, 100, "bc"},
	}
	for _, tc := range substrCases {
		if got := lyn.Substr(tc.s, tc.start, tc.len); got != tc.want {
			t.Errorf("Substr(%q, %d, %d) = %q, want %q", tc.s, tc.start, tc.len, got, tc.want)
		}
	}
}

// DC-22: text children as the browser shows them: booleans and nil pointers render nothing, other pointers
// their value (not an address).
func TestTextOfBoolsAndPointers(t *testing.T) {
	var nilInt *int
	n := 7
	s := "hi"
	cases := []struct {
		val  any
		want string
	}{
		{true, ""}, {false, ""}, {nil, ""}, {nilInt, ""}, {&n, "7"}, {&s, "hi"}, {&customStringer{"str"}, "str"},
	}
	for _, tc := range cases {
		if got := lyn.TextString(tc.val); got != tc.want {
			t.Errorf("TextString(%#v) = %q, want %q", tc.val, got, tc.want)
		}
		if got := lyn.ChildHTML(tc.val); got != tc.want {
			t.Errorf("ChildHTML(%#v) = %q, want %q", tc.val, got, tc.want)
		}
	}
}

// A float has 53 bits: whole numbers don't go through one.
func TestIntKeepsLargeNumbers(t *testing.T) {
	const big = 9007199254740993 // 2^53 + 1
	type id int64
	for _, v := range []any{int64(big), int(big), uint64(big), id(big), "9007199254740993", " 9007199254740993 ", "+9007199254740993"} {
		if got := lyn.Int(v); got != big {
			t.Errorf("%T %v is %d", v, v, got)
		}
	}
	for v, want := range map[any]int{nil: 0, "": 0, "x": 0, "-3.9": -3, "1e3": 1000, true: 1, 2.9: 2, float32(1.5): 1, int64(-big): -big, int32(-4): -4, uint(5): 5} {
		if got := lyn.Int(v); got != want {
			t.Errorf("%T %v is %d, want %d", v, v, got, want)
		}
	}
}
