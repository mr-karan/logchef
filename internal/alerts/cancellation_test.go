package alerts

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mr-karan/logchef/internal/clickhouse"
	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/datasource"
	"github.com/mr-karan/logchef/internal/jobs"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/internal/store/postgres"
	"github.com/mr-karan/logchef/internal/store/postgres/postgrestest"
	"github.com/mr-karan/logchef/internal/store/sqlite"
	"github.com/mr-karan/logchef/internal/store/sqlite/sqlitetest"
	"github.com/mr-karan/logchef/pkg/models"
)

type evaluationStartedHook struct {
	started chan struct{}
	once    sync.Once
}

func (h *evaluationStartedHook) BeforeQuery(ctx context.Context, query string) (context.Context, error) {
	if query == "SELECT sleep(3)" {
		h.once.Do(func() { close(h.started) })
	}
	return ctx, nil
}

func (*evaluationStartedHook) AfterQuery(context.Context, string, error, time.Duration) {}

func TestLiveEvaluationCancellationHistory(t *testing.T) {
	addr := os.Getenv("LOGCHEF_TEST_CLICKHOUSE_ADDR")
	if addr == "" {
		t.Skip("LOGCHEF_TEST_CLICKHOUSE_ADDR not set")
	}
	for _, backend := range []string{"sqlite", "postgres"} {
		for _, outcome := range []string{"shutdown", "timeout"} {
			t.Run(backend+"/"+outcome, func(t *testing.T) {
				ctx := context.Background()
				logPath := filepath.Join(t.TempDir(), "evaluation.log")
				output, err := os.Create(logPath)
				if err != nil {
					t.Fatal(err)
				}
				defer output.Close()
				log := slog.New(slog.NewTextHandler(output, &slog.HandlerOptions{Level: slog.LevelDebug}))
				var db store.Store
				if backend == "sqlite" {
					db, err = sqlite.New(ctx, sqlite.Options{Logger: log, Config: config.SQLiteConfig{Path: sqlitetest.Path(t)}})
				} else {
					dsn := postgrestest.DSN(t)
					db, err = postgres.New(ctx, postgres.Options{Logger: log, Config: config.PostgresConfig{DSN: dsn}})
				}
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				source := &models.Source{Name: uuid.NewString(), MetaTSField: "event_time", Connection: models.ConnectionInfo{Host: addr, Username: "default", Database: "system", TableName: "query_log"}}
				if err := source.SyncConnectionConfig(); err != nil {
					t.Fatal(err)
				}
				if err := db.CreateSource(ctx, source); err != nil {
					t.Fatal(err)
				}
				defer db.DeleteSource(ctx, source.ID)
				alert := &models.Alert{SourceID: source.ID, Name: "slow", QueryLanguage: models.QueryLanguageClickHouseSQL, EditorMode: models.AlertEditorModeNative, Query: "SELECT sleep(3)", LookbackSeconds: 60, ThresholdOperator: models.AlertThresholdGreaterThan, FrequencySeconds: 60, Severity: models.AlertSeverityWarning, IsActive: true, LastState: models.AlertStateResolved}
				if err := db.CreateAlert(ctx, alert); err != nil {
					t.Fatal(err)
				}
				defer db.DeleteAlert(ctx, alert.ID)
				hook := &evaluationStartedHook{started: make(chan struct{})}
				ch := clickhouse.NewManager(log, hook)
				defer ch.Close()
				if err := ch.AddSource(ctx, source); err != nil {
					t.Fatal(err)
				}
				client, err := ch.GetConnection(source.ID)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := client.Query(ctx, "SELECT 1"); err != nil {
					t.Fatal(err)
				}
				ds := datasource.NewService(db, log)
				ds.Register(datasource.NewClickHouseProvider(ch, log))
				manager := NewManager(Options{Logger: log, DB: db, Datasources: ds, Config: config.AlertsConfig{Enabled: true, MaxConcurrentEvaluations: 1, HistoryLimit: 10}})
				spec := EvaluationJob(alert)
				if err := db.WithTx(ctx, func(tx store.StoreOps) error { return jobs.Upsert(ctx, tx, spec) }); err != nil {
					t.Fatal(err)
				}
				kind := manager.EvaluationKind()
				if outcome == "timeout" {
					kind.Timeout = 200 * time.Millisecond
				}
				runner := jobs.New(jobs.Options{Store: db, Logger: log, PollInterval: 20 * time.Millisecond})
				runner.Register(kind)
				stop := func() {
					if err := runner.Stop(ctx); err != nil {
						t.Error(err)
					}
				}
				runner.Start(ctx)
				defer stop()
				select {
				case <-hook.started:
				case <-time.After(5 * time.Second):
					t.Fatal("live evaluation did not start")
				}
				if outcome == "timeout" {
					// Stop as soon as the evaluation has recorded its timeout,
					// possibly before the runner records the run: shutdown
					// must not hand a timed-out run to another replica.
					waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
					defer cancel()
					ticker := time.NewTicker(10 * time.Millisecond)
					defer ticker.Stop()
					for {
						history, err := db.ListAlertHistory(waitCtx, alert.ID, 1)
						if err != nil {
							t.Fatalf("read alert history: %v", err)
						}
						if len(history) > 0 {
							break
						}
						select {
						case <-ticker.C:
						case <-waitCtx.Done():
							t.Fatal("evaluation did not record its timeout")
						}
					}
				} else {
					time.Sleep(100 * time.Millisecond)
				}
				stop()
				history, err := db.ListAlertHistory(ctx, alert.ID, 10)
				if err != nil {
					t.Fatal(err)
				}
				data, err := os.ReadFile(logPath)
				if err != nil {
					t.Fatal(err)
				}
				logs := string(data)
				job, err := db.GetJob(ctx, string(spec.Kind), spec.Key)
				if err != nil {
					t.Fatal(err)
				}
				if outcome == "shutdown" {
					if job.LastStatus != "" || job.LeaseOwner != "" {
						t.Errorf("shutdown recorded the run: status %q, owner %q; want it handed back", job.LastStatus, job.LeaseOwner)
					}
					if len(history) != 0 {
						t.Errorf("shutdown wrote %d history rows", len(history))
					}
					if strings.Contains(logs, "level=ERROR") {
						t.Errorf("shutdown logged errors:\n%s", logs)
					}
				} else {
					if job.LastStatus != "error" || job.LeaseOwner != "" {
						t.Errorf("timed-out run: status %q, owner %q; want error and no lease", job.LastStatus, job.LeaseOwner)
					}
					if len(history) != 1 || history[0].Status != models.AlertStatusError || !strings.Contains(history[0].Message, "deadline exceeded") {
						t.Errorf("timeout history = %+v", history)
					}
					if !strings.Contains(logs, "level=ERROR msg=\"job failed\"") {
						t.Errorf("timeout missing error log:\n%s", logs)
					}
				}
			})
		}
	}
}
