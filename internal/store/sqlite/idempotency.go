package sqlite

import (
	"context"
	"fmt"
	"time"

	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/internal/store/sqlite/sqlc"
)

func (db *DB) ReserveIdempotencyKey(ctx context.Context, key store.IdempotencyKey, hash, id string, now, expires time.Time) (bool, error) {
	n, err := db.writeQueries.ReserveIdempotencyKey(ctx, sqlc.ReserveIdempotencyKeyParams{
		PrincipalKey: key.Principal, ActionID: key.Action, IdempotencyKey: key.Key,
		RequestHash: hash, ReservationID: id, ReservedAt: now.UnixMilli(), ExpiresAt: expires.UnixMilli(),
	})
	return n == 1, err
}

func (db *DB) GetIdempotencyKey(ctx context.Context, key store.IdempotencyKey) (store.IdempotencyRecord, error) {
	row, err := db.readQueries.GetIdempotencyKey(ctx, sqlc.GetIdempotencyKeyParams{
		PrincipalKey: key.Principal, ActionID: key.Action, IdempotencyKey: key.Key,
	})
	if err != nil {
		return store.IdempotencyRecord{}, translateNotFound(err)
	}
	return store.IdempotencyRecord{
		RequestHash: row.RequestHash, ReservedAt: time.UnixMilli(row.ReservedAt),
		Sealed: row.Sealed, Completed: row.State == "completed", StatusCode: int(row.StatusCode), ResponseBody: row.ResponseBody,
	}, nil
}

func (db *DB) SealIdempotencyKey(ctx context.Context, id string, expires time.Time) (bool, error) {
	n, err := db.writeQueries.SealIdempotencyKey(ctx, sqlc.SealIdempotencyKeyParams{ReservationID: id, ExpiresAt: expires.UnixMilli()})
	return n == 1, err
}

func (db *DB) CompleteIdempotencyKey(ctx context.Context, id string, status int, body string, expires time.Time) (bool, error) {
	if status < 100 || status > 599 {
		return false, fmt.Errorf("invalid idempotency response status %d", status)
	}
	n, err := db.writeQueries.CompleteIdempotencyKey(ctx, sqlc.CompleteIdempotencyKeyParams{
		ReservationID: id, StatusCode: int64(status), ResponseBody: body, ExpiresAt: expires.UnixMilli(),
	})
	return n == 1, err
}

func (db *DB) ReleaseIdempotencyKey(ctx context.Context, id string) (bool, error) {
	n, err := db.writeQueries.ReleaseIdempotencyKey(ctx, id)
	return n == 1, err
}

func (db *DB) PruneIdempotencyKeys(ctx context.Context, now time.Time) error {
	return db.writeQueries.PruneIdempotencyKeys(ctx, now.UnixMilli())
}
