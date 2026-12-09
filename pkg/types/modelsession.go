package types

import "context"

// modelSessionKey carries the conversation a model request belongs to.
//
// Gateways that spread prompts across backends route per conversation: without a
// stable id per conversation they cannot keep a prompt on the machine that already
// holds its cache, and some refuse the request outright. The id travels by context
// because it is a property of the call, not of the model configuration — the same
// provider instance serves every conversation.
type modelSessionKey struct{}

// WithModelSession marks ctx with the session this request belongs to. Callers
// that know the conversation (the turn loop does) should set it; providers fall
// back to a per-process id when it is absent, so a request is never refused for
// the header alone.
func WithModelSession(ctx context.Context, sessionID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if sessionID == "" {
		return ctx
	}
	return context.WithValue(ctx, modelSessionKey{}, sessionID)
}

// ModelSessionFromContext returns the session id carried by ctx, empty when none
// was set.
func ModelSessionFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(modelSessionKey{}).(string)
	return id
}
