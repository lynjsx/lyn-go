package validate_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/validate"
)

func TestValidateSuccessAndMassAssignmentProtection(t *testing.T) {
	in := map[string]any{
		"email":                 "ada@example.com",
		"age":                   28,
		"role":                  "member",
		"password":              "secret123",
		"password_confirmation": "secret123",
		"is_admin":              true, // unvalidated key must be stripped!
	}
	out, err := validate.Validate(in, map[string]string{
		"email":    "required|email|max:120",
		"age":      "required|int|min:18|max:120",
		"role":     "required|in:member,editor",
		"password": "required|string|min:8|confirmed",
	})
	if err != nil {
		t.Fatalf("expected valid input, got %v", err)
	}
	if _, leaked := out["is_admin"]; leaked {
		t.Fatalf("unvalidated key 'is_admin' leaked into validated output")
	}
	if out["email"] != "ada@example.com" {
		t.Fatalf("expected validated email, got %+v", out)
	}
}

func TestValidateFailureReturnsHTTP422RpcError(t *testing.T) {
	_, err := validate.Validate(map[string]any{
		"email": "not-an-email",
		"age":   12,
	}, map[string]string{
		"email": "required|email",
		"age":   "required|int|min:18",
		"name":  "required|string",
	})
	if err == nil {
		t.Fatal("expected validation error")
	}
	var rpcErr *lyn.RpcError
	if !errors.As(err, &rpcErr) || rpcErr.Status != http.StatusUnprocessableEntity {
		t.Fatalf("expected HTTP 422 RpcError, got %T %v", err, err)
	}
	data, ok := rpcErr.Data.(map[string]any)
	if !ok || data["errors"] == nil {
		t.Fatalf("expected field errors in RpcError.Data, got %+v", rpcErr.Data)
	}
}

func TestValidationErrorErrorAndUnwrap(t *testing.T) {
	emptyErr := &validate.ValidationError{}
	if got := emptyErr.Error(); got != "Validation failed" {
		t.Fatalf("expected fallback message, got %q", got)
	}
	emptySliceErr := &validate.ValidationError{Errors: map[string][]string{"name": {}}}
	if got := emptySliceErr.Error(); got != "Validation failed" {
		t.Fatalf("expected fallback message for empty slice, got %q", got)
	}

	ve := &validate.ValidationError{Errors: map[string][]string{"email": {"bad email"}}}
	if got := ve.Error(); got != "email: bad email" {
		t.Fatalf("unexpected Error(): %q", got)
	}
	first := ve.Unwrap()
	second := ve.Unwrap()
	if first != second {
		t.Fatalf("expected Unwrap() to cache *lyn.RpcError instance")
	}
}

