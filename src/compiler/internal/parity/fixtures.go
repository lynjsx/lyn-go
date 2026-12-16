// Package parity holds the fixtures of the compiler's parity test (src/compiler/parity_test.go): Go functions
// that run here as Go and, compiled by the browser compiler, as JavaScript in Node, with the results compared.
// Each P function is compiled on its own, so it can only use what the browser supports, and it must give the
// same result on every run in Go: a map's range order is random in Go, so fixtures that range over a map
// sort or sum what they see.
package parity

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
)

type Pt struct {
	X int `json:"x"`
	Y int `json:"y"`
}

// --- key order where Go has one: lyn.Keys sorts, slices.Sorted(maps.Keys(m)) too

func PKeysSortedStrings() []string {
	return lyn.Keys(map[string]int{"b": 1, "10": 2, "2": 3, "a": 4, "": 5})
}

func PKeysSortedInts() []int {
	return lyn.Keys(map[int]string{10: "a", 2: "b", -1: "c", 0: "d", 4294967295: "e"})
}

func PKeysSortedUnicode() []string {
	return lyn.Keys(map[string]bool{"�": true, "😀": true, "z": true, "é": true})
}

func PKeysAfterInsertDelete() []int {
	m := map[int]string{3: "c", 1: "a"}
	m[10] = "x"
	m[2] = "y"
	delete(m, 3)
	m[3] = "again"
	return lyn.Keys(m)
}

func PSortedMapsKeys() []int {
	return slices.Sorted(maps.Keys(map[int]bool{30: true, 4: true, 100: false, -7: true}))
}

func PSortedStringKeys(m map[string]int) []string {
	return slices.Sorted(maps.Keys(m))
}

func PSliceSortStrings() []string {
	s := []string{"b", "�", "😀", "B", "10", "9"}
	slices.Sort(s)
	return s
}

func PStringLess() []bool {
	return []bool{"�" < "😀", "a" < "b", "B" < "a", "10" < "9", "ab" <= "ab", "😀" > "z"}
}

// --- map keys of other types than string: JS object keys are strings

func PRangeIntKeysSum() int {
	m := map[int]int{1: 10, 2: 20, 30: 3}
	sum := 0
	for k, v := range m {
		sum += k*100 + v
	}
	return sum
}

func PRangeIntKeysEq() int {
	m := map[int]string{30: "a", 4: "b", 5: "c"}
	n := 0
	for k := range m {
		if k == 30 || k == 5 {
			n++
		}
	}
	return n
}

func PRangeIntKeysSprint() []string {
	m := map[int]int{1: 10, 2: 20}
	out := []string{}
	for k, v := range m {
		out = append(out, fmt.Sprint(k, v))
	}
	slices.Sort(out)
	return out
}

func PRangeIntKeysPlusOne() []int {
	out := []int{}
	for k := range map[int]bool{7: true, 41: true} {
		out = append(out, k+1)
	}
	slices.Sort(out)
	return out
}

func PRangeIntKeysFromServer(m map[int]string) []string {
	out := []string{}
	for k, v := range m {
		out = append(out, strconv.Itoa(k+1)+v)
	}
	slices.Sort(out)
	return out
}

func PRangeInt64BigKeys(m map[int64]string) []string {
	out := []string{}
	for k, v := range m {
		out = append(out, strconv.FormatInt(k+1, 10)+v)
	}
	slices.Sort(out)
	return out
}

func PRangeBoolKeys() string {
	got := ""
	for k, v := range map[bool]string{true: "yes", false: "no"} {
		if k {
			got = v
		}
	}
	return got
}

func PRangeFloatKeys() float64 {
	sum := 0.0
	for k := range map[float64]string{1.5: "a", 2.25: "b"} {
		sum += k
	}
	return sum
}

func PMapsKeysRange() []int {
	out := []int{}
	for k := range maps.Keys(map[int]string{5: "a", 6: "b"}) {
		out = append(out, k*2)
	}
	slices.Sort(out)
	return out
}

func PMapsValuesRange() []string {
	out := []string{}
	for v := range maps.Values(map[int]string{5: "a", 6: "b"}) {
		out = append(out, v)
	}
	slices.Sort(out)
	return out
}

