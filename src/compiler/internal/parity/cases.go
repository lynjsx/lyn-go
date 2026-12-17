package parity

// Case is a fixture and the arguments it is called with: in Go as they are, in the browser as the server
// sends them (encoding/json, then the runtime's JSON parser), as state or props would arrive.
type Case struct {
	Name string
	Fn   any
	Args []any
}

// Cases lists every P function of fixtures.go (the parity test checks that none is missing).
var Cases = []Case{
	{"PKeysSortedStrings", PKeysSortedStrings, nil},
	{"PKeysSortedInts", PKeysSortedInts, nil},
	{"PKeysSortedUnicode", PKeysSortedUnicode, nil},
	{"PKeysAfterInsertDelete", PKeysAfterInsertDelete, nil},
	{"PSortedMapsKeys", PSortedMapsKeys, nil},
	{"PSortedStringKeys", PSortedStringKeys, []any{map[string]int{"b": 1, "10": 2, "2": 3, "a": 4}}},
	{"PSliceSortStrings", PSliceSortStrings, nil},
	{"PStringLess", PStringLess, nil},
	{"PRangeIntKeysSum", PRangeIntKeysSum, nil},
	{"PRangeIntKeysEq", PRangeIntKeysEq, nil},
	{"PRangeIntKeysSprint", PRangeIntKeysSprint, nil},
	{"PRangeIntKeysPlusOne", PRangeIntKeysPlusOne, nil},
	{"PRangeIntKeysFromServer", PRangeIntKeysFromServer, []any{map[int]string{10: "a", 2: "b", -3: "c"}}},
	{"PRangeInt64BigKeys", PRangeInt64BigKeys, []any{map[int64]string{9007199254740993: "a", 2: "b"}}},
	{"PRangeBoolKeys", PRangeBoolKeys, nil},
	{"PRangeFloatKeys", PRangeFloatKeys, nil},
	{"PMapsKeysRange", PMapsKeysRange, nil},
	{"PMapsValuesRange", PMapsValuesRange, nil},
	{"PIntKeyLookup", PIntKeyLookup, nil},
	{"PLiteralIdentKey", PLiteralIdentKey, nil},
	{"PCompoundOnMissingKey", PCompoundOnMissingKey, nil},
	{"PMapKeyEvaluatedOnce", PMapKeyEvaluatedOnce, nil},
	{"PDeleteReAdd", PDeleteReAdd, nil},
	{"PIntLikeStringKeys", PIntLikeStringKeys, nil},
	{"PProtoKeys", PProtoKeys, nil},
	{"PMapsClone", PMapsClone, nil},
	{"PStructEq", PStructEq, nil},
	{"PIntDivMod", PIntDivMod, nil},
	{"PFloatDiv", PFloatDiv, nil},
	{"PFloatStrings", PFloatStrings, nil},
	{"PFloatMarkup", PFloatMarkup, nil},
	{"PNumericConversions", PNumericConversions, nil},
	{"PIntBeyond53", PIntBeyond53, nil},
	{"PFmtFloat", PFmtFloat, nil},
	{"PNamedConstFloat", PNamedConstFloat, nil},
	{"PAnyIntFloatEq", PAnyIntFloatEq, nil},
	{"PStrProbe", PStrProbe, []any{[]string{"abc", "Zoë, naïve café", "  a  b\tc\n", "👩‍👩‍👧 é שלום", "42", "-0", "9007199254740993", "1e400", "0x1F", "true", "<b>&amp;\"'</b>", "ß ǅ ﬁ İ ſ", "\u0000\u0001\u007f", "a,b,,c,", "", "~-_.!*'();:@&=+$,/?#[] %"}}},
	{"PByteSlices", PByteSlices, []any{[]string{"Zoë café", "−4", "😀x", "ascii"}}},
	{"PNumProbe", PNumProbe, []any{[]float64{0.1 + 0.2, 0.125, 2.675, 1.005, -2.5, 2.5, 0.5, -0.5, 1.5, 0, 1e21, 1e-7, 123456789.125, 1.7976931348623157e308, 5e-324, 9007199254740993, 1.0 / 3.0, -1234.5678, 1e20, 100, 0.000123}}},
	{"PNonFinite", PNonFinite, nil},
	{"PBigFloats", PBigFloats, []any{[]float64{9007199254740993, -9007199254740995, 1e20, 123.5}}},
	{"PSizedIntWrap", PSizedIntWrap, []any{-1}},
	{"PIntProbe", PIntProbe, []any{[]int{-7, 7, 0, -1, 255, 9007199254740993, -9223372036854775807, 1 << 62, 300}}},
}
