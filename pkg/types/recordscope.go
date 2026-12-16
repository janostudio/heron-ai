package types

import (
	"context"
	"time"
)

// recordScopeSinceKey carries the start of the record window of the Team turn
// a tool call runs in. A Team dispatched from that turn inherits it so records
// produced earlier in the same task stay readable, while records from an
// earlier task stay outside the window.
type recordScopeSinceKey struct{}

// WithRecordScopeSince marks ctx with the record window start of the current
// turn. A zero time leaves ctx unchanged.
func WithRecordScopeSince(ctx context.Context, since time.Time) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if since.IsZero() {
		return ctx
	}
	return context.WithValue(ctx, recordScopeSinceKey{}, since)
}

// RecordScopeSinceFromContext returns the record window start carried by ctx,
// zero when none was set.
func RecordScopeSinceFromContext(ctx context.Context) time.Time {
	if ctx == nil {
		return time.Time{}
	}
	since, _ := ctx.Value(recordScopeSinceKey{}).(time.Time)
	return since
}
