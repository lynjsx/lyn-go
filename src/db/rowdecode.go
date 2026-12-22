package db

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"
)

// columnField is the struct field a column is decoded into.
type columnField struct {
	name  string // the json name
	index []int
	typ   reflect.Type
}

var columnFieldCache sync.Map // reflect.Type -> map[string]columnField, by lower-case name

var timeType = reflect.TypeFor[time.Time]()

// columnFields maps t's column names (the names encoding/json uses) to its fields.
func columnFields(t reflect.Type) map[string]columnField {
	if t.Kind() != reflect.Struct {
		return nil
	}
	if c, ok := columnFieldCache.Load(t); ok {
		return c.(map[string]columnField)
	}
	out := map[string]columnField{}
	for _, f := range reflect.VisibleFields(t) {
		tag := f.Tag.Get("json")
		name, _, _ := strings.Cut(tag, ",")
		if !f.IsExported() || tag == "-" || (f.Anonymous && name == "") {
			continue
		}
		if name == "" {
			name = f.Name
		}
		key := strings.ToLower(name)
		if old, ok := out[key]; ok && len(old.index) <= len(f.Index) {
			continue // the outer field wins, as in encoding/json
		}
		out[key] = columnField{name: name, index: f.Index, typ: f.Type}
	}
	columnFieldCache.Store(t, out)
	return out
}

// fitColumn turns what a driver returned into what a field of type t can be decoded from: SQLite has no booleans,
// MySQL returns decimals and (without parseTime) times as text, and JSON columns are text.
func fitColumn(v any, t reflect.Type) any {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	bytes := t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 && t != reflect.TypeFor[json.RawMessage]()
	if b, ok := v.([]byte); ok && !bytes {
		v = string(b)
	}
	s, isText := v.(string)
	if bytes && isText {
		return []byte(s) // the bytes themselves, as Save writes them (QueryRows returns them as a string)
	}
	switch t.Kind() {
	case reflect.Bool:
		switch strings.ToLower(fmt.Sprint(v)) {
		case "1", "true", "t":
			return true
		case "0", "false", "f":
			return false
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		if isText {
			if _, err := strconv.ParseFloat(s, 64); err == nil && json.Valid([]byte(s)) {
				return json.Number(s)
			}
		}
	case reflect.Struct, reflect.Map, reflect.Slice, reflect.Array, reflect.Interface:
		if !isText {
			break
		}
		if t == timeType {
			for _, layout := range []string{time.DateTime, "2006-01-02 15:04:05.999999999Z07:00", time.DateOnly} {
				if tm, err := time.Parse(layout, s); err == nil {
					return tm
				}
			}
			break
		}
		if t.Kind() != reflect.Interface && json.Valid([]byte(s)) {
			return json.RawMessage(s)
		}
	}
	return v
}

// decodeRowGeneric decodes a row into *dst through its json tags.
func decodeRowGeneric[T any](row map[string]any, dst *T) error {
	return decodeRowInto(row, dst, reflect.TypeFor[T]())
}

func decodeRowInto(row map[string]any, dst any, t reflect.Type) error {
	fields := columnFields(t)
	fitted := make(map[string]any, len(row))
	for k, v := range row {
		if f, ok := fields[strings.ToLower(k)]; ok && v != nil {
			v = fitColumn(v, f.typ)
		}
		fitted[k] = v
	}
	b, err := json.Marshal(fitted)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}

// columnValue turns a field into what a driver can write.
func (c *Connection) columnValue(v reflect.Value) (any, error) {
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return nil, nil
		}
		v = v.Elem()
	}
	if v.Type() == timeType {
		return c.TimeValue(v.Interface().(time.Time)), nil
	}
	switch v.Kind() {
	case reflect.Bool:
		return v.Bool(), nil
	case reflect.String:
		return v.String(), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int(), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return v.Uint(), nil
	case reflect.Float32, reflect.Float64:
		return v.Float(), nil
	case reflect.Slice:
		if v.Type().Elem().Kind() == reflect.Uint8 && v.Type() != reflect.TypeFor[json.RawMessage]() {
			return v.Bytes(), nil
		}
		if v.IsNil() {
			return nil, nil
		}
	case reflect.Map, reflect.Interface:
		if v.IsNil() {
			return nil, nil
		}
	}
	b, err := json.Marshal(v.Interface())
	return string(b), err
}
