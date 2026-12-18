package validate

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/mail"
	"net/url"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
)

// ValidationError is returned when validation fails. It unwraps to an HTTP 422 *lyn.RpcError
// containing `data: {"errors": map[string][]string}`.
type ValidationError struct {
	Errors map[string][]string
	rpc    *lyn.RpcError
}

func (e *ValidationError) Error() string {
	fields := make([]string, 0, len(e.Errors))
	for field := range e.Errors {
		fields = append(fields, field)
	}
	sort.Strings(fields)
	for _, field := range fields {
		if msgs := e.Errors[field]; len(msgs) > 0 {
			return fmt.Sprintf("%s: %s", field, msgs[0])
		}
	}
	return "Validation failed"
}

// Unwrap allows errors.As(err, &rpcErr) in lyn RPC and JSON endpoints to emit HTTP 422 with field errors.
func (e *ValidationError) Unwrap() error {
	if e.rpc == nil {
		e.rpc = lyn.NewRpcError(e.Error(), http.StatusUnprocessableEntity, map[string]any{
			"errors": e.Errors,
		})
	}
	return e.rpc
}

// ErrInvalidRule is wrapped by every *RuleError.
var ErrInvalidRule = errors.New("validate: invalid rule")

// RuleError reports a broken rule definition (unknown rule name such as a "requried" typo, or an
// invalid parameter such as "min:abc" or an uncompilable regex). Validate and Struct return it
// INSTEAD of validating, so a mistake in the rules can never silently disable validation. It is
// not a *lyn.RpcError: RPC and endpoint handlers report it as an HTTP 500 server error.
type RuleError struct {
	Field  string
	Rule   string
	Reason string
}

func (e *RuleError) Error() string {
	return fmt.Sprintf("validate: invalid rule %q on field %q: %s", e.Rule, e.Field, e.Reason)
}

// Unwrap returns ErrInvalidRule.
func (e *RuleError) Unwrap() error { return ErrInvalidRule }

var (
	reAlphaNum = regexp.MustCompile(`^[A-Za-z0-9]+$`)
	reUUID     = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// knownRules lists every supported rule; the value says whether it takes a parameter.
var knownRules = map[string]bool{
	"required": false, "nullable": false, "sometimes": false,
	"string": false, "int": false, "integer": false, "numeric": false, "bool": false, "boolean": false,
	"array": false, "email": false, "url": false, "alpha_num": false, "uuid": false, "confirmed": false,
	"date": false,
	"min":  true, "max": true, "in": true, "regex": true,
}

type rule struct {
	name  string
	raw   string
	num   float64
	list  []string
	re    *regexp.Regexp
	param string
}

type ruleSet struct {
	required, nullable, sometimes, numeric bool
	rules                                  []rule
}

func parseRules(field, ruleStr string) (*ruleSet, error) {
	rs := &ruleSet{}
	for _, raw := range strings.Split(ruleStr, "|") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		name, param, hasParam := strings.Cut(raw, ":")
		name = strings.TrimSpace(name)
		takesParam, known := knownRules[name]
		if !known {
			return nil, &RuleError{Field: field, Rule: raw, Reason: "unknown rule"}
		}
		if hasParam != takesParam {
			if takesParam {
				return nil, &RuleError{Field: field, Rule: raw, Reason: "missing parameter"}
			}
			return nil, &RuleError{Field: field, Rule: raw, Reason: "rule takes no parameter"}
		}
		r := rule{name: name, raw: raw, param: param}
		switch name {
		case "required":
			rs.required = true
			continue
		case "nullable":
			rs.nullable = true
			continue
		case "sometimes":
			rs.sometimes = true
			continue
		case "int", "integer", "numeric":
			rs.numeric = true
		case "min", "max":
			n, err := strconv.ParseFloat(strings.TrimSpace(param), 64)
			if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
				return nil, &RuleError{Field: field, Rule: raw, Reason: "parameter must be a number"}
			}
			r.num = n
		case "in":
			if param == "" {
				return nil, &RuleError{Field: field, Rule: raw, Reason: "empty value list"}
			}
			r.list = strings.Split(param, ",")
		case "regex":
			re, err := regexp.Compile(param)
			if err != nil {
				return nil, &RuleError{Field: field, Rule: raw, Reason: err.Error()}
			}
			r.re = re
		}
		rs.rules = append(rs.rules, r)
	}
	return rs, nil
}

