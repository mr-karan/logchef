package alerts

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/datasource"
	"github.com/mr-karan/logchef/internal/jobs"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

// errInterrupted is a driver's own error for a cancelled statement. It does
// not wrap the context's error.
var errInterrupted = errors.New("interrupted")

// slotStall makes the first evaluation of one rule stay in one stage for
// longer than SlowAfter.
type slotStall struct {
	stage string
	used  atomic.Bool
	began chan struct{}
}

// at blocks the first caller in the named stage until its context ends or
// SlowAfter is long past.
func (s *slotStall) at(ctx context.Context, stage string) error {
	if stage != s.stage || s.used.Swap(true) {
		return nil
	}
	close(s.began)
	select {
	case <-ctx.Done():
		return errInterrupted
	case <-time.After(time.Second):
		return nil
	}
}

// slotStore stalls the reads and the commit of the rule named by id.
type slotStore struct {
	store.Store
	stall *slotStall
	id    models.AlertID
}

func (s *slotStore) GetAlert(ctx context.Context, id models.AlertID) (*models.Alert, error) {
	if id == s.id {
		if err := s.stall.at(ctx, "load"); err != nil {
			return nil, err
		}
	}
	return s.Store.GetAlert(ctx, id)
}

func (s *slotStore) ListAlertInstances(ctx context.Context, id models.AlertID) ([]*models.AlertInstance, error) {
	if err := s.stall.at(ctx, "plan"); err != nil {
		return nil, err
	}
	return s.Store.ListAlertInstances(ctx, id)
}

func (s *slotStore) WithTx(ctx context.Context, fn func(store.StoreOps) error) error {
	return s.Store.WithTx(ctx, func(tx store.StoreOps) error {
		if err := fn(tx); err != nil {
			return err
		}
		// The commit itself fails when ctx has ended.
		_ = s.stall.at(ctx, "commit")
		return nil
	})
}

// slotProvider answers above the threshold. The occupant's query blocks until
// release is closed.
type slotProvider struct {
	datasource.Provider
	stall    *slotStall
	occupant string
	entered  chan struct{}
	release  chan struct{}
}

func (*slotProvider) Type() models.SourceType { return models.SourceTypeClickHouse }

func (p *slotProvider) EvaluateAlert(ctx context.Context, _ *models.Source, req datasource.AlertQueryRequest) (*models.QueryResult, error) {
	if req.Query == p.occupant {
		close(p.entered)
		<-p.release
	} else if err := p.stall.at(ctx, "query"); err != nil {
		return nil, err
	}
	return &models.QueryResult{
		Columns: []models.ColumnInfo{{Name: "value", Type: "UInt64"}},
		Logs:    []map[string]any{{"value": uint64(12)}},
	}, nil
}

