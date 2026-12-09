package types

import "context"

type browserOwnerContextKey struct{}

// WithBrowserOwner marks ctx so local-browser work runs on userID's paired
// browser instead of the caller's. IM channels use it: their turns run as the
// workspace's synthetic user, which has no browser, while a channel that opts
// in names the member whose browser its allowlisted senders may drive.
// Only server-side code that has checked that opt-in may set it.
func WithBrowserOwner(ctx context.Context, userID string) context.Context {
	if userID == "" {
		return ctx
	}
	return context.WithValue(ctx, browserOwnerContextKey{}, userID)
}

// BrowserOwnerFromContext returns the user set by WithBrowserOwner, if any.
func BrowserOwnerFromContext(ctx context.Context) (string, bool) {
	v, ok := ctx.Value(browserOwnerContextKey{}).(string)
	return v, ok && v != ""
}
