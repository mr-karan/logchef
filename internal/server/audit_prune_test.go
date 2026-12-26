package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/internal/store/sqlite"
	"github.com/mr-karan/logchef/pkg/models"
)

// seedAuditEvents inserts n events that occurred at the given times, oldest
// first, and returns their IDs in that order.
func seedAuditEvents(t *testing.T, db *sqlite.DB, at ...time.Time) []string {
	t.Helper()
	ids := make([]string, len(at))
	for i, occurred := range at {
		id, err := uuid.NewV7()
		if err != nil {
			t.Fatal(err)
		}
		ev := &models.AuditEvent{
			ID:         id.String(),
			OccurredAt: occurred,
			Action:     "setting.update",
			Outcome:    models.AuditOutcomeSuccess,
			ActorType:  models.AuditActorSystem,
			AuthMethod: models.AuditAuthStartup,
		}
		if err := db.InsertAuditEvent(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
		ids[i] = ev.ID
	}
	return ids
}

func remainingAuditIDs(t *testing.T, db *sqlite.DB) []string {
	t.Helper()
	events, err := db.ListAuditEvents(context.Background(), models.AuditFilter{Ascending: true, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, len(events))
	for i := range events {
		ids[i] = events[i].ID
	}
	return ids
}

func TestCleanupPrunesAuditEvents(t *testing.T) {
	now := time.Now().UTC()
	minutesAgo := func(n int) []time.Time {
		at := make([]time.Time, n)
		for i := range at {
			at[i] = now.Add(time.Duration(i-n) * time.Minute)
		}
		return at
	}
	twoDaysAgo := now.Add(-48 * time.Hour)

	for _, tc := range []struct {
		name          string
		retentionDays int
		maxRows       int
		seed          []time.Time
		keepFrom      int // index of the oldest seeded event that must remain
	}{
		{"retention deletes events older than the window", 1, 0,
			append([]time.Time{twoDaysAgo, twoDaysAgo.Add(time.Minute), twoDaysAgo.Add(2 * time.Minute)}, minutesAgo(2)...), 3},
		{"max rows keeps the newest", 0, 10, minutesAgo(25), 15},
		{"zero bounds keep every event", 0, 0,
			append([]time.Time{twoDaysAgo.Add(-365 * 24 * time.Hour), twoDaysAgo}, minutesAgo(23)...), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newServerTestDB(t)
			cfg := testOAuthConfig()
			cfg.Audit.RetentionDays, cfg.Audit.MaxRows = tc.retentionDays, tc.maxRows
			srv := newServerForTest(t, cfg, db, nil)
			ids := seedAuditEvents(t, db, tc.seed...)

			srv.pruneAuditEvents(time.Time{})

			got, want := remainingAuditIDs(t, db), ids[tc.keepFrom:]
			if len(got) != len(want) {
				t.Fatalf("%d events remain, want %d", len(got), len(want))
			}
			for i := range want {
				if got[i] != want[i] {
					t.Fatalf("remaining event %d is %s, want %s: pruning must delete the oldest first", i, got[i], want[i])
				}
			}
		})
	}
}

// scriptedPruneStore answers each audit prune with the next result, then with
// an empty batch.
type scriptedPruneStore struct {
	store.Store
	results []any // int rows deleted, or error
	calls   int
}

func (s *scriptedPruneStore) PruneAuditEvents(context.Context, time.Time, int, int) (int, error) {
	s.calls++
	if len(s.results) == 0 {
		return 0, nil
	}
	next := s.results[0]
	s.results = s.results[1:]
	if err, ok := next.(error); ok {
		return 0, err
	}
	return next.(int), nil
}

// TestAuditPruneCadence: a sweep goes on while batches come back full, the
// next one waits an hour, and a sweep that failed is tried again by the next
// cleanup.
func TestAuditPruneCadence(t *testing.T) {
	db := &scriptedPruneStore{results: []any{auditPruneBatch, auditPruneBatch, 7}}
	srv := &Server{store: db, baseCtx: t.Context(), config: testOAuthConfig(), log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	var last time.Time
	sweep := func(step string, wantCalls int) {
		t.Helper()
		db.calls = 0
		last = srv.pruneAuditEvents(last)
		if db.calls != wantCalls {
			t.Fatalf("%s: %d prune calls, want %d", step, db.calls, wantCalls)
		}
	}

	sweep("first cleanup with a backlog of two full batches", 3)
	for range 11 {
		sweep("cleanup within the hour", 0)
	}
	last = time.Now().Add(-auditPruneInterval)
	db.results = []any{auditPruneBatch, errors.New("database is busy")}
	sweep("sweep that fails after one batch", 2)
	sweep("cleanup after the failed sweep", 1)
	sweep("cleanup after the retried sweep", 0)
}
