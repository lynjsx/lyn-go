package validate

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"

	"github.com/lyn-framework/lyn-go/lyn"
)

// maxStructDepth bounds recursion through nested structs (guards against pointer cycles).
const maxStructDepth = 32

// Struct validates a Go struct (or pointer to struct) using `validate:"required|email|max:120"`
// (or comma-separated `validate:"required,email,max=120"`) tags on exported fields.
//
// Field names in ValidationError use the `json` tag name when present (falling back to the
// lowercased field name). Embedded structs are promoted (their fields validate at the parent
// level); nested structs, pointers to structs and slices/arrays/maps of structs are validated
// recursively with errors keyed "address.city" or "items.0.qty". A nil nested pointer skips its
// fields' rules (put `required` on the pointer field itself to demand it). An unknown rule or an
// invalid parameter returns a *RuleError.
func Struct(v any) error {
	rv := reflect.ValueOf(v)
	if !rv.IsValid() {
		return &ValidationError{Errors: map[string][]string{"_": {"value is nil"}}}
	}
	for rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return &ValidationError{Errors: map[string][]string{"_": {"pointer is nil"}}}
		}
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct {
		return &ValidationError{Errors: map[string][]string{"_": {"expected a struct"}}}
	}

	rules := make(map[string]string)
	data := structToMap(rv, "", rules, 0)
	if len(rules) == 0 {
		return nil
	}
	_, err := Validate(data, rules)
	return err
}

func joinPath(prefix, name string) string {
	if prefix == "" {
		return name
	}
	return prefix + "." + name
}

// structToMap converts a struct value into map[string]any (keyed by display names), recording
// tag rules under their full dotted paths.
func structToMap(rv reflect.Value, prefix string, rules map[string]string, depth int) map[string]any {
	out := make(map[string]any, rv.NumField())
	fillStruct(out, rv, prefix, rules, depth)
	return out
}

func fillStruct(out map[string]any, rv reflect.Value, prefix string, rules map[string]string, depth int) {
	rt := rv.Type()
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		fv := rv.Field(i)
		if f.Anonymous && !hasJSONName(f) {
			et := f.Type
			if et.Kind() == reflect.Pointer {
				et = et.Elem()
			}
			if et.Kind() == reflect.Struct {
				// Promote embedded struct fields (encoding/json semantics), exported or not.
				for fv.Kind() == reflect.Pointer {
					if fv.IsNil() {
						break
					}
					fv = fv.Elem()
				}
				if fv.Kind() == reflect.Struct {
					fillStruct(out, fv, prefix, rules, depth+1)
				}
				continue
			}
		}
		if !f.IsExported() {
			continue
		}
		name := fieldDisplayName(f)
		path := joinPath(prefix, name)
		if tag := strings.TrimSpace(f.Tag.Get("validate")); tag != "" && tag != "-" {
			rules[path] = normalizeTagRules(tag)
		}
		out[name] = convertValue(fv, path, rules, depth+1)
	}
}

// convertValue turns nested structs (and collections of them) into maps/slices so their tags
// can be validated; every other value is passed through unchanged.
func convertValue(v reflect.Value, path string, rules map[string]string, depth int) any {
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return nil
		}
		v = v.Elem()
	}
	if depth > maxStructDepth || !hasNestedRules(v.Type()) {
		return v.Interface()
	}
	switch v.Kind() {
	case reflect.Slice, reflect.Array:
		if v.Kind() == reflect.Slice && v.IsNil() {
			return v.Interface()
		}
		out := make([]any, v.Len())
		for i := range out {
			out[i] = convertValue(v.Index(i), path+"."+strconv.Itoa(i), rules, depth+1)
		}
		return out
	case reflect.Map:
		if v.Type().Key().Kind() != reflect.String {
			return v.Interface()
		}
		out := make(map[string]any, v.Len())
		iter := v.MapRange()
		for iter.Next() {
			k := iter.Key().String()
			out[k] = convertValue(iter.Value(), path+"."+k, rules, depth+1)
		}
		return out
	default: // reflect.Struct (hasNestedRules is only true for structs and collections of them)
		return structToMap(v, path, rules, depth)
	}
}

var nestedRulesCache sync.Map // reflect.Type -> bool

// hasNestedRules reports whether t (a struct, or a collection/pointer of structs) declares any
// validate tag at any depth.
func hasNestedRules(t reflect.Type) bool {
	if v, ok := nestedRulesCache.Load(t); ok {
		return v.(bool)
	}
	res := scanRules(t, map[reflect.Type]bool{})
	nestedRulesCache.Store(t, res)
	return res
}

func scanRules(t reflect.Type, seen map[reflect.Type]bool) bool {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || seen[t] {
		return false
	}
	seen[t] = true
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() && !f.Anonymous {
			continue
		}
		if tag := strings.TrimSpace(f.Tag.Get("validate")); tag != "" && tag != "-" {
			return true
		}
		if scanRules(f.Type, seen) {
			return true
		}
	}
	return false
}

// DecodeAndValidate decodes a JSON HTTP request body into dst and validates its `validate:"..."` struct tags,
// returning an HTTP 400 or HTTP 422 *lyn.RpcError on failure.
func DecodeAndValidate[T any](r *http.Request) (T, error) {
	var dst T
	if err := json.NewDecoder(r.Body).Decode(&dst); err != nil {
		return dst, lyn.NewRpcError("Invalid JSON request body: "+err.Error(), http.StatusBadRequest)
	}
	if err := Struct(&dst); err != nil {
		return dst, err
	}
	return dst, nil
}

func hasJSONName(f reflect.StructField) bool {
	name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
	return name != "" && name != "-"
}

func fieldDisplayName(f reflect.StructField) string {
	if jt := f.Tag.Get("json"); jt != "" {
		name, _, _ := strings.Cut(jt, ",")
		if name != "" && name != "-" {
			return name
		}
	}
	return strings.ToLower(f.Name)
}

// normalizeTagRules accepts both pipe syntax ("required|min:3") and Go-style comma syntax
// ("required,min=3,in=a,b,c"). In comma syntax a token that is neither `name=value` nor a known
// rule name continues the previous parameterised rule, so `in=a,b,c` keeps its whole list
// (use pipe syntax if a list value is itself a rule name, e.g. "in:email,sms").
func normalizeTagRules(tag string) string {
	if strings.Contains(tag, "|") {
		return tag
	}
	var out []string
	for _, p := range strings.Split(tag, ",") {
		p = strings.TrimSpace(p)
		k, v, hasEq := strings.Cut(p, "=")
		if !hasEq {
			if _, known := knownRules[p]; !known && len(out) > 0 && strings.Contains(out[len(out)-1], ":") {
				out[len(out)-1] += "," + p
				continue
			}
			out = append(out, p)
			continue
		}
		out = append(out, k+":"+v)
	}
	return strings.Join(out, "|")
}
