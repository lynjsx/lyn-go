# `src/events`

```go
import "github.com/lyn-framework/lyn-go/src/events"
```

Type-safe generic in-process domain event bus supporting sync dispatch, async goroutine dispatch, and test fakes.

## API

```go
var Default = NewBus()

func Listen[E any](fn func(ctx context.Context, event E) error)
func ListenOn[E any](b *Bus, fn func(ctx context.Context, event E) error)
func Dispatch(ctx context.Context, event any) error
func DispatchedOf[E any](b *Bus) []E
func Fake() *Bus

func NewBus() *Bus
func (b *Bus) Dispatch(ctx context.Context, event any) error
func (b *Bus) DispatchAsync(ctx context.Context, event any)
func (b *Bus) OnAsyncError(fn func(ctx context.Context, event any, err error))
func (b *Bus) EnableFake()
func (b *Bus) Reset()
```

`DispatchAsync` runs each listener in its own goroutine. A listener panic is recovered
(it never crashes the process); panics and returned errors go to the `OnAsyncError`
handler, or are logged with `log.Printf` when none is set.

## Example

```go
type OrderPaid struct { OrderID int }

events.Listen(func(ctx context.Context, e OrderPaid) error {
    log.Printf("paid order %d", e.OrderID)
    return nil
})
_ = events.Dispatch(ctx, OrderPaid{OrderID: 7})
```
