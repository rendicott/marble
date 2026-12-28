package browser

import "context"

type ctxKey int

const (
	sessionCtxKey ctxKey = iota
	tabCtxKey
)

// ContextWithSession records the Marble session id used for per-session active-tab state.
func ContextWithSession(ctx context.Context, sessionID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, sessionCtxKey, sessionID)
}

// SessionFromContext returns the Marble session id, or "" when unset.
func SessionFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	s, _ := ctx.Value(sessionCtxKey).(string)
	return s
}

// ContextWithTab pins snapshot/act/open to a CDP target id without changing
// the session's active tab.
func ContextWithTab(ctx context.Context, tabID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, tabCtxKey, tabID)
}

func tabFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	s, _ := ctx.Value(tabCtxKey).(string)
	return s
}
