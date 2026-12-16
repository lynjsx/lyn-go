package compiler

// JsxAttrKind distinguishes static string, shorthand boolean, and dynamic expression JSX attributes.
type JsxAttrKind int

const (
	JsxAttrString JsxAttrKind = iota
	JsxAttrBool
	JsxAttrExpr
)

// JsxAttributeNode represents one attribute on a JSX element (e.g. `class="x"`, `disabled`, `value={q}`).
type JsxAttributeNode struct {
	Name       string
	Kind       JsxAttrKind
	Value      string // decoded string for String, raw expression source for Expr
	Offset     int    // byte offset of attribute name in original .lyn file
	ExprOffset int    // byte offset of expression content inside {...}
	NestedJSX  map[int]*JsxElementNode
}

// JsxChildKind distinguishes text, element, and expression children inside a JSX element.
type JsxChildKind int

const (
	JsxChildText JsxChildKind = iota
	JsxChildElement
	JsxChildExpr
)

// JsxChildNode represents one child of a JSX element.
type JsxChildNode struct {
	Kind      JsxChildKind
	Text      string
	Element   *JsxElementNode
	Expr      string // expression with nested JSX replaced by __lyn_jsx(id)
	Offset    int
	NestedJSX map[int]*JsxElementNode
}

// JsxElementNode represents a JSX element or fragment (`<>...</>`).
type JsxElementNode struct {
	ID          int
	Tag         string // "" for fragment, "div" for HTML, "ProductCard" or "ui.Card" for Component
	IsFragment  bool
	IsComponent bool
	Attrs       []*JsxAttributeNode
	Children    []*JsxChildNode
	StartOffset int
	EndOffset   int
}

// OffsetSegment records a single text substitution made during JSX extraction so
// offsets in GoSource map accurately back to byte offsets in Original.
type OffsetSegment struct {
	GoStart   int
	GoEnd     int
	OrigStart int
	OrigEnd   int
}

// ExtractedSource holds Go source with top-level JSX replaced by `__lyn_jsx(id)` placeholders
// plus the map of all parsed JSX trees by ID.
type ExtractedSource struct {
	Original string
	GoSource string
	Trees    map[int]*JsxElementNode
	Spans    map[int][2]int // id -> [origStart, origEnd]
	Segments []OffsetSegment
}

// MapOffset maps a byte offset in GoSource back to the corresponding byte offset in Original.
func (e *ExtractedSource) MapOffset(goOff int) int {
	if e == nil {
		return goOff
	}
	delta := 0
	for _, seg := range e.Segments {
		if goOff < seg.GoStart {
			break
		}
		if goOff >= seg.GoStart && goOff <= seg.GoEnd {
			return seg.OrigStart
		}
		delta += (seg.OrigEnd - seg.OrigStart) - (seg.GoEnd - seg.GoStart)
	}
	orig := goOff + delta
	if orig < 0 {
		return 0
	}
	if orig > len(e.Original) {
		return len(e.Original)
	}
	return orig
}
