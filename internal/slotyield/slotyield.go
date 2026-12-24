// Package slotyield carries the optional callback that lets a running task
// hand its execution slot to the next queued task without ending the current
// turn. The async executor installs it on the context; a caller that can stop
// waiting (a Team call settlement wait) invokes it.
package slotyield

import "context"

// Yielder reports whether another task took the slot.
type Yielder func() bool

type yielderKey struct{}

// With attaches a yielder to the context.
func With(ctx context.Context, yielder Yielder) context.Context {
	return context.WithValue(ctx, yielderKey{}, yielder)
}

// From returns the yielder carried by ctx, or nil when none is installed.
func From(ctx context.Context) Yielder {
	if ctx == nil {
		return nil
	}
	yielder, _ := ctx.Value(yielderKey{}).(Yielder)
	return yielder
}
