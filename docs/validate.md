# `src/validate`: check user input

```go
import "github.com/lynjsx/lyn-go/src/validate"
```

Never trust data that comes from a browser or another program: a form can be empty, an email can
be `"not-an-email"`, a quantity can be `-5`. `src/validate` checks input against rules you write as
short strings such as `"required|email|max:120"`, either on struct fields (in a
[struct tag](glossary.md#struct-tag)) or for a `map[string]any`. When something is wrong it returns a
`*validate.ValidationError` that lists every problem per field, and Lyn sends it to the client as
HTTP **422** ("unprocessable") with those messages. Use it at every entry point: RPC functions,
`//lyn:route` endpoints and plain HTTP handlers. It checks the *shape* of data; checks that need
the database ("is this email already taken?") are your code, and the [custom check use
case](#add-your-own-check-such-as-email-already-taken) shows how to report them the same way.

Words used on this page:

- **Rule**: one check, such as `required`, `email` or `max:120`. Rules are joined with `|`.
- **Struct tag**: the text in backticks after a struct field. `validate:"..."` holds the rules;
  `json:"..."` sets the field's name in errors.
- **422**: the HTTP status for "your request is well-formed but the data is invalid". The response
  body is `{"error": "<first message>", "data": {"errors": {"<field>": ["<message>", ...]}}}`.

**Contents:** [Quick start](#quick-start) · [Use cases](#use-cases) · [Rules](#rules) ·
[Common mistakes](#common-mistakes) · [FAQ](#faq) · [Reference](#reference)

## Quick start

A sign-up page that checks the form on the server and shows each error under its field.

**File: `ui/pages/signup.lyng`** (the page at `/signup`)

```go
package pages

import (
	"context"
	"errors"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/validate"
)

// SignupForm lists the fields and their rules. The json name ("email") is
// the key used in error messages and in the map returned to the page.
type SignupForm struct {
	Name                 string `json:"name"     validate:"required|max:60"`
	Email                string `json:"email"    validate:"required|email|max:120"`
	Password             string `json:"password" validate:"required|min:8|confirmed"`
	PasswordConfirmation string `json:"password_confirmation"` // checked by "confirmed" above
}

// CreateAccount runs on the server when the button is clicked. It returns the
// first error message per field; an empty map means "all good".
func CreateAccount(ctx context.Context, name, email, password, confirm string) (map[string]string, error) {
	form := SignupForm{Name: name, Email: email, Password: password, PasswordConfirmation: confirm}

	err := validate.Struct(form)
	var invalid *validate.ValidationError
	if errors.As(err, &invalid) {
		fieldErrors := map[string]string{}
		for field, messages := range invalid.Errors {
			fieldErrors[field] = messages[0]
		}
		return fieldErrors, nil
	}
	if err != nil {
		return nil, err // a broken rule (typo) → HTTP 500, so you notice it at once
	}

	// ... create the account here (hash the password with src/auth first!)
	return map[string]string{}, nil
}

// Signup is the page at /signup.
func Signup() lyn.Node {
	lyn.PageTitle("Sign up")
	name := lyn.State("")
	email := lyn.State("")
	password := lyn.State("")
	repeat := lyn.State("")
	errs := lyn.State(map[string]string{})
	done := lyn.State(false)

	return (
		<main>
			<h1>Sign up</h1>
			<label>Name <input name="name" value={name} onInput={(e) => name = e.target.value} /></label>
			{errs["name"] != "" ? <p class="error">{errs["name"]}</p> : nil}

			<label>Email <input name="email" type="email" value={email} onInput={(e) => email = e.target.value} /></label>
			{errs["email"] != "" ? <p class="error">{errs["email"]}</p> : nil}

			<label>Password <input name="password" type="password" value={password} onInput={(e) => password = e.target.value} /></label>
			{errs["password"] != "" ? <p class="error">{errs["password"]}</p> : nil}

			<label>Repeat password <input name="repeat" type="password" value={repeat} onInput={(e) => repeat = e.target.value} /></label>

			<button onClick={() => {
				result, err := CreateAccount(name, email, password, repeat)
				if err != nil {
					errs = map[string]string{"name": err.Error()}
					return
				}
				errs = result
				done = len(result) == 0
			}}>Create account</button>
			{done ? <p>Welcome, {name}!</p> : nil}
		</main>
	)
}
```

Clicking **Create account** with an empty name and `nope` as the email returns:

```json
{"email": "The email field must be a valid email address.", "name": "The name field is required.", "password": "The password field is required."}
```

Why return a map instead of the error? A returned error becomes an RPC failure, and the browser then
only has `err.Error()` (the first message) plus the raw `err.data`. Turning the
`*validate.ValidationError` into a `map[string]string` gives the page one typed value to show next
to each field. For JSON APIs, return the error itself (next use case).

Validating on the server is required even if you also check in the browser: anyone can call your
RPC or endpoint directly with `curl`.

## Use cases

### Validate a JSON API body, including nested objects and lists

Use this for `//lyn:route` endpoints. Return the error as-is: Lyn turns it into HTTP 422 with every
problem keyed by its path.

**File: `ui/api/orders.lyng`**

```go
package api

import (
	"context"

	"github.com/lynjsx/lyn-go/src/validate"
)

type Address struct {
	City    string `json:"city"    validate:"required|max:80"`
	Country string `json:"country" validate:"required|in:PH,SG,JP,US"`
}

type OrderLine struct {
	SKU string `json:"sku" validate:"required|alpha_num|max:20"`
	Qty int    `json:"qty" validate:"int|min:1|max:99"` // "required" would not reject 0, min:1 does
}

type NewOrder struct {
	Email  string      `json:"email"  validate:"required|email|max:120"`
	Coupon *string     `json:"coupon" validate:"nullable|alpha_num|max:12"` // optional: nil skips the rules
	Ship   Address     `json:"ship"`                                        // nested struct: its tags are checked too
	Lines  []OrderLine `json:"lines"  validate:"required|array|max:20"`     // each line's tags are checked too
}

// CreateOrder receives the JSON body as a NewOrder. A failed check returns
// HTTP 422 with every problem keyed by its path, such as "lines.0.qty".
//
//lyn:route POST /api/orders
func CreateOrder(ctx context.Context, order NewOrder) (map[string]any, error) {
	if err := validate.Struct(order); err != nil {
		return nil, err
	}
	// ... save the order
	return map[string]any{"ok": true, "lines": len(order.Lines)}, nil
}
```

```bash
curl -X POST http://127.0.0.1:8080/api/orders -H "Content-Type: application/json" -d '{
  "email": "ada@example.com",
  "ship":  {"city": "Manila", "country": "XX"},
  "lines": [{"sku": "TEA1", "qty": 0}, {"sku": "bad sku!", "qty": 3}]
}'
# HTTP 422
# {"data":{"errors":{
#    "lines.0.qty":["The lines.0.qty field must be at least 1."],
#    "lines.1.sku":["The lines.1.sku field must only contain letters and numbers."],
#    "ship.country":["The selected ship.country is invalid."]}},
#  "error":"lines.0.qty: The lines.0.qty field must be at least 1."}
```

An empty `"lines": []` fails with `The lines field is required.` (`required` rejects empty lists).

### Accept only known fields from free-form input (`Validate` on a map)

Use `validate.Validate` when the input is a `map[string]any` (decoded JSON, query values). It
returns a **new map with only the fields that have rules**, so extra keys such as `"role": "admin"`
can never reach your database ("mass assignment").

**File: `forms/profile.go`**

```go
package forms

import "github.com/lynjsx/lyn-go/src/validate"

// profileRules lists every field a user may change. Anything else in the
// input (say "role": "admin") is not copied into the result.
var profileRules = map[string]string{
	"name":    "required|string|max:60",
	"bio":     "nullable|string|max:500",
	"website": "nullable|url",
	"tags":    "array|max:5",
	"tags.*":  "string|max:20", // * = every element of the tags list
}

// CleanProfile checks free-form input (for example a decoded JSON object)
// and returns only the allowed, valid fields.
func CleanProfile(input map[string]any) (map[string]any, error) {
	return validate.Validate(input, profileRules)
}
```

```go
clean, err := forms.CleanProfile(map[string]any{
	"name": "Ada", "role": "admin", "tags": []any{"go", "sql"},
})
// clean == map[string]any{"name": "Ada", "tags": []any{"go", "sql"}}; "role" is gone
// A bad value gives errors such as {"tags.1": ["The tags.1 field must not exceed 20."]}
```

Fields that are absent from the input are absent from the result too, so the result is ready for a
partial update such as `db.Table("users").WhereEq("id", id).Update(ctx, clean)` once you remove
values your columns can't hold (such as the `tags` list).

### Validate in a plain `net/http` handler

Use `DecodeAndValidate` in handlers you mount yourself, outside `.lyng` files (webhooks, a
separate API mux).

**File: `forms/contact.go`**

```go
package forms

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/validate"
)

type ContactMessage struct {
	Email   string `json:"email"   validate:"required|email"`
	Subject string `json:"subject" validate:"required|max:100"`
	Body    string `json:"body"    validate:"required|min:10|max:5000"`
}

// HandleContact is a plain net/http handler, for code outside .lyng files
// (mount it on your own http.ServeMux).
func HandleContact(w http.ResponseWriter, r *http.Request) {
	// Refuse bodies over 64 KiB before decoding them.
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)

	msg, err := validate.DecodeAndValidate[ContactMessage](r)
	var httpErr *lyn.RpcError
	if errors.As(err, &httpErr) {
		// 400 for broken JSON, 422 for invalid fields (with "data.errors").
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(httpErr.Status)
		_ = json.NewEncoder(w).Encode(httpErr)
		return
	}
	if err != nil { // a broken rule in the struct tags
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	// ... send msg by email
	_ = msg
	w.WriteHeader(http.StatusNoContent)
}
```

`errors.As(err, &httpErr)` works for both failures because `*validate.ValidationError` unwraps to a
`*lyn.RpcError` with status 422. Responses look like `400 {"error":"Invalid JSON request body: ..."}`
or `422 {"error":"body: The body field is required.","data":{"errors":{...}}}`.

### Add your own check, such as "email already taken"

Use this for rules that need the database or another service. Build a `*validate.ValidationError`
yourself so the client gets the same 422 shape as for the tag rules.

**File: `ui/api/users.lyng`**

```go
package api

import (
	"context"
	"strings"

	"github.com/lynjsx/lyn-go/src/validate"
)

type Registration struct {
	Email    string `json:"email"    validate:"required|email"`
	Username string `json:"username" validate:"required|alpha_num|min:3|max:20"`
}

// emailTaken stands in for a database lookup.
func emailTaken(ctx context.Context, email string) bool {
	return strings.EqualFold(email, "ada@example.com")
}

//lyn:route POST /api/register
func Register(ctx context.Context, reg Registration) (map[string]any, error) {
	// 1. Format rules from the struct tags.
	if err := validate.Struct(reg); err != nil {
		return nil, err
	}
	// 2. Checks that need the database. Returning a *validate.ValidationError
	//    gives the client the same 422 shape as the tag rules.
	if emailTaken(ctx, reg.Email) {
		return nil, &validate.ValidationError{Errors: map[string][]string{
			"email": {"This email is already registered."},
		}}
	}
	return map[string]any{"ok": true}, nil
}
```

Run the cheap format rules first; they protect the database query from junk input. Also keep a
`UNIQUE` index on the column: two sign-ups at the same moment can both pass the check.

### Optional fields, zero values and pointers

Use this table when deciding which rules to put on a field. It is the part of validation that
surprises people most.

| Field and value | `required` | other rules (`email`, `min:1`, ...) |
|---|---|---|
| `string` = `""` | fails | skipped |
| `string` = `"   "` (spaces) | fails | **checked** |
| `int` = `0`, `bool` = `false` | **passes** (0 and false are real values) | checked: use `min:1` to forbid 0 |
| `*int` / `*string` = `nil` | fails | skipped |
| `[]T` = `nil` or empty | fails | an empty list is checked (`min:1` fails) |
| map key absent (`Validate`) | fails | skipped (with `sometimes`, even `required` is skipped) |

So: to make a number mandatory and non-zero, write `validate:"int|min:1"`. To tell "not sent" apart
from `0`, use a pointer (`*int`) and `required`. To make a field optional, leave out `required`
(adding `nullable` documents the intent but changes nothing).

### Validate URL query values

Query values are strings. `int`, `numeric` and `min`/`max` still work on them because numeric rules
parse the text.

```go
// In a page: /search?page=2&sort=price
input := map[string]any{"page": lyn.Query("page"), "sort": lyn.Query("sort")}
_, err := validate.Validate(input, map[string]string{
	"page": "nullable|int|min:1|max:500", // "" (missing) skips; "abc" or "0" fails
	"sort": "nullable|in:name,price,newest",
})
if err != nil {
	lyn.PageStatus(http.StatusBadRequest)
	return <p>Invalid search parameters.</p>
}
```

## Rules

Write rules joined with `|` in `validate:"..."` tags or in the `rules` map of `Validate`.

| Rule | Passes when the value... | Example |
|---|---|---|
| `required` | is present and not empty: not `nil`, not `""` or spaces only, not an empty list/map. `0` and `false` pass. | `required` |
| `nullable` | (marker only) empty values already skip the other rules | `nullable\|email` |
| `sometimes` | `Validate` only: when the key is **absent**, skip every rule on it, `required` included | `sometimes\|required\|email` |
| `string` | is a string | `string` |
| `int` / `integer` | is a whole number, or a string such as `"42"` | `int` |
| `numeric` | is any number, or a string such as `"4.5"` | `numeric` |
| `bool` / `boolean` | is `true`/`false`, `0`/`1`, or `"true"`, `"false"`, `"0"`, `"1"` | `bool` |
| `array` | is a slice, array or map | `array` |
| `email` | is a plain address such as `ada@example.com` (no display name) | `email` |
| `url` | is an `http://` or `https://` URL with a host | `url` |
| `date` | is a date or a date and time: `2026-12-18`, `2026-12-18T09:30`, RFC 3339 | `date` |
| `alpha_num` | contains only ASCII letters and digits (no spaces, `_` or accents) | `alpha_num` |
| `uuid` | looks like `123e4567-e89b-12d3-a456-426614174000` | `uuid` |
| `min:<n>` / `max:<n>` | is at least / at most `n`. Compares the **number** for Go number fields and for fields that also have `int`/`numeric`; otherwise the string length in characters, or the list length | `min:8`, `int\|max:99` |
| `in:a,b,c` | equals one of the listed values (compared as text) | `in:free,pro,team` |
| `regex:<pattern>` | matches the Go regular expression somewhere in the text: anchor it with `^...$` | `regex:^[A-Z]{3}-[0-9]{4}$` |
| `confirmed` | equals the field named `<field>_confirmation` | `confirmed` on `password` |

Messages are fixed English sentences such as `The email field must be a valid email address.`; see
the FAQ to change them.

## Common mistakes

| Symptom | Cause | Fix |
|---|---|---|
| An RPC or endpoint returns HTTP 500 `validate: invalid rule "requried" on field "name": unknown rule` | A typo or a bad parameter in the rules (`min:abc`, an empty `in:`, a broken regex). | Fix the rule. Lyn fails loudly on purpose: a misspelled rule never silently turns a check off. |
| `quantity` is `0` but passes `required` | `required` only rejects empty values; `0` and `false` are values. | Add `min:1`, or use a pointer (`*int`) with `required`. |
| A number sent as text (a form or query value) passes `max:100` even when it is `"150"` | On a string, `min`/`max` measure its **length** (`"150"` has 3 characters) unless the field also has `int` or `numeric`. Go number fields (`int`, `float64`) are always compared by value. | Add `int` or `numeric`: `int\|max:100`. |
| Error keys are `emailaddress` instead of `email` | The field has no `json` tag, so the lowercased Go name is used. | Add `json:"email"` to the field. |
| `confirmed` always fails in a struct | The confirmation field is missing, unexported, or its json name isn't `<field>_confirmation`. | Add an exported field with `json:"password_confirmation"`. |
| `regex:^(cat\|dog)$` returns a `*RuleError` (`error parsing regexp: missing closing )`) | Rules are split at `\|`, so a pattern can't contain `\|`. | Use `in:cat,dog`, a character class, or check in Go code. |
| `regex:[0-9]+` accepts `"abc1"` | The pattern matches anywhere in the text. | Anchor it: `regex:^[0-9]+$`. |
| `validate:"required,in=sms,email"` rejects `"sms"` as "not a valid email address" | In comma syntax, a list value that is also a rule name (`email`) starts a new rule. | Use pipe syntax: `validate:"required\|in:sms,email"`. |
| A nested struct's rules are ignored | The nested field is a `nil` pointer, which skips its fields. | Tag the pointer field itself with `required` if it must be present. |
| Validation passes in the browser but data is still bad | Only the browser checked it. | Always validate on the server, in the RPC or endpoint. |

## FAQ

**Can I change the error messages or translate them?** There is no message option. After
`errors.As(err, &invalid)`, replace the messages yourself, for example
`invalid.Errors["email"] = []string{"Bitte eine gültige E-Mail angeben."}`, then return `invalid`.

**Does `Struct` stop at the first error?** No. It collects every failing field (and, per field, every
failing rule) in `ValidationError.Errors`. `err.Error()` returns only the first message, sorted by
field name.

**Can I read the 422 field errors in browser code?** Yes: after `res, err := Save(x)`, `err.data`
holds the server's payload, so `err.data.errors` is the field-to-messages object. Returning a map
from the server function (as in the quick start) is easier to read and test.

**Are struct fields without a `validate` tag checked?** No, they are only copied so rules such as
`confirmed` can read them. Unexported fields are ignored (embedded structs are promoted).

**Is this the same as `lyn.UploadRules`?** No. Uploaded files are checked with
`file.Validate(lyn.UploadRules{...})`; see [storage.md](storage.md). It returns the same 422 shape.

## Reference

### API

```go
func Validate(data map[string]any, rules map[string]string) (map[string]any, error)
func Struct(v any) error // struct or pointer to struct
func DecodeAndValidate[T any](r *http.Request) (T, error) // JSON body; 400 *lyn.RpcError for bad JSON

type ValidationError struct {
    Errors map[string][]string
    // unexported fields
}
func (e *ValidationError) Error() string // "<field>: <first message>" of the first field in sorted order
func (e *ValidationError) Unwrap() error // returns HTTP 422 *lyn.RpcError with data {"errors": Errors}

// Broken rule definitions (unknown rule such as a "requried" typo, "min:abc", bad regex, "in:")
var ErrInvalidRule error
type RuleError struct { Field, Rule, Reason string } // Unwrap() == ErrInvalidRule
```

`ValidationError` is automatically unwrapped by Lyn RPC and JSON endpoints into HTTP 422. You can
build one yourself (`&validate.ValidationError{Errors: ...}`) to report your own checks.

An invalid rule makes `Validate` / `Struct` return a `*RuleError` **instead of validating** (even if
the field is absent), so a typo can never silently disable a check. It is not a 422: RPCs report it
as a 500 server error, and it shows up the first time the code path runs in development.

`Struct` returns a `*ValidationError` with the key `_` when given `nil`, a nil pointer or a
non-struct, and `nil` when the struct has no `validate` tags at all.

### Supported rules

Pipe-separated strings in `rules` or `validate:"..."` struct tags:
`required`, `nullable`, `sometimes`, `string`, `int`/`integer`, `numeric`, `bool`/`boolean`, `array`, `email`, `url`, `date`, `alpha_num`, `uuid`, `min:<n>`, `max:<n>`, `in:a,b,c`, `regex:<pattern>`, `confirmed`.

### Semantics

- Absent, `nil` and `""` values skip every rule unless `required` (which rejects absent, nil,
  whitespace-only strings and empty arrays/maps). Any other value, including `"   "` and `[]`, is
  checked by every rule (`in:admin` rejects `"   "`, `min:1` rejects `[]`).
- `sometimes` skips every rule, `required` included, when the key is absent. `nullable` is accepted
  and has no further effect.
- `min`/`max` compare the numeric value when the field also has `numeric`/`int` (so
  `numeric|max:100` rejects `"150"`), the rune length of strings, the length of arrays/maps, or the
  value of any Go numeric kind (`uint`, `int8`…`int64`, `float32`…).
- `in`, `regex` and `confirmed` compare strings, numbers and booleans by their text form.
- Paths: `user.email`, `items.0.qty`; `*` matches every element of an array **or map**
  (`items.*.qty`, `prices.*`). A missing parent has no elements (passes); a present non-collection
  parent is an error (`"The tags field must be an array."`); `required` children of non-object
  elements fail. The validated output keeps arrays as arrays (`items` stays a `[]any`) and includes
  terminal wildcards (`tags.*`).
- `Validate` returns only the keys that have rules (and that are present), never the other input
  keys.
- `Struct` recurses: embedded structs are promoted, nested structs / pointers / slices / maps of
  structs are validated with errors keyed `ship.city`, `items.0.qty`. A nil nested pointer skips its
  fields (tag the pointer `required` to demand it). Field names come from the `json` tag, or the
  lowercased Go name without one.
- Comma tag syntax keeps lists: `validate:"required,in=free,pro,team,max=10"`. Use pipe syntax when an
  `in` value is itself a rule name (`in:email,sms`).

### Upgrade notes (feedback #3)

Stricter by design: unknown rules now error; whitespace-only strings and empty arrays are validated;
nested structs are validated; `numeric|min/max` compare values instead of lengths.

### Short example

```go
type CreateOrder struct {
    Email string `json:"email" validate:"required|email|max:120"`
    Qty   int    `json:"qty"   validate:"required|int|min:1|max:99"`
}

func Submit(in CreateOrder) (string, error) {
    if err := validate.Struct(in); err != nil {
        return "", err // automatically HTTP 422 with field errors
    }
    return "ok", nil
}
```
