package rulepack

import (
	"context"
	"errors"
)

// ErrPackChanged reports that consumption saw a different pack from the one
// prepared for the configuration. A retry can prepare the pack again.
var ErrPackChanged = errors.New("rule pack changed after it was prepared for this configuration; retry")

type expectedDigestKey struct{}

// WithExpectedDigest carries the prepared pack identity to the engine. An
// empty digest leaves prebuilt packs and embedded engine callers unrestricted.
func WithExpectedDigest(ctx context.Context, digest string) context.Context {
	if digest == "" {
		return ctx
	}
	return context.WithValue(ctx, expectedDigestKey{}, digest)
}

// ExpectedDigest is empty when the caller did not bind a pack identity.
func ExpectedDigest(ctx context.Context) string {
	digest, _ := ctx.Value(expectedDigestKey{}).(string)
	return digest
}
