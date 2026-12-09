package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/clickhouse"
	"github.com/mr-karan/logchef/internal/core"
	"github.com/mr-karan/logchef/internal/datasource"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/internal/victorialogs"
	"github.com/mr-karan/logchef/pkg/models"
)

// recordingProvider counts the provider entry changes of the provider it
// wraps, and can run a step while a source update is being prepared.
type recordingProvider struct {
	datasource.Provider
	mu            sync.Mutex
	inits         int
	removes       int
	uncancellable bool
	onUpdate      func()
}

func (p *recordingProvider) CacheSourceConnection(ctx context.Context, s *models.Source) error {
	p.mu.Lock()
	p.inits++
	p.uncancellable = ctx.Done() == nil
	p.mu.Unlock()
	return p.Provider.(*victorialogs.Provider).CacheSourceConnection(ctx, s)
}

func (p *recordingProvider) RemoveSource(id models.SourceID) error {
	p.mu.Lock()
	p.removes++
	p.mu.Unlock()
	return p.Provider.RemoveSource(id)
}

func (p *recordingProvider) CheckCandidate(ctx context.Context, s *models.Source) error {
	if checker, ok := p.Provider.(datasource.CandidateChecker); ok {
		return checker.CheckCandidate(ctx, s)
	}
	return nil
}

func (p *recordingProvider) UpdateSource(ctx context.Context, s *models.Source, req *models.UpdateSourceRequest) (*datasource.SourceUpdateResult, error) {
	result, err := p.Provider.UpdateSource(ctx, s, req)
	if p.onUpdate != nil {
		p.onUpdate()
	}
	return result, err
}

func (p *recordingProvider) counts() (inits, removes int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.inits, p.removes
}

// withRecordingVictoriaLogs serves VictoriaLogs sources through rec.
func withRecordingVictoriaLogs(rec *recordingProvider) auditEnvOption {
	return func(s *auditEnvSetup) {
		s.datasources = func(db store.Store) *datasource.Service {
			log := slog.New(slog.NewTextHandler(io.Discard, nil))
			svc := datasource.NewService(db, log)
			svc.Register(datasource.NewClickHouseProvider(clickhouse.NewManager(log), log))
			rec.Provider = victorialogs.NewProvider(log)
			svc.Register(rec)
			return svc
		}
	}
}

// vlBackendServing is a VictoriaLogs stand-in whose health endpoint
// answers; every other path answers 500 while failing is set.
func vlBackendServing(t *testing.T, failing *atomic.Bool) string {
	t.Helper()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" && failing != nil && failing.Load() {
			http.Error(w, "unavailable", http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, `{"values":[]}`)
	}))
	t.Cleanup(backend.Close)
	return backend.URL
}

func createVLSource(t *testing.T, e *auditRouteEnv, baseURL string) *models.Source {
	t.Helper()
	var req models.CreateSourceRequest
	if err := json.Unmarshal([]byte(vlSourceBody("vl", baseURL)), &req); err != nil {
		t.Fatal(err)
	}
	src, err := core.CreateSourceFromRequest(context.Background(), e.s.datasources, &req, nil)
	if err != nil {
		t.Fatal(err)
	}
	return src
}

