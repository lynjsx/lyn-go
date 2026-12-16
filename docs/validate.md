# `src/validate`

```go
import "github.com/lyn-framework/lyn-go/src/validate"
```

Struct-tag and map validation returning HTTP 422 `*ValidationError` (automatically unwrapped by Lyn RPC and JSON endpoints).

## API

```go
func Validate(data map[string]any, rules map[string]string) (map[string]any, error)
func Struct(v any) error
func DecodeAndValidate[T any](r *http.Request) (T, error)

type ValidationError struct {
    Errors map[string][]string
}
func (e *ValidationError) Error() string
func (e *ValidationError) Unwrap() error // returns HTTP 422 *lyn.RpcError

// Broken rule definitions (unknown rule such as a "requried" typo, "min:abc", bad regex, "in:")
var ErrInvalidRule error
type RuleError struct { Field, Rule, Reason string } // Unwrap() == ErrInvalidRule
```

An invalid rule makes `Validate` / `Struct` return a `*RuleError` **instead of validating** (even if
the field is absent), so a typo can never silently disable a check. It is not a 422: RPCs report it
as a 500 server error, and it shows up the first time the code path runs in development.

## Supported Rules

Pipe-separated strings in `rules` or `validate:"..."` struct tags:
`required`, `nullable`, `sometimes`, `string`, `int`/`integer`, `numeric`, `bool`/`boolean`, `array`, `email`, `url`, `alpha_num`, `uuid`, `min:<n>`, `max:<n>`, `in:a,b,c`, `regex:<pattern>`, `confirmed`.

## Semantics

- Absent, `nil` and `""` values skip every rule unless `required` (which rejects absent, nil,
  whitespace-only strings and empty arrays/maps). Any other value, including `"   "` and `[]`, is
  checked by every rule (`in:admin` rejects `"   "`, `min:1` rejects `[]`).
- `min`/`max` compare the numeric value when the field also has `numeric`/`int` (so
  `numeric|max:100` rejects `"150"`), the rune length of strings, the length of arrays/maps, or the
  value of any Go numeric kind (`uint`, `int8`…`int64`, `float32`…).
- Paths: `user.email`, `items.0.qty`; `*` matches every element of an array **or map**
  (`items.*.qty`, `prices.*`). A missing parent has no elements (passes); a present non-collection
  parent is an error (`"The tags field must be an array."`); `required` children of non-object
  elements fail. The validated output keeps arrays as arrays (`items` stays a `[]any`) and includes
  terminal wildcards (`tags.*`).
- `Struct` recurses: embedded structs are promoted, nested structs / pointers / slices / maps of
  structs are validated with errors keyed `ship.city`, `items.0.qty`. A nil nested pointer skips its
  fields (tag the pointer `required` to demand it).
- Comma tag syntax keeps lists: `validate:"required,in=free,pro,team,max=10"`. Use pipe syntax when an
  `in` value is itself a rule name (`in:email,sms`).

### Upgrade notes (feedback #3)

Stricter by design: unknown rules now error; whitespace-only strings and empty arrays are validated;
nested structs are validated; `numeric|min/max` compare values instead of lengths.

## Example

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