// Validate validates data against pipe-separated rule strings (e.g. "required|email|max:120")
// and returns ONLY the validated keys (preventing mass assignment), or *ValidationError (HTTP 422).
//
// Semantics (close to Laravel): absent, nil and "" values skip every rule unless `required`;
// any other value (including whitespace-only strings and empty arrays) is checked by every rule.
// `required` rejects absent, nil, whitespace-only strings and empty arrays/maps. min/max measure
// numbers when a numeric/int rule is present, string length in runes, or collection length.
// Paths use dots ("user.email", "items.0.qty"); "*" matches every element of an array or map
// ("items.*.qty"); a "*" applied to a present non-collection value is an error, a missing
// parent simply has no elements. Unknown rules or bad parameters return a *RuleError.
func Validate(data map[string]any, rules map[string]string) (map[string]any, error) {
	parsed := make(map[string]*ruleSet, len(rules))
	fields := make([]string, 0, len(rules))
	for field, ruleStr := range rules {
		rs, err := parseRules(field, ruleStr)
		if err != nil {
			return nil, err
		}
		parsed[field] = rs
		fields = append(fields, field)
	}
	// Deepest paths first: a shallower rule on the same subtree then replaces the partial output
	// with the whole (validated) value, and partial output never aliases caller data.
	sort.Slice(fields, func(i, j int) bool {
		di, dj := strings.Count(fields[i], "."), strings.Count(fields[j], ".")
		if di != dj {
			return di > dj
		}
		return fields[i] < fields[j]
	})

	errs := make(map[string][]string)
	addErr := func(field, msg string) {
		errs[field] = append(errs[field], msg)
	}
	var validated any = map[string]any{}

	for _, field := range fields {
		rs := parsed[field]
		parts := strings.Split(field, ".")
		for _, m := range expand(data, parts, addErr) {
			if validateField(data, m.path, m.val, m.present, rs, addErr) && m.present {
				validated = assign(validated, data, strings.Split(m.path, "."), m.val)
			}
		}
	}

	if len(errs) > 0 {
		return nil, &ValidationError{Errors: errs}
	}
	return validated.(map[string]any), nil
}

type match struct {
	path    string
	val     any
	present bool
}

// expand resolves a (possibly wildcard) path against data into concrete matches.
func expand(data map[string]any, parts []string, addErr func(string, string)) []match {
	var out []match
	var walk func(cur any, present bool, idx int, prefix []string)
	walk = func(cur any, present bool, idx int, prefix []string) {
		if idx == len(parts) {
			out = append(out, match{path: strings.Join(prefix, "."), val: cur, present: present})
			return
		}
		seg := parts[idx]
		if seg != "*" {
			child, ok := lookup(cur, seg)
			walk(child, present && ok, idx+1, append(prefix[:len(prefix):len(prefix)], seg))
			return
		}
		if !present || cur == nil {
			return // no collection, no elements to validate
		}
		rv := reflect.ValueOf(cur)
		switch rv.Kind() {
		case reflect.Slice, reflect.Array:
			for i := 0; i < rv.Len(); i++ {
				walk(rv.Index(i).Interface(), true, idx+1, append(prefix[:len(prefix):len(prefix)], strconv.Itoa(i)))
			}
		case reflect.Map:
			if rv.Type().Key().Kind() != reflect.String {
				addErr(strings.Join(prefix, "."), fmt.Sprintf("The %s field must be an array.", strings.Join(prefix, ".")))
				return
			}
			keys := make([]string, 0, rv.Len())
			for _, k := range rv.MapKeys() {
				keys = append(keys, k.String())
			}
			sort.Strings(keys)
			for _, k := range keys {
				walk(rv.MapIndex(reflect.ValueOf(k).Convert(rv.Type().Key())).Interface(), true, idx+1, append(prefix[:len(prefix):len(prefix)], k))
			}
		default:
			name := strings.Join(prefix, ".")
			addErr(name, fmt.Sprintf("The %s field must be an array.", name))
		}
	}
	walk(data, true, 0, nil)
	return out
}

