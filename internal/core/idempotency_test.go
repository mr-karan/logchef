package core

import (
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/core/access"
	"github.com/mr-karan/logchef/internal/oauth"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/internal/store/postgres"
	"github.com/mr-karan/logchef/internal/store/postgres/postgrestest"
	"github.com/mr-karan/logchef/pkg/models"
)

func TestIdempotency(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { testIdempotency(t, newTestDB(t)) })
	t.Run("postgres", func(t *testing.T) {
		db, err := postgres.New(t.Context(), postgres.Options{Logger: discardLogger(), Config: config.PostgresConfig{DSN: postgrestest.DSN(t)}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		testIdempotency(t, db)
	})
}

func testIdempotency(t *testing.T, db store.Store) {
	user := &models.User{ID: 1}
	req := IdempotencyRequest{Principal: access.SessionPrincipal(user), Action: oauth.ActionReportRun, Key: "run", Target: "/reports/42/run", Input: []byte(`{"recipients":"me","n":9007199254740992}`)}
	t.Run("concurrent", func(t *testing.T) { testConcurrentIdempotency(t, db, req) })
	t.Run("crash", func(t *testing.T) { testIdempotencyCrash(t, db, req) })
	t.Run("prune", func(t *testing.T) {
		req.Key = "completed"
		ctx := t.Context()
		now := time.Now()
		execute := func(r *Reservation) (IdempotencyResult, error) {
			return IdempotencyResult{StatusCode: http.StatusCreated, Body: "{}"}, r.Seal(ctx, db)
		}
		if _, _, err := DoIdempotent(ctx, db, req, execute); err != nil {
			t.Fatal(err)
		}
		if err := db.PruneIdempotencyKeys(ctx, now.Add(23*time.Hour)); err != nil {
			t.Fatal(err)
		}
		if _, replayed, err := DoIdempotent(ctx, db, req, execute); err != nil || !replayed {
			t.Fatalf("pruned too soon: %v %v", replayed, err)
		}
		if err := db.PruneIdempotencyKeys(ctx, now.Add(25*time.Hour)); err != nil {
			t.Fatal(err)
		}
		mustReserve(t, db, req, now)
	})
	t.Run("panic", func(t *testing.T) {
		req.Key = "panic"
		func() {
			defer func() {
				if recover() != "stop" {
					t.Fatal("handler panic was swallowed")
				}
			}()
			_, _, _ = DoIdempotent(t.Context(), db, req, func(*Reservation) (IdempotencyResult, error) { panic("stop") })
		}()
		mustReserve(t, db, req, time.Now())
	})
	t.Run("rollback", func(t *testing.T) { testIdempotencyRollback(t, db, req) })
	t.Run("isolation", func(t *testing.T) {
		req.Key = "isolation"
		mustReserve(t, db, req, time.Now())
		for _, p := range []access.Principal{
			access.SessionPrincipal(&models.User{ID: 2}),
			access.APITokenPrincipal(user, &models.APIToken{ID: 1}),
			access.APITokenPrincipal(user, &models.APIToken{ID: 2}),
			access.OAuthPrincipal(user, 1, "client", nil),
			access.OAuthPrincipal(user, 2, "client", nil),
		} {
			other := req
			other.Principal = p
			mustReserve(t, db, other, time.Now())
		}
		other := req
		other.Action = "alert.create"
		mustReserve(t, db, other, time.Now())
	})
}

func testConcurrentIdempotency(t *testing.T, db store.Store, req IdempotencyRequest) {
	ctx := t.Context()
	var calls atomic.Int32
	start := make(chan struct{})
	release := make(chan struct{})
	const workers = 8
	results := make(chan error, workers)
	success := IdempotencyResult{StatusCode: http.StatusAccepted, Body: `{"id":42}`}
	run := func(r *Reservation) (IdempotencyResult, error) {
		if calls.Add(1) != 1 {
			return IdempotencyResult{}, errors.New("duplicate executed")
		}
		if err := r.Seal(ctx, db); err != nil {
			return IdempotencyResult{}, err
		}
		<-release
		return success, nil
	}
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			<-start
			_, _, err := DoIdempotent(ctx, db, req, run)
			results <- err
		})
	}
	close(start)
	for range workers - 1 {
		if err := <-results; !errors.Is(err, ErrIdempotencyInProgress) {
			t.Errorf("duplicate: %v", err)
		}
	}
	close(release)
	wg.Wait()
	if err := <-results; err != nil {
		t.Fatal(err)
	}
	req.Input = []byte(`{ "n":9007199254740992, "recipients":"me" }`)
	got, replay, err := DoIdempotent(ctx, db, req, run)
	if err != nil || !replay || got != success {
		t.Fatalf("replay: %+v %v %v", got, replay, err)
	}
	changed := req
	changed.Input = []byte(`{"n":9007199254740993,"recipients":"me"}`)
	if _, _, err := DoIdempotent(ctx, db, changed, run); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("body mismatch: %v", err)
	}
	req.Target = "/reports/43/run"
	if _, _, err := DoIdempotent(ctx, db, req, run); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("target mismatch: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("sent %d times", calls.Load())
	}
}

func mustReserve(t *testing.T, db store.Store, req IdempotencyRequest, now time.Time) *Reservation {
	t.Helper()
	r, _, err := reserveIdempotency(t.Context(), db, req, now)
	if err != nil || r == nil {
		t.Fatalf("reserve %q: %v", req.Key, err)
	}
	return r
}

func testIdempotencyCrash(t *testing.T, db store.Store, req IdempotencyRequest) {
	ctx := t.Context()
	req.Key = "crash"
	now := time.Now()
	abandoned := mustReserve(t, db, req, now.Add(-3*time.Minute))
	recovered := mustReserve(t, db, req, now)
	if err := abandoned.Seal(ctx, db); !errors.Is(err, ErrIdempotencyUnknown) {
		t.Fatalf("stale owner could send: %v", err)
	}
	if err := recovered.Seal(ctx, db); err != nil {
		t.Fatal(err)
	}
	// A crash after dispatch must not allow another send.
	if err := db.PruneIdempotencyKeys(ctx, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := reserveIdempotency(ctx, db, req, now.Add(time.Hour)); !errors.Is(err, ErrIdempotencyUnknown) {
		t.Fatalf("lost send result: %v", err)
	}
	if err := db.PruneIdempotencyKeys(ctx, now.Add(25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	mustReserve(t, db, req, now)
}

func testIdempotencyRollback(t *testing.T, db store.Store, req IdempotencyRequest) {
	ctx := t.Context()
	req.Key = "rollback"
	failure := errors.New("transaction failed")
	_, _, err := DoIdempotent(ctx, db, req, func(r *Reservation) (IdempotencyResult, error) {
		return IdempotencyResult{}, db.WithTx(ctx, func(tx store.StoreOps) error {
			if err := r.Seal(ctx, tx); err != nil {
				return err
			}
			return failure
		})
	})
	if !errors.Is(err, failure) {
		t.Fatal(err)
	}
	send := func(r *Reservation) (IdempotencyResult, error) {
		return IdempotencyResult{StatusCode: http.StatusBadGateway, Body: "provider details", ConfirmedFailure: true}, r.Seal(ctx, db)
	}
	if _, replay, err := DoIdempotent(ctx, db, req, send); err != nil || replay {
		t.Fatalf("retry after rollback: %v %v", err, replay)
	}
	result, replay, err := DoIdempotent(ctx, db, req, send)
	if err != nil || !replay || result.StatusCode != http.StatusBadGateway || result.Body != "" {
		t.Fatalf("post-send failure: %+v %v %v", result, replay, err)
	}
}