func TestValidateAllRulesAndTypes(t *testing.T) {
	// Test passing cases across every rule and type conversion branch.
	validData := map[string]any{
		"str":                 "hello",
		"int_val":             int(10),
		"int64_val":           int64(20),
		"int32_val":           int32(30),
		"int_float":           float64(40.0),
		"int_str":             "50",
		"num_int":             int(1),
		"num_int64":           int64(2),
		"num_f64":             float64(3.5),
		"num_f32":             float32(4.5),
		"num_str":             "5.25",
		"bool_true":           true,
		"bool_int0":           0,
		"bool_int1":           1,
		"bool_str":            "false",
		"email":               "user@example.com",
		"url_http":            "http://example.com",
		"url_https":           "https://example.com/path",
		"alphanum":            "Abc123",
		"uuid":                "550e8400-e29b-41d4-a716-446655440000",
		"min_str":             "héllo",
		"min_int":             int(10),
		"min_int64":           int64(10),
		"min_f64":             float64(10.5),
		"min_slice":           []string{"a", "b"},
		"min_map":             map[string]int{"a": 1, "b": 2},
		"min_bool":            true,
		"role":                "admin",
		"code":                "ABC-123",
		"secret":              "pw",
		"secret_confirmation": "pw",
		"nullable_nil":        nil,
		"nullable_emp":        "",
		"opt_empty":           "   ",
		"opt_emptystr":        "",
		"opt_slice":           []any{},
		"opt_map":             map[string]any{},
		"user": map[string]any{
			"name":  "Ada",
			"email": "ada@example.com",
		},
	}

	validRules := map[string]string{
		"str":           "required||string| ",
		"int_val":       "required|int",
		"int64_val":     "required|integer",
		"int32_val":     "required|int",
		"int_float":     "required|int",
		"int_str":       "required|int",
		"num_int":       "required|numeric",
		"num_int64":     "required|numeric",
		"num_f64":       "required|numeric",
		"num_f32":       "required|numeric",
		"num_str":       "required|numeric",
		"bool_true":     "required|bool",
		"bool_int0":     "required|boolean",
		"bool_int1":     "required|bool",
		"bool_str":      "required|boolean",
		"email":         "required|email",
		"url_http":      "required|url",
		"url_https":     "required|url",
		"alphanum":      "required|alpha_num",
		"uuid":          "required|uuid",
		"min_str":       "min:5|max:5",
		"min_int":       "min:5|max:20",
		"min_int64":     "min:5|max:20",
		"min_f64":       "min:5|max:20",
		"min_slice":     "min:2|max:3",
		"min_map":       "min:2|max:3",
		"min_bool":      "min:0|max:1",
		"role":          "in:admin,user",
		"code":          "regex:^[A-Z]+-[0-9]+$",
		"secret":        "required|confirmed",
		"nullable_nil":  "nullable|email",
		"nullable_emp":  "nullable|email",
		"opt_absent":    "email",
		"sometimes_abs": "sometimes|required|email",
		"opt_emptystr":  "email",
		"user.name":     "required|string",
		"user.email":    "required|email",
	}

	out, err := validate.Validate(validData, validRules)
	if err != nil {
		t.Fatalf("expected all valid rules to pass, got %v", err)
	}
	userMap, ok := out["user"].(map[string]any)
	if !ok || userMap["name"] != "Ada" || userMap["email"] != "ada@example.com" {
		t.Fatalf("expected nested validated map, got %+v", out["user"])
	}

	// Test failing cases across every rule and type error branch.
	invalidData := map[string]any{
		"req_empty_str":              "   ",
		"req_empty_slice":            []int{},
		"req_empty_map":              map[string]int{},
		"req_nil":                    nil,
		"not_str":                    123,
		"int_frac":                   12.5,
		"int_bad_str":                "abc",
		"int_bool":                   true,
		"num_bad_str":                "xyz",
		"num_bool":                   false,
		"bool_int2":                  2,
		"bool_bad_str":               "yes",
		"bool_float":                 1.5,
		"email_non_str":              999,
		"email_named":                "Ada <ada@example.com>",
		"url_non_str":                123,
		"url_bad_scheme":             "ftp://example.com",
		"url_no_host":                "https://",
		"alphanum_bad":               "abc-123!",
		"alphanum_nonstr":            123,
		"uuid_bad":                   "not-a-uuid",
		"uuid_nonstr":                123,
		"min_fail":                   "ab",
		"max_fail":                   "abcdef",
		"in_fail":                    "guest",
		"regex_fail":                 "12345",
		"opt_ws_email":               "   ",
		"opt_ws_in":                  " admin",
		"opt_empty_slice":            []any{},
		"opt_empty_map":              map[string]any{},
		"conf_missing":               "pw1",
		"conf_mismatch":              "pw1",
		"conf_mismatch_confirmation": "pw2",
		"scalar":                     "not-a-map",
	}

	invalidRules := map[string]string{
		"req_absent":      "required",
		"req_empty_str":   "required",
		"req_empty_slice": "required",
		"req_empty_map":   "required",
		"req_nil":         "required",
		"not_str":         "string",
		"int_frac":        "int",
		"int_bad_str":     "integer",
		"int_bool":        "int",
		"num_bad_str":     "numeric",
		"num_bool":        "numeric",
		"bool_int2":       "bool",
		"bool_bad_str":    "boolean",
		"bool_float":      "bool",
		"email_non_str":   "email",
		"email_named":     "email",
		"url_non_str":     "url",
		"url_bad_scheme":  "url",
		"url_no_host":     "url",
		"alphanum_bad":    "alpha_num",
		"alphanum_nonstr": "alpha_num",
		"uuid_bad":        "uuid",
		"uuid_nonstr":     "uuid",
		"min_fail":        "min:5",
		"max_fail":        "max:3",
		"in_fail":         "in:admin,user",
		"regex_fail":      "regex:^[a-z]+$",
		"opt_ws_email":    "email",
		"opt_ws_in":       "in:admin,user",
		"opt_empty_slice": "min:5",
		"opt_empty_map":   "min:5",
		"conf_missing":    "confirmed",
		"conf_mismatch":   "confirmed",
		"scalar.nested":   "required",
	}

	_, err = validate.Validate(invalidData, invalidRules)
	var ve *validate.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("expected *ValidationError, got %v", err)
	}
	for field := range invalidRules {
		if len(ve.Errors[field]) == 0 {
			t.Errorf("expected validation error for field %q", field)
		}
	}
}

func TestValidateWildcards(t *testing.T) {
	data := map[string]any{
		"tags": [2]string{"go", "lyn"},
		"items": []any{
			map[string]any{"name": "Book", "price": 10},
			map[string]any{"name": "", "price": "bad"},
			"not-a-map",
		},
		"not_slice": "scalar",
		"nested": map[string]any{
			"present": []any{map[string]any{"code": "OK"}},
		},
	}

	_, err := validate.Validate(data, map[string]string{
		"tags.*":                "required|string",
		"items.*.name":          "required|string",
		"items.*.price":         "required|numeric",
		"not_slice.*":           "required",
		"nested.missing.*.id":   "required",
		"nested.present.*.code": "required|string",
	})
	var ve *validate.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("expected wildcard validation error, got %v", err)
	}
	if len(ve.Errors["items.1.name"]) == 0 || len(ve.Errors["items.1.price"]) == 0 {
		t.Fatalf("expected errors on items.1.name and items.1.price, got %+v", ve.Errors)
	}

	// All-valid wildcard populates validated nested paths.
	out, err := validate.Validate(map[string]any{
		"items": []any{
			map[string]any{"name": "Pen"},
		},
	}, map[string]string{
		"items.*.name": "required|string",
	})
	if err != nil {
		t.Fatalf("expected valid wildcard, got %v", err)
	}
	if out["items"] == nil {
		t.Fatalf("expected wildcard validated path in output: %+v", out)
	}
}