// lookup returns cur[seg] for string-keyed maps and cur[index] for slices/arrays.
func lookup(cur any, seg string) (any, bool) {
	if m, ok := cur.(map[string]any); ok {
		v, exists := m[seg]
		return v, exists
	}
	rv := reflect.ValueOf(deref(cur))
	switch rv.Kind() {
	case reflect.Map:
		if rv.Type().Key().Kind() != reflect.String {
			return nil, false
		}
		v := rv.MapIndex(reflect.ValueOf(seg).Convert(rv.Type().Key()))
		if !v.IsValid() {
			return nil, false
		}
		return v.Interface(), true
	case reflect.Slice, reflect.Array:
		i, err := strconv.Atoi(seg)
		if err != nil || i < 0 || i >= rv.Len() || strconv.Itoa(i) != seg {
			return nil, false
		}
		return rv.Index(i).Interface(), true
	}
	return nil, false
}

// getPath resolves a concrete dotted path (map keys and numeric slice indexes).
func getPath(data map[string]any, path string) (any, bool) {
	var cur any = data
	for _, p := range strings.Split(path, ".") {
		v, ok := lookup(cur, p)
		if !ok {
			return nil, false
		}
		cur = v
	}
	return cur, true
}

// assign writes val at parts into dst, mirroring src's container types (slices stay slices).
func assign(dst, src any, parts []string, val any) any {
	if len(parts) == 0 {
		return val
	}
	seg := parts[0]
	child, _ := lookup(src, seg)
	rv := reflect.ValueOf(deref(src))
	if rv.Kind() == reflect.Slice || rv.Kind() == reflect.Array {
		out, ok := dst.([]any)
		if !ok || len(out) != rv.Len() {
			out = make([]any, rv.Len())
		}
		i, _ := strconv.Atoi(seg)
		out[i] = assign(out[i], child, parts[1:], val)
		return out
	}
	out, ok := dst.(map[string]any)
	if !ok {
		out = make(map[string]any)
	}
	out[seg] = assign(out[seg], child, parts[1:], val)
	return out
}

// deref follows pointers (nil pointer -> nil).
func deref(v any) any {
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Pointer {
		return v
	}
	for rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}
	return rv.Interface()
}

func validateField(data map[string]any, field string, val any, present bool, rs *ruleSet, addErr func(string, string)) bool {
	if rs.sometimes && !present {
		return true
	}
	val = deref(val)
	if str, isStr := asString(val); !present || val == nil || (isStr && str == "") {
		if rs.required {
			addErr(field, fmt.Sprintf("The %s field is required.", field))
			return false
		}
		return true
	}
	if rs.required && isBlank(val) {
		addErr(field, fmt.Sprintf("The %s field is required.", field))
		return false
	}

	fieldOK := true
	fail := func(msg string) {
		addErr(field, msg)
		fieldOK = false
	}
	for _, r := range rs.rules {
		switch r.name {
		case "string":
			if _, ok := asString(val); !ok {
				fail(fmt.Sprintf("The %s field must be a string.", field))
			}
		case "int", "integer":
			if _, ok := toInt(val); !ok {
				fail(fmt.Sprintf("The %s field must be an integer.", field))
			}
		case "numeric":
			if _, ok := toFloat(val); !ok {
				fail(fmt.Sprintf("The %s field must be numeric.", field))
			}
		case "bool", "boolean":
			if !isBool(val) {
				fail(fmt.Sprintf("The %s field must be a boolean.", field))
			}
		case "array":
			if k := reflect.ValueOf(val).Kind(); k != reflect.Slice && k != reflect.Array && k != reflect.Map {
				fail(fmt.Sprintf("The %s field must be an array.", field))
			}
		case "email":
			s, ok := asString(val)
			if ok {
				addr, err := mail.ParseAddress(s)
				ok = err == nil && addr.Address == s && strings.Contains(s, "@")
			}
			if !ok {
				fail(fmt.Sprintf("The %s field must be a valid email address.", field))
			}
		case "url":
			s, ok := asString(val)
			if ok {
				u, err := url.Parse(s)
				ok = err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
			}
			if !ok {
				fail(fmt.Sprintf("The %s field must be a valid URL.", field))
			}
		case "alpha_num":
			if s, ok := asString(val); !ok || !reAlphaNum.MatchString(s) {
				fail(fmt.Sprintf("The %s field must only contain letters and numbers.", field))
			}
		case "uuid":
			if s, ok := asString(val); !ok || !reUUID.MatchString(s) {
				fail(fmt.Sprintf("The %s field must be a valid UUID.", field))
			}
		case "date":
			if s, ok := asString(val); !ok || !isDate(s) {
				fail(fmt.Sprintf("The %s field must be a valid date.", field))
			}
		case "min":
			if n, ok := measure(val, rs.numeric); !ok || n < r.num {
				fail(fmt.Sprintf("The %s field must be at least %s.", field, r.param))
			}
		case "max":
			if n, ok := measure(val, rs.numeric); !ok || n > r.num {
				fail(fmt.Sprintf("The %s field must not exceed %s.", field, r.param))
			}
		case "in":
			s, ok := scalarString(val)
			found := false
			for _, a := range r.list {
				if ok && s == a {
					found = true
					break
				}
			}
			if !found {
				fail(fmt.Sprintf("The selected %s is invalid.", field))
			}
		case "regex":
			if s, ok := scalarString(val); !ok || !r.re.MatchString(s) {
				fail(fmt.Sprintf("The %s field format is invalid.", field))
			}
		case "confirmed":
			conf, ok := getPath(data, field+"_confirmation")
			a, okA := scalarString(val)
			b, okB := scalarString(deref(conf))
			if !ok || !okA || !okB || a != b {
				fail(fmt.Sprintf("The %s confirmation does not match.", field))
			}
		}
	}
	return fieldOK
}

