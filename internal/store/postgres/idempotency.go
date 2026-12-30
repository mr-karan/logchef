package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/internal/store/postgres/sqlc"
)

func (s *Store) ReserveIdempotencyKey(ctx context.Context, key store.IdempotencyKey, hash, id string, now, expires time.Time) (bool, error) {
	n, err := s.q.ReserveIdempotencyKey(ctx, sqlc.ReserveIdempotencyKeyParams{
		PrincipalKey: key.Principal, ActionID: key.Action, IdempotencyKey: key.Key,
		RequestHash: hash, ReservationID: id, ReservedAt: now.UnixMilli(), ExpiresAt: expires.UnixMilli(),
	})
	return n == 1, err
}

func (s *Store) GetIdempotencyKey(ctx context.Context, key store.IdempotencyKey) (store.IdempotencyRecord, error) {
	row, err := s.q.GetIdempotencyKey(ctx, sqlc.GetIdempotencyKeyParams{
		PrincipalKey: key.Principal, ActionID: key.Action, IdempotencyKey: key.Key,
	})
	if err != nil {
		return store.IdempotencyRecord{}, translateNotFoundErr(err)
	}
	return store.IdempotencyRecord{
		RequestHash: row.RequestHash, ReservedAt: time.UnixMilli(row.ReservedAt),
		Sealed: row.Sealed, Completed: row.State == "completed", StatusCode: int(row.StatusCode), ResponseBody: row.ResponseBody,
	}, nil
}

func (s *Store) SealIdempotencyKey(ctx context.Context, id string, expires time.Time) (bool, error) {
	n, err := s.q.SealIdempotencyKey(ctx, sqlc.SealIdempotencyKeyParams{ReservationID: id, ExpiresAt: expires.UnixMilli()})
	return n == 1, err
}

func (s *Store) CompleteIdempotencyKey(ctx context.Context, id string, status int, body string, expires time.Time) (bool, error) {
	if status < 100 || status > 599 {
		return false, fmt.Errorf("invalid idempotency response status %d", status)
	}
	n, err := s.q.CompleteIdempotencyKey(ctx, sqlc.CompleteIdempotencyKeyParams{
		ReservationID: id, StatusCode: int32(status), ResponseBody: body, ExpiresAt: expires.UnixMilli(),
	})
	return n == 1, err
}

func (s *Store) ReleaseIdempotencyKey(ctx context.Context, id string) (bool, error) {
	n, err := s.q.ReleaseIdempotencyKey(ctx, id)
	return n == 1, err
}

func (s *Store) PruneIdempotencyKeys(ctx context.Context, now time.Time) error {
	return s.q.PruneIdempotencyKeys(ctx, now.UnixMilli())
}