func TestStructAndDecodeAndValidate(t *testing.T) {
	// Error cases on invalid root types
	if err := validate.Struct(nil); err == nil {
		t.Fatal("expected error for nil")
	}
	type EmptyStruct struct {
		Name string
	}
	var nilPtr *EmptyStruct
	if err := validate.Struct(nilPtr); err == nil {
		t.Fatal("expected error for typed nil pointer")
	}
	if err := validate.Struct("not-a-struct"); err == nil {
		t.Fatal("expected error for non-struct")
	}
	// Struct with no validate tags passes
	if err := validate.Struct(EmptyStruct{Name: "ok"}); err != nil {
		t.Fatalf("expected nil for struct without validate tags, got %v", err)
	}

	type SignupReq struct {
		Email      string  `json:"email,omitempty" validate:"required|email|max:120"`
		Username   string  `json:",omitempty" validate:"required,min=3,max=20"`
		IgnoredTag string  `json:"-" validate:"required"`
		NoJSONTag  string  `validate:"required,alpha_num"`
		Bio        *string `json:"bio" validate:"nullable|max:10"`
		OptNick    *string `json:"opt_nick" validate:"nullable|min:2"`
		hidden     string  // unexported, must be skipped
	}

	bio := "hi"
	req := SignupReq{
		Email:      "ada@example.com",
		Username:   "adalovelace",
		IgnoredTag: "present",
		NoJSONTag:  "Code123",
		Bio:        &bio,
		OptNick:    nil,
		hidden:     "ignored",
	}
	// Value, pointer, and double pointer
	if err := validate.Struct(req); err != nil {
		t.Fatalf("expected valid struct value, got %v", err)
	}
	p := &req
	if err := validate.Struct(p); err != nil {
		t.Fatalf("expected valid struct pointer, got %v", err)
	}
	if err := validate.Struct(&p); err != nil {
		t.Fatalf("expected valid double pointer, got %v", err)
	}

	// Failing struct validation checks json tag display names
	badReq := SignupReq{
		Email:    "bad",
		Username: "a",
	}
	err := validate.Struct(&badReq)
	var ve *validate.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("expected ValidationError, got %v", err)
	}
	for _, field := range []string{"email", "username", "ignoredtag", "nojsontag"} {
		if len(ve.Errors[field]) == 0 {
			t.Errorf("expected error for field %q, got %+v", field, ve.Errors)
		}
	}

	// DecodeAndValidate: valid JSON + valid struct
	type CreateUser struct {
		Email string `json:"email" validate:"required|email"`
		Name  string `json:"name" validate:"required,min=2"`
	}
	httpReq := httptest.NewRequest(http.MethodPost, "/users", strings.NewReader(`{"email":"ada@example.com","name":"Ada"}`))
	decoded, err := validate.DecodeAndValidate[CreateUser](httpReq)
	if err != nil {
		t.Fatalf("expected DecodeAndValidate success, got %v", err)
	}
	if decoded.Email != "ada@example.com" || decoded.Name != "Ada" {
		t.Fatalf("unexpected decoded struct: %+v", decoded)
	}

	// DecodeAndValidate: invalid JSON -> HTTP 400 RpcError
	badJSONReq := httptest.NewRequest(http.MethodPost, "/users", strings.NewReader(`{invalid`))
	_, err = validate.DecodeAndValidate[CreateUser](badJSONReq)
	var rpcErr *lyn.RpcError
	if !errors.As(err, &rpcErr) || rpcErr.Status != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400 RpcError, got %T %v", err, err)
	}

	// DecodeAndValidate: valid JSON + invalid struct -> HTTP 422 RpcError
	invalidFieldReq := httptest.NewRequest(http.MethodPost, "/users", strings.NewReader(`{"email":"nope","name":"A"}`))
	_, err = validate.DecodeAndValidate[CreateUser](invalidFieldReq)
	rpcErr = nil
	if !errors.As(err, &rpcErr) || rpcErr.Status != http.StatusUnprocessableEntity {
		t.Fatalf("expected HTTP 422 RpcError, got %T %v", err, err)
	}
}

func TestDateRule(t *testing.T) {
	type form struct {
		On string `json:"on" validate:"nullable|date"`
	}
	for value, ok := range map[string]bool{
		"": true, "2026-12-18": true, "2026-12-18T09:30": true, "2026-12-18T09:30:00Z": true, "2026-12-18 09:30:00": true,
		"2026-02-30": false, "18/12/2026": false, "tomorrow": false,
	} {
		if err := validate.Struct(form{On: value}); (err == nil) != ok {
			t.Errorf("%q: %v", value, err)
		}
	}
}
