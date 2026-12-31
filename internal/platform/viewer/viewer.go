// Package viewer carries the signed-in viewer through the request
// context, so modules other than identity can read who it is.
package viewer

import "context"

type key struct{}

// Principal is the signed-in viewer.
type Principal struct {
	ID    string
	Email string
}

// With stores the viewer in the context.
func With(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, key{}, p)
}

// From returns the viewer set by the identity guard.
func From(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(key{}).(Principal)
	return p, ok
}