func PIntKeyLookup() []string {
	m := map[int]string{}
	m[7] = "x"
	v, ok := m[7]
	w, ok2 := m[8]
	return []string{v, strconv.FormatBool(ok), w, strconv.FormatBool(ok2), m[7], m[9]}
}

func PLiteralIdentKey() []bool {
	k := "x"
	m := map[string]int{k: 1}
	_, hasX := m["x"]
	_, hasK := m["k"]
	return []bool{hasX, hasK}
}

func PCompoundOnMissingKey() []int {
	m := map[string]int{}
	m["a"] += 5
	m["a"]++
	m["b"]--
	m["c"] *= 3
	m["d"] -= 2
	return []int{m["a"], m["b"], m["c"], m["d"], len(m)}
}

func PDeleteReAdd() []string {
	m := map[int]string{1: "a", 2: "b", 3: "c"}
	delete(m, 2)
	m[2] = "z"
	delete(m, 99)
	out := []string{strconv.Itoa(len(m))}
	for _, k := range lyn.Keys(m) {
		out = append(out, strconv.Itoa(k)+"="+m[k])
	}
	return out
}

func PIntLikeStringKeys() []string {
	m := map[string]string{"b": "1", "10": "2", "2": "3"}
	m["1"] = "4"
	m["010"] = "5"
	out := []string{}
	for _, k := range lyn.Keys(m) {
		out = append(out, k+m[k])
	}
	return out
}

func PProtoKeys() []string {
	m := map[string]int{"__proto__": 1, "constructor": 2}
	m["prototype"] = 3
	_, ok := m["__proto__"]
	return []string{strconv.Itoa(len(m)), strconv.FormatBool(ok), strconv.Itoa(m["constructor"]), strings.Join(lyn.Keys(m), ",")}
}

func PMapsClone() []int {
	m := map[int]int{10: 1, 2: 2}
	c := maps.Clone(m)
	c[3] = 3
	return []int{len(m), len(c), c[10]}
}

// --- equality, comparison, numbers

func PStructEq() []bool {
	a := Pt{X: 1, Y: 2}
	b := Pt{Y: 2, X: 1}
	c := Pt{X: 1}
	return []bool{a == b, a == c, c == Pt{X: 1, Y: 0}}
}

func PIntDivMod() []int {
	a, b := 7, 2
	return []int{a / b, -a / b, a % -3, -a % 3, a / -b}
}

func PFloatDiv() []float64 {
	a := 7.0
	return []float64{a / 2, float64(7) / 2, float64(7 / 2), 1 / 3.0}
}

func PFloatStrings() []string {
	return []string{
		strconv.FormatFloat(0.1+0.2, 'f', -1, 64),
		strconv.FormatFloat(2.0, 'f', -1, 64),
		lyn.Str(1e21),
		lyn.Str(1.5e-7),
		lyn.Str(3.0),
		lyn.Str(-2.5),
	}
}

func PFloatMarkup() []float64 {
	return []float64{1e21, 1.5e-7, 123456789012345680000, 0.000001}
}

func PNumericConversions() []int {
	n, _ := strconv.Atoi("10")
	f, _ := strconv.ParseFloat("2.9", 64)
	return []int{n + 1, int(f), int(-f), int(2.5 * 2), lyn.Int("42")}
}

func PIntBeyond53() []int64 {
	var a int64 = 9007199254740993
	return []int64{a + 1, a - 2, -a}
}

// --- known differences (parityKnown in parity_test.go): JS has one number type

func PFmtFloat() []string {
	big, small := 1000000.0, 0.0000001
	return []string{fmt.Sprint(big), fmt.Sprint(small), fmt.Sprintf("%v", big), fmt.Sprintf("%.1f", big)}
}

func PNamedConstFloat() float64 {
	const k = 0.1
	return k + 0.2
}

func PAnyIntFloatEq() bool {
	var a any = 1
	var b any = 1.0
	return a == b
}

// PMapKeyEvaluatedOnce: m[k] op= v and m[k]++ evaluate the map and the key once
func PMapKeyEvaluatedOnce() []int {
	calls := 0
	next := func() string {
		calls++
		return "k"
	}
	m := map[string]int{"k": 1}
	m[next()] += 5
	m[next()]++
	m[next()] = 9
	return []int{calls, m["k"]}
}
