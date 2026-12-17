package jsonx

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"net/netip"
	"strings"
	"testing"
	"time"
)

type inner struct {
	A int    `json:"a"`
	B string `json:"b,omitempty"`
}

type Embedded struct {
	E1 int
	E2 string `json:"e2"`
}

type withEmbed struct {
	Embedded
	*inner `json:"in,omitempty"`
	X      float64            `json:"x"`
	Y      *int               `json:"y"`
	Z      []byte             `json:"z"`
	M      map[int]string     `json:"m"`
	S      []any              `json:"s,omitempty"`
	Q      int                `json:"q,string"`
	QS     string             `json:"qs,string"`
	Skip   int                `json:"-"`
	Dash   int                `json:"-,"`
	T      time.Time          `json:"t"`
	TZ     time.Time          `json:"tz,omitzero"`
	Addr   netip.Addr         `json:"addr"`
	Raw    json.RawMessage    `json:"raw"`
	Num    json.Number        `json:"num"`
	Keys   map[netip.Addr]int `json:"keys"`
	hidden int
}

type marsh struct{ v string }

func (m marsh) MarshalJSON() ([]byte, error) { return []byte(`{ "v" : "` + m.v + `<" }`), nil }

type ptrMarsh struct{ n int }

func (p *ptrMarsh) MarshalJSON() ([]byte, error) { return []byte(`"ptr"`), nil }

type conflict struct {
	A1 `json:""`
	A2
}
type A1 struct{ Name string }
type A2 struct{ Name string }

// Marshal writes what encoding/json writes, wherever no float is non-finite or a whole number beyond 2^53
func TestMarshalMatchesEncodingJSON(t *testing.T) {
	n := 7
	values := []any{
		nil, true, 0, -1, int64(math.MaxInt64), uint64(math.MaxUint64), 1.5, -0.0, 1e21, 1e-7, 123456789.125,
		float32(3.14), float32(1e-7), 9007199254740991.0, 0.1 + 0.2, 1e15 + 0.5,
		"plain", "<b>&amp;</b>", "ctl\x00\x01\b\f\n\r\t\x7f", "bad\xff\xfeutf8", "line\u2028sep\u2029", "é😀",
		[]int{1, 2, 3}, []string(nil), []byte("hello"), [2]bool{true, false}, map[string]int{"b": 1, "10": 2, "2": 3},
		map[int]string{10: "a", -2: "b"}, map[uint8]bool{3: true}, map[string]any{"x": []any{1, "y", nil, map[string]any{}}},
		withEmbed{Embedded: Embedded{1, "e"}, inner: &inner{A: 2}, X: 2.5, Y: &n, Z: []byte{0, 255}, M: map[int]string{2: "b", 1: "a"},
			Q: 42, QS: "q<s", T: time.Date(2026, 12, 17, 1, 2, 3, 4, time.UTC), Addr: netip.MustParseAddr("10.0.0.1"),
			Raw: json.RawMessage(`{"z" : [1, 2] }`), Num: "12.50", Keys: map[netip.Addr]int{netip.MustParseAddr("::1"): 1}},
		&withEmbed{}, marsh{"m"}, &ptrMarsh{}, []ptrMarsh{{1}}, conflict{A1{"a"}, A2{"b"}},
		struct {
			P *ptrMarsh `json:"p"`
			V ptrMarsh  `json:"v"`
		}{},
		errors.New("errors are structs without exported fields"),
	}
	for _, v := range values {
		want, werr := json.Marshal(v)
		// Go 1.25 and older write a replaced invalid byte as \ufffd, later ones as the character; both read back the same
		want = bytes.ReplaceAll(want, []byte(`\ufffd`), []byte("\uFFFD"))
		got, gerr := Marshal(v)
		if (werr != nil) != (gerr != nil) || !bytes.Equal(got, want) {
			t.Errorf("%#v:\n  encoding/json: %s (%v)\n  jsonx:         %s (%v)", v, want, werr, got, gerr)
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(v)
		got2, _ := MarshalNoEscape(v)
		if werr == nil && string(got2) != strings.ReplaceAll(strings.TrimSuffix(buf.String(), "\n"), `\ufffd`, "\uFFFD") {
			t.Errorf("%#v without HTML escaping:\n  encoding/json: %s\n  jsonx:         %s", v, buf.String(), got2)
		}
	}
	// a pointer reached through a pointer is addressable: the pointer-receiver MarshalJSON runs
	got, _ := Marshal(&struct{ V ptrMarsh }{})
	want, _ := json.Marshal(&struct{ V ptrMarsh }{})
	if !bytes.Equal(got, want) {
		t.Errorf("addressable pointer-receiver marshaler: %s, want %s", got, want)
	}
}

// DC-03, DC-10, DC-11 (feedback/doc-challenge-2026-12-17.md): NaN and ±Inf are null, as in JSON.stringify, and
// a whole float beyond 2^53 keeps an exponent, so that the browser doesn't take it for an int64 ID
func TestMarshalNumbersForTheBrowser(t *testing.T) {
	cases := []struct {
		v    any
		want string
	}{
		{math.NaN(), `null`},
		{math.Inf(1), `null`},
		{[]float64{1, math.Inf(-1), 2.5}, `[1,null,2.5]`},
		{map[string]any{"ratio": math.Inf(1), "n": 0}, `{"n":0,"ratio":null}`},
		{9007199254740993.0, `9.007199254740992e+15`},
		{-9007199254740992.0, `-9.007199254740992e+15`},
		{1e20, `1e+20`},
		{9007199254740991.0, `9007199254740991`},
		{9007199254740992.5, `9.007199254740992e+15`}, // (the nearest float64 is whole)
		{float32(1 << 60), `1.1529215e+18`},
		{int64(9007199254740993), `9007199254740993`},
		{uint64(1 << 63), `9223372036854775808`},
		{struct {
			F float64 `json:"f,string"`
		}{math.NaN()}, `{"f":"null"}`},
	}
	for _, c := range cases {
		got, err := Marshal(c.v)
		if err != nil || string(got) != c.want {
			t.Errorf("Marshal(%#v) = %s, %v; want %s", c.v, got, err, c.want)
		}
		var back any
		if err := json.Unmarshal(got, &back); err != nil {
			t.Errorf("Marshal(%#v) wrote invalid JSON %s: %v", c.v, got, err)
		}
	}
}

func TestMarshalErrors(t *testing.T) {
	if _, err := Marshal(make(chan int)); err == nil {
		t.Error("a channel must fail, as with encoding/json")
	}
	if _, err := Marshal(map[[2]int]int{{1, 2}: 3}); err == nil {
		t.Error("an array map key must fail")
	}
	type node struct{ Next *node }
	cyc := &node{}
	cyc.Next = cyc
	if _, err := Marshal(cyc); err == nil {
		t.Error("a cycle must fail, not exhaust the stack")
	}
}