// TestOutrunSlotLosesNoTick: an evaluation reaches SlowAfter while the slow
// lane is full, in each of its stages. Either it finishes and commits, or its
// tick stays due with nothing written and runs later. It never records an
// error, and the rule fires once.
func TestOutrunSlotLosesNoTick(t *testing.T) {
	for name, opener := range replicaOpeners() {
		for _, stage := range []string{"load", "query", "plan", "commit"} {
			t.Run(name+"/"+stage, func(t *testing.T) {
				db, logger, ctx := opener(t)(), slog.New(slog.NewTextHandler(io.Discard, nil)), t.Context()
				alert := createManagerTestAlert(t, db)
				occupant := *alert
				occupant.ID, occupant.Name, occupant.Query = 0, "occupant", "SELECT sleep(3600)"
				if err := db.CreateAlert(ctx, &occupant); err != nil {
					t.Fatal(err)
				}

				stall := &slotStall{stage: stage, began: make(chan struct{})}
				provider := &slotProvider{stall: stall, occupant: occupant.Query, entered: make(chan struct{}), release: make(chan struct{})}
				sources := datasource.NewService(db, logger)
				sources.Register(provider)
				m := NewManager(Options{
					DB: &slotStore{Store: db, stall: stall, id: alert.ID}, Datasources: sources, Logger: logger,
					Config: config.AlertsConfig{MaxConcurrentEvaluations: 1, HistoryLimit: 100},
				})
				kind := m.EvaluationKind()
				kind.SlowAfter = 200 * time.Millisecond
				runner := jobs.New(jobs.Options{Store: db, Logger: logger, PollInterval: 20 * time.Millisecond})
				runner.Register(kind)
				upsertEvaluationJob(t, db, &occupant)
				runner.Start(ctx)
				defer func() { _ = runner.Stop(context.Background()) }()
				<-provider.entered

				// With one slot per lane, this rule starts once the occupant
				// has moved to the slow lane and filled it.
				upsertEvaluationJob(t, db, alert)
				key := evaluationJobKey(alert.ID)
				getJob := func() *models.ScheduledJob {
					t.Helper()
					job, err := db.GetJob(ctx, string(EvaluateKind), key)
					if err != nil {
						t.Fatal(err)
					}
					return job
				}
				waitFinished := func(what string, done func(*models.ScheduledJob) bool) *models.ScheduledJob {
					t.Helper()
					for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
						if job := getJob(); job.LastFinishedAt != nil && job.LeaseOwner == "" && done(job) {
							return job
						} else if time.Now().After(deadline) {
							t.Fatalf("%s: job = %+v", what, job)
						}
					}
				}
				history := func() []*models.AlertHistoryEntry {
					t.Helper()
					rows, err := db.ListAlertHistory(ctx, alert.ID, 10)
					if err != nil {
						t.Fatal(err)
					}
					return rows
				}
				due := getJob().NextRunAt
				job := waitFinished("first run", func(*models.ScheduledJob) bool { return true })
				if !stall.used.Load() {
					t.Fatalf("the run did not reach the %s stage", stage)
				}
				rows := history()
				if job.NextRunAt.Equal(due) {
					if len(rows) != 0 || job.LastStatus != "lost" {
						t.Errorf("tick handed back with status %q and history %+v; want lost and nothing written", job.LastStatus, rows)
					}
				} else if len(rows) != 1 || rows[0].Status != models.AlertStatusTriggered || job.LastStatus != "ok" {
					t.Errorf("tick used up with status %q and history %+v; want ok and one firing", job.LastStatus, rows)
				}

				close(provider.release)
				waitFinished("tick run to its end", func(job *models.ScheduledJob) bool { return !job.NextRunAt.Equal(due) })
				if rows := history(); len(rows) != 1 || rows[0].Status != models.AlertStatusTriggered {
					t.Errorf("history = %+v, want one firing and no error", rows)
				}
			})
		}
	}
}

// TestShutdownDuringCommitKeepsTheTick: a shutdown that cuts the commit short
// hands the tick to another process instead of using it up.
func TestShutdownDuringCommitKeepsTheTick(t *testing.T) {
	for name, opener := range replicaOpeners() {
		t.Run(name, func(t *testing.T) {
			db, logger, ctx := opener(t)(), slog.New(slog.NewTextHandler(io.Discard, nil)), t.Context()
			alert := createManagerTestAlert(t, db)
			upsertEvaluationJob(t, db, alert)
			key := evaluationJobKey(alert.ID)
			before, err := db.GetJob(ctx, string(EvaluateKind), key)
			if err != nil {
				t.Fatal(err)
			}
			stall := &slotStall{stage: "commit", began: make(chan struct{})}
			sources := datasource.NewService(db, logger)
			sources.Register(&hookedProvider{})
			m := NewManager(Options{
				DB: &slotStore{Store: db, stall: stall}, Datasources: sources, Logger: logger,
				Config: config.AlertsConfig{MaxConcurrentEvaluations: 1, HistoryLimit: 100},
			})
			runner := jobs.New(jobs.Options{Store: db, Logger: logger, PollInterval: 20 * time.Millisecond})
			runner.Register(m.EvaluationKind())
			// Stop would first wait for the claim loop, which on SQLite can wait
			// for this commit. Ending the runner's context cuts the commit.
			runCtx, shutdown := context.WithCancel(ctx)
			defer shutdown()
			runner.Start(runCtx)
			<-stall.began
			shutdown()
			if err := runner.Stop(ctx); err != nil {
				t.Fatal(err)
			}
			job, err := db.GetJob(ctx, string(EvaluateKind), key)
			if err != nil {
				t.Fatal(err)
			}
			if !job.NextRunAt.Equal(before.NextRunAt) || job.LeaseOwner != "" || job.LastStatus != "" {
				t.Errorf("job after shutdown = %+v, want the tick still due", job)
			}
			if rows, err := db.ListAlertHistory(ctx, alert.ID, 10); err != nil || len(rows) != 0 {
				t.Errorf("history = %+v, %v; want none", rows, err)
			}
		})
	}
}