// isDate accepts what date and datetime-local inputs send, and RFC 3339.
func isDate(s string) bool {
	for _, layout := range []string{time.DateOnly, "2006-01-02T15:04", "2006-01-02T15:04:05", time.DateTime, time.RFC3339} {
		if _, err := time.Parse(layout, s); err == nil {
			return true
		}
	}
	return false
}

// isBlank reports whitespace-only strings and empty collections (which fail `required`).
func isBlank(v any) bool {
	if s, ok := asString(v); ok {
		return strings.TrimSpace(s) == ""
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Map, reflect.Array:
		return rv.Len() == 0
	}
	return false
}

func asString(v any) (string, bool) {
	if s, ok := v.(string); ok {
		return s, true
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.String {
		return rv.String(), true
	}
	return "", false
}

// scalarString renders strings, numbers and booleans for in/regex/confirmed comparisons.
func scalarString(v any) (string, bool) {
	if s, ok := asString(v); ok {
		return s, true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Bool:
		return strconv.FormatBool(rv.Bool()), true
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(rv.Int(), 10), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return strconv.FormatUint(rv.Uint(), 10), true
	case reflect.Float32, reflect.Float64:
		return strconv.FormatFloat(rv.Float(), 'f', -1, 64), true
	}
	return "", false
}

func toInt(v any) (int64, bool) {
	if n, ok := v.(json.Number); ok {
		i, err := n.Int64()
		if err == nil {
			return i, true
		}
		v = n.String()
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return rv.Int(), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		u := rv.Uint()
		if u > math.MaxInt64 {
			return 0, false
		}
		return int64(u), true
	case reflect.Float32, reflect.Float64:
		f := rv.Float()
		if f != math.Trunc(f) || math.IsInf(f, 0) || f < math.MinInt64 || f >= math.MaxInt64 {
			return 0, false
		}
		return int64(f), true
	case reflect.String:
		n, err := strconv.ParseInt(rv.String(), 10, 64)
		return n, err == nil
	}
	return 0, false
}

func toFloat(v any) (float64, bool) {
	if n, ok := v.(json.Number); ok {
		v = n.String()
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return float64(rv.Int()), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return float64(rv.Uint()), true
	case reflect.Float32, reflect.Float64:
		f := rv.Float()
		return f, !math.IsNaN(f) && !math.IsInf(f, 0)
	case reflect.String:
		f, err := strconv.ParseFloat(rv.String(), 64)
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	}
	return 0, false
}

func isBool(v any) bool {
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Bool:
		return true
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64:
		f, _ := toFloat(v)
		return f == 0 || f == 1
	case reflect.String:
		s := rv.String()
		return s == "true" || s == "false" || s == "0" || s == "1"
	}
	return false
}

// measure returns the size compared by min/max: the numeric value when the field has a
// numeric/int rule (or is a number), the rune length of strings, or the length of collections.
func measure(v any, numeric bool) (float64, bool) {
	if numeric {
		if f, ok := toFloat(v); ok {
			return f, true
		}
	}
	if s, ok := asString(v); ok {
		return float64(len([]rune(s))), true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Map, reflect.Array:
		return float64(rv.Len()), true
	case reflect.Bool:
		if rv.Bool() {
			return 1, true
		}
		return 0, true
	}
	return toFloat(v)
}
