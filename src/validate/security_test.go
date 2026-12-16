package validate_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/lyn-framework/lyn-go/src/validate"
)

func fieldErrs(t *testing.T, err error) map[string][]string {
	t.Helper()
	var ve *validate.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("expected *ValidationError, got %T %v", err, err)
	}
	return ve.Errors
}

// Finding 8: an unknown or malformed rule must never silently disable validation.
func TestUnknownAndMalformedRulesFailClosed(t *testing.T) {
	for _, rule := range []string{
		"requried|email", "required|emial", "min", "max:abc", "min:NaN", "max:Inf", "email:rfc",
		"in:", "regex:[unclosed", "required|dive",
	} {
		// The field is even absent: the rule definition itself is wrong, so validation must fail.
		_, err := validate.Validate(map[string]any{}, map[string]string{"email": rule})
		var re *validate.RuleError
		if !errors.As(err, &re) || !errors.Is(err, validate.ErrInvalidRule) || re.Field != "email" || !strings.Contains(err.Error(), "email") {
			t.Fatalf("rule %q: expected *RuleError, got %T %v", rule, err, err)
		}
	}
	type Typo struct {
		Email string `json:"email" validate:"requried,email"`
	}
	if err := validate.Struct(Typo{}); !errors.Is(err, validate.ErrInvalidRule) {
		t.Fatalf("expected RuleError from Struct typo, got %v", err)
	}
}

