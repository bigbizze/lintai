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
// empty digest leaves the engine's ordinary pack selection unrestricted.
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

type operationPackKey struct{}

// WithOperationPack supplies an isolated, in-memory pack for one operation.
func WithOperationPack(ctx context.Context, data []byte) context.Context {
	data = append([]byte(nil), data...)
	return WithExpectedDigest(context.WithValue(ctx, operationPackKey{}, data), packDigest(data))
}

// OperationPack returns the isolated pack, if this operation has one.
func OperationPack(ctx context.Context) ([]byte, bool) {
	data, ok := ctx.Value(operationPackKey{}).([]byte)
	return data, ok
}
