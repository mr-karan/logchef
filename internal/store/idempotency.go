package store

import (
	"context"
	"time"
)

type IdempotencyKey struct {
	Principal, Action, Key string
}

type IdempotencyRecord struct {
	RequestHash  string
	ReservedAt   time.Time
	Sealed       bool
	Completed    bool
	StatusCode   int
	ResponseBody string
}

// IdempotencyStore uses a fresh reservation ID for each attempt. Only that
// owner can seal, complete or release the key, even after lease expiry.
type IdempotencyStore interface {
	ReserveIdempotencyKey(ctx context.Context, key IdempotencyKey, hash, id string, now, expires time.Time) (bool, error)
	GetIdempotencyKey(ctx context.Context, key IdempotencyKey) (IdempotencyRecord, error)
	SealIdempotencyKey(ctx context.Context, id string, expires time.Time) (bool, error)
	CompleteIdempotencyKey(ctx context.Context, id string, status int, body string, expires time.Time) (bool, error)
	ReleaseIdempotencyKey(ctx context.Context, id string) (bool, error)
	PruneIdempotencyKeys(ctx context.Context, now time.Time) error
}
