package notifyfmt

import "context"

type alertIdentityKey struct{}

type alertIdentity struct {
	source string
	fault  string
}

// WithAlertIdentity keeps machine-readable identity separate from the message.
func WithAlertIdentity(ctx context.Context, source, fault string) context.Context {
	return context.WithValue(ctx, alertIdentityKey{}, alertIdentity{source, fault})
}

func AlertIdentity(ctx context.Context) (source, fault string, ok bool) {
	id, ok := ctx.Value(alertIdentityKey{}).(alertIdentity)
	return id.source, id.fault, ok && id.source != ""
}
