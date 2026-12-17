// Package parity holds the fixtures of the compiler's parity test (src/compiler/parity_test.go): Go functions
// that run here as Go and, compiled by the browser compiler, as JavaScript in Node, with the results compared.
// Each P function is compiled on its own, so it can only use what the browser supports, and it must give the
// same result on every run in Go: a map's range order is random in Go, so fixtures that range over a map
// sort or sum what they see.
package parity

import (
	"fmt"
	"maps"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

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

// --- probes from the docs-only challenge (feedback/doc-challenge-2026-12-17.md, DC-01/02/04/07/13): many string,
// float and integer operations over edge inputs

func PStrProbe(strs []string) []string {
	res := []string{}
	for _, s := range strs {
		out := []string{}
		out = append(out, "len="+strconv.Itoa(len(s)))
		out = append(out, "runes="+strconv.Itoa(utf8.RuneCountInString(s)))
		out = append(out, "upper="+strings.ToUpper(s))
		out = append(out, "lower="+strings.ToLower(s))
		out = append(out, "fields="+strings.Join(strings.Fields(s), "|"))
		out = append(out, "split="+strconv.Itoa(len(strings.Split(s, ","))))
		out = append(out, "idx="+strconv.Itoa(strings.Index(s, "é"))+","+strconv.Itoa(strings.LastIndex(s, "a")))
		out = append(out, "quote="+strconv.Quote(s))
		offs := []string{}
		for i, r := range s {
			offs = append(offs, strconv.Itoa(i)+":"+strconv.Itoa(int(r)))
		}
		out = append(out, "range="+strings.Join(offs, ","))
		if len(s) > 0 {
			out = append(out, "b0="+strconv.Itoa(int(s[0])))
		}
		if len(s) >= 3 {
			out = append(out, "s13="+strconv.Quote(s[1:3]))
		}
		out = append(out, "trim=["+strings.TrimSpace(s)+"]")
		out = append(out, "fold="+strconv.FormatBool(strings.EqualFold(s, strings.ToUpper(s))))
		out = append(out, "qe="+url.QueryEscape(s))
		out = append(out, "pe="+url.PathEscape(s))
		n, err := strconv.Atoi(s)
		if err != nil {
			out = append(out, "atoi.err="+err.Error())
		} else {
			out = append(out, "atoi="+strconv.Itoa(n))
		}
		f, ferr := strconv.ParseFloat(s, 64)
		if ferr != nil {
			out = append(out, "pf.err="+ferr.Error())
		} else {
			out = append(out, "pf="+strconv.FormatFloat(f, 'g', -1, 64))
		}
		i64, ierr := strconv.ParseInt(s, 10, 64)
		if ierr != nil {
			out = append(out, "pi.err="+ierr.Error())
		} else {
			out = append(out, "pi="+strconv.FormatInt(i64+1, 10))
		}
		b, berr := strconv.ParseBool(s)
		if berr == nil {
			out = append(out, "pb="+strconv.FormatBool(b))
		}
		words := strings.Fields(s)
		slices.Sort(words)
		out = append(out, "sorted="+strings.Join(words, "|"))
		out = append(out, "sprintf="+fmt.Sprintf("%q|%v|%-6s|%6s|%x", s, s, s, s, s))
		out = append(out, "replace="+strings.ReplaceAll(s, "a", "<A>"))
		out = append(out, "lt="+strconv.FormatBool(s < "é"))
		res = append(res, strings.Join(out, " ¦ "))
	}
	return res
}

// PByteSlices rebuilds strings from one-byte slices, as a parser written with s[i:i+1] does (DC-01)
func PByteSlices(strs []string) []string {
	res := []string{}
	for _, s := range strs {
		rebuilt := ""
		for i := 0; i < len(s); i++ {
			rebuilt += s[i : i+1]
		}
		half := ""
		if len(s) > 2 {
			half = s[:len(s)/2] + "|" + s[len(s)/2:]
		}
		res = append(res, rebuilt, strconv.Itoa(len(rebuilt)), half, strconv.Quote(s[:len(s)/2]))
	}
	return res
}

func PNumProbe(nums []float64) []string {
	res := []string{}
	for _, x := range nums {
		out := []string{}
		out = append(out, "f2="+fmt.Sprintf("%.2f", x))
		out = append(out, "f0="+fmt.Sprintf("%.0f", x))
		out = append(out, "f3w="+fmt.Sprintf("%9.3f|%-9.1f|%+.1f|%09.2f", x, x, x, x))
		out = append(out, "e="+fmt.Sprintf("%e", x))
		out = append(out, "e2="+fmt.Sprintf("%.2e|%E", x, x))
		out = append(out, "g="+fmt.Sprintf("%g", x))
		out = append(out, "g3="+fmt.Sprintf("%.3g|%G", x, x))
		out = append(out, "ff="+strconv.FormatFloat(x, 'f', -1, 64))
		out = append(out, "f1="+strconv.FormatFloat(x, 'f', 1, 64))
		out = append(out, "fe="+strconv.FormatFloat(x, 'e', 3, 64))
		out = append(out, "fe1="+strconv.FormatFloat(x, 'e', -1, 64))
		out = append(out, "fg="+strconv.FormatFloat(x, 'g', -1, 64))
		out = append(out, "fg4="+strconv.FormatFloat(x, 'g', 4, 64))
		out = append(out, "round="+strconv.FormatFloat(math.Round(x), 'f', -1, 64))
		out = append(out, "floor="+strconv.FormatFloat(math.Floor(x), 'f', -1, 64))
		out = append(out, "trunc="+strconv.FormatFloat(math.Trunc(x), 'f', -1, 64))
		out = append(out, "fmtnum="+lyn.FormatNumber(x, 2))
		out = append(out, "fmtnum0="+lyn.FormatNumber(x, 0))
		res = append(res, strings.Join(out, " ¦ "))
	}
	return res
}

// PNonFinite: NaN and ±Inf can't travel as JSON, so the fixture makes them
func PNonFinite() []string {
	out := []string{}
	for _, x := range []float64{math.Inf(1), math.Inf(-1), math.NaN()} {
		out = append(out, fmt.Sprintf("%.2f|%e|%g|%v", x, x, x, x), strconv.FormatFloat(x, 'f', 2, 64), strconv.FormatFloat(x, 'g', -1, 64), lyn.FormatNumber(x, 2))
	}
	return out
}

func PIntProbe(ints []int) []string {
	res := []string{}
	for _, n := range ints {
		out := []string{}
		out = append(out, "div3="+strconv.Itoa(n/3))
		out = append(out, "mod3="+strconv.Itoa(n%3))
		out = append(out, "shl="+strconv.Itoa(n<<3))
		out = append(out, "shr="+strconv.Itoa(n>>1))
		out = append(out, "xor="+strconv.Itoa(n^0xff))
		out = append(out, "andnot="+strconv.Itoa(n&^0xf))
		var i8 int8 = int8(n)
		out = append(out, "i8="+strconv.Itoa(int(i8)))
		u32 := uint32(n)
		out = append(out, "u32="+strconv.FormatInt(int64(u32), 10))
		out = append(out, "u8="+strconv.Itoa(int(uint8(n)))+","+strconv.Itoa(int(int16(n))))
		big := int64(n) * 1000003
		out = append(out, "big="+strconv.FormatInt(big*big, 10))
		out = append(out, "hex="+fmt.Sprintf("%x|%X|%o|%b|%08d|%+d|%d|%v", n, n, n, n, n, n, n, n))
		out = append(out, "itoa="+strconv.FormatInt(int64(n), 36)+","+strconv.Itoa(n))
		s := strconv.Itoa(n)
		a, aerr := strconv.Atoi(s)
		p, perr := strconv.ParseInt(s, 10, 64)
		out = append(out, fmt.Sprint("atoi=", a, aerr == nil, " pi=", p, perr == nil))
		res = append(res, strings.Join(out, " ¦ "))
	}
	return res
}

// PBigFloats: a whole float64 beyond 2^53 from the server stays a number in the browser (DC-03)
func PBigFloats(xs []float64) []string {
	out := []string{}
	for _, x := range xs {
		y := x + 0
		z := x*2 + 1
		out = append(out, strconv.FormatFloat(y, 'f', -1, 64), strconv.FormatFloat(z, 'e', -1, 64), strconv.FormatBool(x > 1e15), fmt.Sprintf("%.2f", x))
	}
	return out
}

// PSizedIntWrap: arithmetic and conversions on sized integer types wrap as in Go (DC-07)
func PSizedIntWrap(n int) []int {
	var a int8 = 127
	a++
	var b uint8 = 200
	b += 100
	var c int32 = 2147483647
	c = c * 2
	var d uint16 = 0
	d--
	u := uint32(n)
	return []int{int(a), int(b), int(c), int(d), int(int8(n)), int(u), int(uint8(n + 1)), int(int16(n * 40000))}
}
