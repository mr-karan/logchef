package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/mr-karan/logchef/internal/core/access"
	"github.com/mr-karan/logchef/internal/oauth"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

const (
	reservationLease = 2 * time.Minute
	replayRetention  = 24 * time.Hour
)

var (
	ErrInvalidIdempotencyKey = errors.New("idempotency key must contain 1 to 128 printable ASCII characters")
	ErrIdempotencyConflict   = errors.New("idempotency key already used for a different request")
	ErrIdempotencyInProgress = errors.New("request is still in progress")
	ErrIdempotencyUnknown    = errors.New("request may have completed; check the result before trying a new key")
)

// IdempotencyRequest binds a key to one credential and S2 action. Target
// distinguishes resource IDs and options outside the JSON body.
type IdempotencyRequest struct {
	Principal access.Principal
	Action    oauth.ActionID
	Key       string
	Target    string
	Input     []byte
}

type IdempotencyResult struct {
	StatusCode int
	Body       string
	// ConfirmedFailure permits replay of a known send failure after sealing.
	// An error building a response says nothing about the committed effect.
	ConfirmedFailure bool
	// RecordErr says that the outcome could not be stored. The result itself
	// is good. A retry gets ErrIdempotencyUnknown and never runs again.
	RecordErr error
}

type Reservation struct {
	id     string
	sealed bool
}

// Seal must succeed in the transaction that creates the object, or immediately
// before a non-transactional send. A stale owner cannot commit after takeover.
// Once sealed, a crash or a missing response must never cause re-execution.
func (r *Reservation) Seal(ctx context.Context, db store.IdempotencyStore) error {
	ok, err := db.SealIdempotencyKey(ctx, r.id, time.Now().Add(replayRetention))
	if err != nil {
		return err
	}
	if !ok {
		return ErrIdempotencyUnknown
	}
	r.sealed = true
	return nil
}

// DoIdempotent calls run only for the owner. The bool reports a replay.
// run must Seal before any effect and return only a replay-safe result.
// A failed request releases only an unsealed key. A confirmed send failure
// replays its status without retaining provider errors or other sensitive text.
func DoIdempotent(ctx context.Context, db store.IdempotencyStore, req IdempotencyRequest, run func(*Reservation) (IdempotencyResult, error)) (IdempotencyResult, bool, error) {
	r, prior, err := reserveIdempotency(ctx, db, req, time.Now())
	if err != nil || r == nil {
		return prior, err == nil, err
	}
	defer func() {
		if v := recover(); v != nil {
			finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			// The store only releases unsealed reservations owned by this attempt.
			_, _ = db.ReleaseIdempotencyKey(finish, r.id)
			panic(v)
		}
	}()
	result, runErr := run(r)
	// The client may have timed out while the write committed.
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if runErr != nil || result.StatusCode >= 400 {
		released, err := db.ReleaseIdempotencyKey(finish, r.id)
		if err != nil && r.sealed {
			return IdempotencyResult{}, false, ErrIdempotencyUnknown
		}
		// An unsealed key that was not released expires with its lease.
		if released || err != nil {
			result.RecordErr = err
			return result, false, runErr
		}
		if runErr != nil || !result.ConfirmedFailure {
			return IdempotencyResult{}, false, ErrIdempotencyUnknown
		}
		result.Body = ""
	}
	ok, err := db.CompleteIdempotencyKey(finish, r.id, result.StatusCode, result.Body, time.Now().Add(replayRetention))
	if err == nil && !ok {
		err = ErrIdempotencyUnknown
	}
	// The write is committed or sent. Failing here would hide it from the
	// caller, along with a secret that is shown only once.
	result.RecordErr = err
	return result, false, nil
}

func reserveIdempotency(ctx context.Context, db store.IdempotencyStore, req IdempotencyRequest, now time.Time) (*Reservation, IdempotencyResult, error) {
	var empty IdempotencyResult
	key, err := req.storeKey()
	if err != nil {
		return nil, empty, err
	}
	hash := req.hash()
	r := &Reservation{id: uuid.NewString()}
	for {
		ok, err := db.ReserveIdempotencyKey(ctx, key, hash, r.id, now, now.Add(reservationLease))
		if err != nil {
			return nil, empty, err
		}
		if ok {
			return r, empty, nil
		}
		prior, err := db.GetIdempotencyKey(ctx, key)
		switch {
		case errors.Is(err, models.ErrNotFound):
			// A pre-commit failure released the key between the insert and select.
			continue
		case err != nil:
			return nil, empty, err
		case prior.RequestHash != hash:
			return nil, empty, ErrIdempotencyConflict
		case prior.Completed:
			return nil, IdempotencyResult{StatusCode: prior.StatusCode, Body: prior.ResponseBody, ConfirmedFailure: prior.StatusCode >= 400}, nil
		case prior.Sealed && !now.Before(prior.ReservedAt.Add(reservationLease)):
			return nil, empty, ErrIdempotencyUnknown
		default:
			return nil, empty, ErrIdempotencyInProgress
		}
	}
}

func (req IdempotencyRequest) storeKey() (store.IdempotencyKey, error) {
	var key store.IdempotencyKey
	if len(req.Key) == 0 || len(req.Key) > 128 {
		return key, ErrInvalidIdempotencyKey
	}
	for _, ch := range req.Key {
		if ch < ' ' || ch > '~' {
			return key, ErrInvalidIdempotencyKey
		}
	}
	p := req.Principal
	if p.User == nil || p.User.ID <= 0 || req.Action == "" {
		return key, errors.New("missing idempotency principal or action")
	}
	switch {
	case p.Method == access.AuthSession:
		key.Principal = fmt.Sprintf("user:%d", p.User.ID)
	case p.Method == access.AuthAPIToken && p.TokenID > 0:
		key.Principal = fmt.Sprintf("user:%d:token:%d", p.User.ID, p.TokenID)
	case p.Method == access.AuthOAuth && p.GrantID > 0:
		key.Principal = fmt.Sprintf("user:%d:grant:%d", p.User.ID, p.GrantID)
	default:
		return key, errors.New("missing idempotency credential")
	}
	key.Action, key.Key = string(req.Action), req.Key
	return key, nil
}

func (req IdempotencyRequest) hash() string {
	input := req.Input
	// Map keys sort on marshal. Preserve integers beyond float64 precision.
	if json.Valid(input) {
		dec := json.NewDecoder(bytes.NewReader(input))
		dec.UseNumber()
		var v any
		if dec.Decode(&v) == nil {
			if canonical, err := json.Marshal(v); err == nil {
				input = canonical
			}
		}
	}
	h := sha256.New()
	fmt.Fprintf(h, "%d:%s", len(req.Target), req.Target)
	h.Write(input)
	return fmt.Sprintf("%x", h.Sum(nil))
}