// A source update or delete changes the provider entry only after its
// commit: while the transaction's audit insert fails the entry is as it
// was, and a rollback leaves it so. A committed reinitializing update
// rebuilds the entry once, on a context the request cannot cancel, and a
// committed delete removes it once.
func TestSourceProviderEntryChangesOnlyAfterCommit(t *testing.T) {
	t.Parallel()
	forEachBackend(t, func(t *testing.T, _ string, db store.Store, _ *sql.DB) {
		rec := &recordingProvider{}
		e, faults := newFaultyAuditEnv(t, db, withRecordingVictoriaLogs(rec))
		src := createVLSource(t, e, vlBackendServing(t, nil))
		path := adminPath("/sources/%d", src.ID)
		inits, removes := rec.counts()
		if inits != 1 || !rec.uncancellable {
			t.Fatalf("create: %d initializations, uncancellable %v; want one on an uncancellable context", inits, rec.uncancellable)
		}
		unchanged := func(when string) {
			if i, r := rec.counts(); i != inits || r != removes {
				t.Errorf("%s: provider entry changed: %d initializations, %d removals; want %d and %d", when, i, r, inits, removes)
			}
		}

		update := fmt.Sprintf(`{"connection":{"base_url":%q}}`, vlBackendServing(t, nil))
		faults.arm(auditFault{tx: true, action: string(audit.SourceUpdate), probe: func() { unchanged("inside the update's transaction") }})
		wantStatus(t, e.do(http.MethodPut, path, update, e.cookie), http.StatusServiceUnavailable)
		unchanged("after the rolled-back update")

		faults.arm(auditFault{tx: true, action: string(audit.SourceDelete), probe: func() { unchanged("inside the delete's transaction") }})
		wantStatus(t, e.do(http.MethodDelete, path, "", e.cookie), http.StatusServiceUnavailable)
		unchanged("after the rolled-back delete")

		faults.disarm()
		rec.uncancellable = false
		wantStatus(t, e.do(http.MethodPut, path, update, e.cookie), http.StatusOK)
		if i, r := rec.counts(); i != inits+1 || r != removes || !rec.uncancellable {
			t.Errorf("committed reinitializing update: %d initializations, %d removals, uncancellable %v; want %d, %d, true", i, r, rec.uncancellable, inits+1, removes)
		}
		wantStatus(t, e.do(http.MethodDelete, path, "", e.cookie), http.StatusOK)
		if i, r := rec.counts(); i != inits+1 || r != removes+1 {
			t.Errorf("committed delete: %d initializations, %d removals; want %d and %d", i, r, inits+1, removes+1)
		}
	})
}

// An update prepared on a snapshot that changed before the write is
// refused, even when the change kept updated_at, which has one-second
// resolution on SQLite.
func TestSourceUpdateRefusesARowChangedInTheSameSecond(t *testing.T) {
	t.Parallel()
	db, raw := backgroundTestStore(t, "sqlite")
	rec := &recordingProvider{}
	e, _ := newFaultyAuditEnv(t, db, withRecordingVictoriaLogs(rec))
	src := createVLSource(t, e, vlBackendServing(t, nil))
	rec.onUpdate = func() {
		if _, err := raw.ExecContext(context.Background(), `UPDATE sources SET description = 'concurrent' WHERE id = ?`, src.ID); err != nil {
			t.Error(err)
		}
	}
	e.reset()
	wantStatus(t, e.do(http.MethodPut, adminPath("/sources/%d", src.ID), `{"description":"mine"}`, e.cookie), http.StatusConflict)
	got, err := db.GetSource(context.Background(), src.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Description != "concurrent" {
		t.Errorf("description = %q, want the concurrent change kept", got.Description)
	}
	for _, ev := range e.events() {
		if ev.Outcome == models.AuditOutcomeSuccess {
			t.Errorf("a refused update stored a success event: %s", ev.Action)
		}
	}
}

// Reading a source's details after its update commits cannot fail the
// update: the request succeeds and the log holds one success event.
func TestSourceUpdateSurvivesAFailedDetailReadAfterCommit(t *testing.T) {
	t.Parallel()
	rec := &recordingProvider{}
	e, _ := newFaultyAuditEnv(t, newServerTestDB(t), withRecordingVictoriaLogs(rec))
	var failing atomic.Bool
	src := createVLSource(t, e, vlBackendServing(t, &failing))
	failing.Store(true)
	e.reset()
	wantStatus(t, e.do(http.MethodPut, adminPath("/sources/%d", src.ID), `{"description":"changed"}`, e.cookie), http.StatusOK)
	if ev := e.only(); ev.Action != string(audit.SourceUpdate) || ev.Outcome != models.AuditOutcomeSuccess {
		t.Errorf("event %s %s, want one source.update success", ev.Action, ev.Outcome)
	}
}