func TestWildcardsMapsMissingParentsAndOutputShape(t *testing.T) {
	data := map[string]any{
		"tags":   []any{"go", "lyn"},
		"items":  []any{map[string]any{"name": "Pen", "price": 2, "is_admin": true}, map[string]any{"name": "Ink"}},
		"prices": map[string]any{"a": 1, "b": "x"},
	}
	_, err := validate.Validate(data, map[string]string{"prices.*": "numeric"})
	if errs := fieldErrs(t, err); len(errs["prices.b"]) == 0 || len(errs["prices.a"]) != 0 {
		t.Fatalf("map wildcard not validated: %v", errs)
	}
	_, err = validate.Validate(map[string]any{"tags": "scalar", "ids": map[int]any{1: 1}}, map[string]string{"tags.*": "string", "ids.*": "int"})
	if errs := fieldErrs(t, err); len(errs["tags"]) == 0 || len(errs["ids"]) == 0 {
		t.Fatalf("scalar/non-string-keyed parent of a wildcard must error: %v", errs)
	}
	_, err = validate.Validate(map[string]any{"items": []any{"not-a-map", nil, map[string]any{}}}, map[string]string{"items.*.name": "required"})
	if errs := fieldErrs(t, err); len(errs["items.0.name"]) == 0 || len(errs["items.1.name"]) == 0 || len(errs["items.2.name"]) == 0 {
		t.Fatalf("required on wildcard children not enforced: %v", errs)
	}
	_, err = validate.Validate(map[string]any{"tags": []any{"", "  ", "ok"}}, map[string]string{"tags.*": "required|string"})
	if errs := fieldErrs(t, err); len(errs["tags.0"]) == 0 || len(errs["tags.1"]) == 0 || len(errs["tags.2"]) != 0 {
		t.Fatalf("required on terminal wildcard: %v", errs)
	}
	// Missing parent: nothing to validate (Laravel semantics).
	if _, err := validate.Validate(map[string]any{}, map[string]string{"items.*.name": "required"}); err != nil {
		t.Fatalf("missing parent must pass: %v", err)
	}

	out, err := validate.Validate(data, map[string]string{
		"tags.*":        "required|string",
		"items.*.name":  "required|string",
		"items.*.price": "numeric",
		"prices.a":      "int",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"tags":   []any{"go", "lyn"},
		"items":  []any{map[string]any{"name": "Pen", "price": 2}, map[string]any{"name": "Ink"}},
		"prices": map[string]any{"a": 1},
	}
	if !reflect.DeepEqual(out, want) {
		t.Fatalf("unexpected validated output:\n got %#v\nwant %#v", out, want)
	}

	// A rule on the parent keeps the whole value; caller data is never mutated.
	in := map[string]any{"items": []any{map[string]any{"name": "Pen", "extra": 1}}}
	out, err = validate.Validate(in, map[string]string{"items": "required|array|min:1", "items.*.name": "required"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(out["items"], in["items"]) || len(in["items"].([]any)[0].(map[string]any)) != 2 {
		t.Fatalf("parent rule output/mutation issue: %#v", out)
	}
	if _, err := validate.Validate(map[string]any{"items": "x"}, map[string]string{"items": "array"}); err == nil {
		t.Fatal("array rule must reject scalars")
	}
	// Concrete numeric paths and the confirmed rule inside arrays.
	out, err = validate.Validate(map[string]any{"rows": []any{map[string]any{"pw": "a", "pw_confirmation": "a"}}}, map[string]string{"rows.0.pw": "confirmed", "rows.9.pw": "sometimes|required", "rows.x.pw": "string"})
	if err != nil || out["rows"].([]any)[0].(map[string]any)["pw"] != "a" {
		t.Fatalf("concrete index path failed: %#v %v", out, err)
	}
}

func TestNumericMinMaxAndAllNumericKinds(t *testing.T) {
	rules := map[string]string{"qty": "numeric|max:100"}
	if _, err := validate.Validate(map[string]any{"qty": "150"}, rules); err == nil {
		t.Fatal(`"150" with numeric|max:100 must fail (value, not length)`)
	}
	if _, err := validate.Validate(map[string]any{"qty": "99"}, rules); err != nil {
		t.Fatalf(`"99" must pass: %v`, err)
	}
	if _, err := validate.Validate(map[string]any{"amount": "1000"}, map[string]string{"amount": "required|numeric|min:500"}); err != nil {
		t.Fatalf(`"1000" must pass numeric|min:500: %v`, err)
	}
	for name, v := range map[string]any{
		"uint": uint(5), "uint8": uint8(5), "uint16": uint16(5), "uint32": uint32(5), "uint64": uint64(5),
		"int8": int8(5), "int16": int16(5), "int32": int32(5), "float32": float32(5.5),
		"json": json.Number("5"),
	} {
		if _, err := validate.Validate(map[string]any{"n": v}, map[string]string{"n": "numeric|min:10"}); err == nil {
			t.Errorf("%s: min:10 passed for 5", name)
		}
		if _, err := validate.Validate(map[string]any{"n": v}, map[string]string{"n": "numeric|max:4"}); err == nil {
			t.Errorf("%s: max:4 passed for 5", name)
		}
		if _, err := validate.Validate(map[string]any{"n": v}, map[string]string{"n": "min:1|max:9"}); err != nil {
			t.Errorf("%s: 1..9 failed: %v", name, err)
		}
	}
	for _, bad := range []any{"NaN", "Inf", 1.5, uint64(1 << 63), true} {
		if _, err := validate.Validate(map[string]any{"n": bad}, map[string]string{"n": "int"}); err == nil {
			t.Errorf("int accepted %#v", bad)
		}
	}
	if _, err := validate.Validate(map[string]any{"n": "NaN"}, map[string]string{"n": "numeric"}); err == nil {
		t.Error("numeric accepted NaN")
	}
	for _, ok := range []any{float64(1), float64(0), uint8(1), json.Number("1")} {
		if _, err := validate.Validate(map[string]any{"b": ok}, map[string]string{"b": "boolean|in:0,1"}); err != nil {
			t.Errorf("boolean rejected %#v: %v", ok, err)
		}
	}
	if _, err := validate.Validate(map[string]any{"s": struct{}{}}, map[string]string{"s": "min:1"}); err == nil {
		t.Error("unmeasurable value must fail min")
	}
	if _, err := validate.Validate(map[string]any{"s": []int{1}}, map[string]string{"s": "in:1|regex:1"}); err == nil {
		t.Error("in/regex on a collection must fail")
	}
}

func TestEmptyAndWhitespaceSemantics(t *testing.T) {
	cases := []struct {
		val   any
		rules string
		ok    bool
	}{
		{"   ", "in:admin,user", false},
		{"   ", "required", false},
		{"", "in:admin,user", true},
		{nil, "email", true},
		{[]any{}, "array|min:1", false},
		{map[string]any{}, "required", false},
		{"   ", "string|max:5", true},
	}
	for _, c := range cases {
		_, err := validate.Validate(map[string]any{"f": c.val}, map[string]string{"f": c.rules})
		if (err == nil) != c.ok {
			t.Errorf("%#v with %q: ok=%v err=%v", c.val, c.rules, c.ok, err)
		}
	}
	type Role string
	var empty Role
	if _, err := validate.Validate(map[string]any{"r": empty}, map[string]string{"r": "required"}); err == nil {
		t.Error("named empty string must fail required")
	}
	if _, err := validate.Validate(map[string]any{"r": Role("admin")}, map[string]string{"r": "string|in:admin|alpha_num"}); err != nil {
		t.Errorf("named string type rejected: %v", err)
	}
}

type Address struct {
	City string `json:"city" validate:"required|min:2"`
}

type Base struct {
	ID string `json:"id" validate:"required"`
}

type internalBase struct {
	Tenant string `json:"tenant" validate:"required"`
}

type Line struct {
	Qty int `json:"qty" validate:"required|int|min:1"`
}

type Node struct {
	Name     string `json:"name" validate:"required"`
	Children []Node `json:"children"`
}

type Order struct {
	Base
	internalBase
	Ship     Address            `json:"ship"`
	Bill     *Address           `json:"bill"`
	Items    []Line             `json:"items" validate:"required|array|min:1"`
	ByCode   map[string]Line    `json:"by_code"`
	PtrItems []*Line            `json:"ptr_items"`
	When     time.Time          `json:"when"`
	Meta     map[string]string  `json:"meta"`
	Ignored  string             `json:"ignored" validate:"-"`
	Tree     *Node              `json:"tree"`
	Codes    map[int]Line       `json:"codes"`
	Any      any                `json:"any"`
	Arr      [1]Line            `json:"arr"`
	Status   string             `json:"status" validate:"required,in=new,paid,shipped,max=7"`
	_        struct{ X string } `validate:"required"`
}

func TestStructRecursesIntoEmbeddedNestedAndSlices(t *testing.T) {
	good := Order{
		Base:         Base{ID: "o1"},
		internalBase: internalBase{Tenant: "t1"},
		Ship:         Address{City: "Oslo"},
		Items:        []Line{{Qty: 1}},
		ByCode:       map[string]Line{"a": {Qty: 2}},
		PtrItems:     []*Line{{Qty: 3}, nil},
		When:         time.Now(),
		Tree:         &Node{Name: "root", Children: []Node{{Name: "leaf"}}},
		Codes:        map[int]Line{1: {Qty: 0}},
		Any:          &Line{Qty: 1},
		Arr:          [1]Line{{Qty: 1}},
		Status:       "paid",
	}
	if err := validate.Struct(&good); err != nil {
		t.Fatalf("valid order rejected: %v", err)
	}
	bad := good
	bad.Base.ID = ""
	bad.internalBase.Tenant = ""
	bad.Ship.City = "X"
	bad.Bill = &Address{}
	bad.Items = []Line{{Qty: 1}, {Qty: 0}}
	bad.ByCode = map[string]Line{"z": {Qty: -1}}
	bad.PtrItems = []*Line{{Qty: 0}}
	bad.Tree = &Node{Name: "root", Children: []Node{{Name: ""}}}
	bad.Arr = [1]Line{{Qty: 0}}
	bad.Status = "a,b"
	errs := fieldErrs(t, validate.Struct(bad))
	for _, k := range []string{"id", "tenant", "ship.city", "bill.city", "items.1.qty", "by_code.z.qty", "ptr_items.0.qty", "tree.children.0.name", "arr.0.qty", "status"} {
		if len(errs[k]) == 0 {
			t.Errorf("missing nested error %q in %v", k, errs)
		}
	}
	if len(errs["items.0.qty"]) != 0 {
		t.Errorf("unexpected error on valid element: %v", errs)
	}
	bad2 := good
	bad2.Items = nil
	bad2.Status = "shipped!"
	errs = fieldErrs(t, validate.Struct(bad2))
	if len(errs["items"]) == 0 || len(errs["status"]) == 0 {
		t.Errorf("expected items/status errors, got %v", errs)
	}
	var nilEmbed struct {
		*Base
		Name string `validate:"required"`
	}
	nilEmbed.Name = "x"
	if err := validate.Struct(nilEmbed); err != nil {
		t.Fatalf("nil embedded pointer must be skipped: %v", err)
	}
	type Inner struct {
		Base `json:"base"`
	}
	if errs := fieldErrs(t, validate.Struct(Inner{})); len(errs["base.id"]) == 0 {
		t.Fatalf("named (json-tagged) embedded struct must nest: %v", errs)
	}
}

// Finding 8: comma tag syntax keeps `in=a,b,c` lists intact.
func TestCommaTagInList(t *testing.T) {
	type T struct {
		Plan string `json:"plan" validate:"required,in=free,pro,team,min=3"`
	}
	if err := validate.Struct(T{Plan: "team"}); err != nil {
		t.Fatalf("in=free,pro,team rejected team: %v", err)
	}
	if err := validate.Struct(T{Plan: "gold"}); err == nil {
		t.Fatal("in list accepted gold")
	}
	ve := &validate.ValidationError{Errors: map[string][]string{"b": {"second"}, "a": {"first"}}}
	if ve.Error() != "a: first" {
		t.Fatalf("Error() must be deterministic, got %q", ve.Error())
	}
}

func TestValidateReflectionEdgeCases(t *testing.T) {
	five := 5
	var nilPtr *int
	inner := map[string]any{"x": "1"}
	data := map[string]any{
		"p":    &five,
		"np":   nilPtr,
		"pm":   &inner,
		"meta": map[string]string{"a": "b"},
		"im":   map[int]any{1: "x"},
		"i8":   int8(5),
		"u":    uint(5),
		"jn":   json.Number("5"),
		"jf":   json.Number("5.0"),
		"jbad": json.Number("abc"),
		"f":    false,
		"big":  uint64(1 << 63),
		"ff":   float32(2.5),
	}
	out, err := validate.Validate(data, map[string]string{
		"p":      "int|min:5",
		"np":     "int",
		"pm.x":   "required|in:1",
		"meta.a": "string|in:b",
		"meta.z": "sometimes|required",
		"im.1":   "sometimes|required",
		"i8":     "in:5",
		"u":      "in:5|int",
		"jn":     "int|in:5",
		"f":      "boolean|min:0|max:0|in:false",
		"ff":     "in:2.5",
		"meta":   "sometimes|array",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out["p"] != &five || out["pm"].(map[string]any)["x"] != "1" || out["meta"].(map[string]string)["a"] != "b" {
		t.Fatalf("unexpected output %#v", out)
	}
	_, err = validate.Validate(data, map[string]string{"meta": "boolean", "jf": "int", "jbad": "int", "big": "int", "im.1": "required"})
	errs := fieldErrs(t, err)
	if len(errs["jbad"]) == 0 || len(errs["big"]) == 0 || len(errs["im.1"]) == 0 || len(errs["jf"]) == 0 || len(errs["meta"]) == 0 {
		t.Fatalf("unexpected errors %v", errs)
	}

	type Leaf struct {
		V string `validate:"required"`
	}
	type Mid struct{ Leaf Leaf }
	type Top struct {
		*Base
		M  Mid
		NS []Line
	}
	errs = fieldErrs(t, validate.Struct(Top{Base: &Base{}}))
	if len(errs["id"]) == 0 || len(errs["m.leaf.v"]) == 0 {
		t.Fatalf("expected promoted id and deep m.leaf.v errors: %v", errs)
	}
}
