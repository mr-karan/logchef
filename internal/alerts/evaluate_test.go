package alerts

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/datasource"
	"github.com/mr-karan/logchef/internal/jobs"
	"github.com/mr-karan/logchef/internal/notify"
	"github.com/mr-karan/logchef/pkg/models"
)

type hookedProvider struct {
	datasource.Provider
	duringQuery func()
	err         error
}

func (*hookedProvider) Type() models.SourceType { return models.SourceTypeClickHouse }

func (p *hookedProvider) EvaluateAlert(context.Context, *models.Source, datasource.AlertQueryRequest) (*models.QueryResult, error) {
	if p.duringQuery != nil {
		p.duringQuery()
	}
	if p.err != nil {
		return nil, p.err
	}
	return &models.QueryResult{
		Columns: []models.ColumnInfo{{Name: "value", Type: "UInt64"}},
		Logs:    []map[string]any{{"value": uint64(12)}},
	}, nil
}

// TestEditDuringEvaluationDiscardsResult: an edit advances eval_seq, so an
// evaluation of the rule as loaded before the edit writes no history, no
// instance and sends nothing. A freshly loaded rule fires normally.
func TestEditDuringEvaluationDiscardsResult(t *testing.T) {
	db, alert, logger := newManagerTestAlert(t)
	ctx := t.Context()
	provider := &hookedProvider{duringQuery: func() {
		if err := db.UpdateAlert(ctx, alert); err != nil {
			t.Fatal(err)
		}
	}}
	sources := datasource.NewService(db, logger)
	sources.Register(provider)
	queue := recordQueue(t, db, alert)
	sends := 0
	m := NewManager(Options{DB: db, Datasources: sources, Logger: logger, Config: config.AlertsConfig{HistoryLimit: 100}})

	if err := m.evaluateAlert(ctx, alert, time.Now()); err != nil {
		t.Fatal(err)
	}
	sends += len(queue.take())
	history, err := db.ListAlertHistory(ctx, alert.ID, 10)
	if err != nil || len(history) != 0 || sends != 0 {
		t.Fatalf("after a concurrent edit: history %d, sends %d, %v; want none", len(history), sends, err)
	}
	if instances, err := db.ListAlertInstances(ctx, alert.ID); err != nil || len(instances) != 0 {
		t.Fatalf("instances after a concurrent edit = %+v, %v; want none", instances, err)
	}

	// A rule loaded before an edit is stale even if the edit lands before its
	// evaluation starts.
	provider.duringQuery = nil
	if err := db.UpdateAlert(ctx, alert); err != nil {
		t.Fatal(err)
	}
	if err := m.evaluateAlert(ctx, alert, time.Now()); err != nil {
		t.Fatal(err)
	}
	sends += len(queue.take())
	if history, err := db.ListAlertHistory(ctx, alert.ID, 10); err != nil || len(history) != 0 || sends != 0 {
		t.Fatalf("after an edit before evaluation: history %d, sends %d, %v; want none", len(history), sends, err)
	}

	fresh, err := db.GetAlert(ctx, alert.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.evaluateAlert(ctx, fresh, time.Now()); err != nil {
		t.Fatal(err)
	}
	sends += len(queue.take())
	history, err = db.ListAlertHistory(ctx, alert.ID, 10)
	if err != nil || len(history) != 1 || sends != 1 {
		t.Fatalf("next tick: history %d, sends %d, %v; want one firing", len(history), sends, err)
	}
	instances, err := db.ListAlertInstances(ctx, alert.ID)
	if err != nil || len(instances) != 1 || instances[0].HistoryID == nil || *instances[0].HistoryID != history[0].ID || !instances[0].Notified || instances[0].LastSeenAt == nil {
		t.Fatalf("instance after firing = %+v, %v; want notified instance of history %d", instances, err, history[0].ID)
	}
}

// TestFiringEpisodeTracksValue: a firing tick after a delivered notification
// updates the instance's value and sends nothing; a resolve records its value.
func TestFiringEpisodeTracksValue(t *testing.T) {
	db, alert, logger := newManagerTestAlert(t)
	ctx := t.Context()
	queue := recordQueue(t, db, alert)
	m := NewManager(Options{DB: db, Logger: logger, Config: config.AlertsConfig{HistoryLimit: 100}})
	for _, value := range []float64{12, 15} {
		if err := m.handleTriggered(ctx, alert, value); err != nil {
			t.Fatal(err)
		}
	}
	instances, err := db.ListAlertInstances(ctx, alert.ID)
	if err != nil || len(instances) != 1 || instances[0].Value == nil || *instances[0].Value != 15 {
		t.Fatalf("instances = %+v, %v; want one instance with value 15", instances, err)
	}
	if err := m.handleResolved(ctx, alert, 3); err != nil {
		t.Fatal(err)
	}
	history, err := db.ListAlertHistory(ctx, alert.ID, 10)
	if err != nil || len(history) != 1 || history[0].Message != "alert errors resolved with value 3.0000" {
		t.Fatalf("history = %+v, %v; want one episode resolved with value 3", history, err)
	}
	var statuses []models.AlertStatus
	for _, n := range queue.take() {
		statuses = append(statuses, n.Status)
	}
	if want := []models.AlertStatus{models.AlertStatusTriggered, models.AlertStatusResolved}; !slices.Equal(statuses, want) {
		t.Errorf("notifications = %v, want %v", statuses, want)
	}
	if instances, err := db.ListAlertInstances(ctx, alert.ID); err != nil || len(instances) != 0 {
		t.Errorf("instances after resolve = %+v, %v; want none", instances, err)
	}
}

// TestAdoptedLegacyEpisodeDoesNotRenotify: a firing episode recorded before
// alert instances existed has an open history row and no instance. The first
// tick after the upgrade adopts it as already notified, so a rule that still
// fires sends nothing, and the resolve that follows closes the same episode
// and sends its notification.
func TestAdoptedLegacyEpisodeDoesNotRenotify(t *testing.T) {
	db, alert, logger := newManagerTestAlert(t)
	ctx := t.Context()
	value := 12.0
	legacy, err := db.InsertAlertHistory(ctx, alert.ID, "", nil, models.AlertStatusTriggered, &value, "fired before the upgrade", nil)
	if err != nil {
		t.Fatal(err)
	}
	queue := recordQueue(t, db, alert)
	m := NewManager(Options{DB: db, Logger: logger, Config: config.AlertsConfig{HistoryLimit: 100}})

	if err := m.handleTriggered(ctx, alert, 15); err != nil {
		t.Fatal(err)
	}
	if sent := queue.take(); len(sent) != 0 {
		t.Fatalf("a still-firing adopted episode queued %+v, want nothing", sent)
	}
	instances, err := db.ListAlertInstances(ctx, alert.ID)
	if err != nil || len(instances) != 1 || !instances[0].Notified || instances[0].HistoryID == nil || *instances[0].HistoryID != legacy.ID {
		t.Fatalf("instances = %+v, %v; want the legacy episode adopted as notified", instances, err)
	}

	if err := m.handleResolved(ctx, alert, 3); err != nil {
		t.Fatal(err)
	}
	sent := queue.take()
	if len(sent) != 1 || sent[0].Status != models.AlertStatusResolved {
		t.Fatalf("notifications after the resolve = %+v, want one resolved", sent)
	}
	history, err := db.ListAlertHistory(ctx, alert.ID, 10)
	if err != nil || len(history) != 1 || history[0].ID != legacy.ID || history[0].Status != models.AlertStatusResolved {
		t.Fatalf("history = %+v, %v; want the legacy row resolved", history, err)
	}
}

// TestEditDuringFailedEvaluationRecordsNothing: a query that fails after the
// rule was edited writes no error row and leaves last_evaluated_at alone, so
// the edited rule is due at the next cycle.
func TestEditDuringFailedEvaluationRecordsNothing(t *testing.T) {
	db, alert, logger := newManagerTestAlert(t)
	ctx := t.Context()
	provider := &hookedProvider{err: errors.New("query failed"), duringQuery: func() {
		if err := db.UpdateAlert(ctx, alert); err != nil {
			t.Fatal(err)
		}
	}}
	sources := datasource.NewService(db, logger)
	sources.Register(provider)
	m := NewManager(Options{DB: db, Datasources: sources, Logger: logger, Config: config.AlertsConfig{HistoryLimit: 100}})
	if err := m.evaluateAlert(ctx, alert, time.Now()); err == nil {
		t.Fatal("evaluation with a failing query returned no error")
	}
	history, err := db.ListAlertHistory(ctx, alert.ID, 10)
	if err != nil || len(history) != 0 {
		t.Fatalf("history after a failed stale evaluation = %+v, %v; want none", history, err)
	}
	after, err := db.GetAlert(ctx, alert.ID)
	if err != nil || after.LastEvaluatedAt != nil {
		t.Fatalf("last_evaluated_at after a failed stale evaluation = %v, %v; want unset", after.LastEvaluatedAt, err)
	}
}

type drainKick struct {
	calls    int
	calledAt time.Time
	deadline time.Time
}

func (k *drainKick) Kick(ctx context.Context, kind jobs.Kind, key string) error {
	if kind != notify.DeliverKind || key != notify.DrainKey {
		return fmt.Errorf("unexpected job %s/%s", kind, key)
	}
	k.calls++
	k.calledAt = time.Now()
	k.deadline, _ = ctx.Deadline()
	return nil
}

func TestEvaluationKicksDrainAndPrunesClosedHistory(t *testing.T) {
	db, alert, logger := newManagerTestAlert(t)
	ctx := t.Context()
	for range 2 {
		if _, err := db.InsertAlertHistory(ctx, alert.ID, "", nil, models.AlertStatusError, nil, "previous failure", nil); err != nil {
			t.Fatal(err)
		}
	}
	linkWebhooks(t, db, alert, "https://hooks.example.com/evaluation")
	kicker := &drainKick{}
	m := NewManager(Options{DB: db, Logger: logger, Jobs: kicker, Config: config.AlertsConfig{HistoryLimit: 1}})

	before := time.Now()
	if err := m.handleTriggered(ctx, alert, 12); err != nil {
		t.Fatal(err)
	}
	queue := &queueRecorder{t: t, db: db}
	if rows := queue.rows(); len(rows) != 1 || rows[0].Event != string(notify.EventFiring) {
		t.Errorf("evaluation queued %+v, want one firing notification", rows)
	}
	if kicker.calls != 1 || !kicker.deadline.After(kicker.calledAt) || kicker.deadline.After(before.Add(time.Minute)) {
		t.Errorf("kicks = %d, deadline = %v, want one kick with a deadline within a minute", kicker.calls, kicker.deadline)
	}
	history, err := db.ListAlertHistory(ctx, alert.ID, 10)
	if err != nil || len(history) != 2 {
		t.Errorf("history = %+v, %v, want the open episode and one closed entry", history, err)
	}

	alert.NotifyOnResolve = false
	if err := db.UpdateAlert(ctx, alert); err != nil {
		t.Fatal(err)
	}
	if err := m.ManualResolve(ctx, alert.ID, nil, "checked", nil, nil); err != nil {
		t.Fatal(err)
	}
	if kicker.calls != 1 {
		t.Errorf("manual resolve kicked the drain without a notification: %d calls total", kicker.calls)
	}
}

func TestQuietEvaluationDoesNotKickTheDrain(t *testing.T) {
	db, alert, logger := newManagerTestAlert(t)
	kicker := &drainKick{}
	m := NewManager(Options{DB: db, Logger: logger, Jobs: kicker, Config: config.AlertsConfig{HistoryLimit: 1}})
	if err := m.handleResolved(t.Context(), alert, 1); err != nil {
		t.Fatal(err)
	}
	if kicker.calls != 0 {
		t.Errorf("evaluation without a notification kicked the drain %d times", kicker.calls)
	}
}

func TestFailedEvaluationPrunesOlderFailures(t *testing.T) {
	db, alert, logger := newManagerTestAlert(t)
	ctx := t.Context()
	if _, err := db.InsertAlertHistory(ctx, alert.ID, "", nil, models.AlertStatusError, nil, "old failure", nil); err != nil {
		t.Fatal(err)
	}
	m := NewManager(Options{DB: db, Logger: logger, Config: config.AlertsConfig{HistoryLimit: 1}})
	m.recordEvaluationError(ctx, alert, errors.New("current failure"))
	history, err := db.ListAlertHistory(ctx, alert.ID, 10)
	if err != nil || len(history) != 1 || !strings.Contains(history[0].Message, "current failure") {
		t.Errorf("history = %+v, %v, want only the current evaluation failure", history, err)
	}
}

func TestClosingNotificationsDescribeWhySamplesChanged(t *testing.T) {
	at := time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC)
	t.Run("rows return to a grouped rule", func(t *testing.T) {
		f := newGroupedFixture(t)
		f.withPolicy(t, models.AlertNoDataNoData, true, "service")
		wantSent(t, "no rows", f.evalAt(t, at, groupedResult()), "no_data ")
		wantSent(t, "rows return", f.evalAt(t, at.Add(time.Minute), groupedResult(row("checkout", 12))), "resolved ", "triggered checkout")
		for _, n := range f.sent {
			if n.Status == models.AlertStatusResolved && !strings.Contains(n.Message, "query returns rows again") {
				t.Errorf("placeholder resolution = %q, want a reason that rows returned", n.Message)
			}
		}
	})

	for _, mode := range []struct {
		name  string
		group []string
	}{
		{"ungrouped", nil},
		{"grouped", []string{"service"}},
	} {
		t.Run(mode.name+" missing rows compare as zero", func(t *testing.T) {
			f := newGroupedFixture(t)
			f.withPolicy(t, models.AlertNoDataZero, true, mode.group...)
			name := ""
			first := ungroupedResult(map[string]any{"value": uint64(12)})
			if len(mode.group) > 0 {
				name = "checkout"
				first = groupedResult(row(name, 12))
			}
			wantSent(t, "fires", f.evalAt(t, at, first), "triggered "+name)
			wantSent(t, "closes", f.evalAt(t, at.Add(time.Minute), groupedResult()), "resolved "+name)
			if !strings.Contains(f.sent[0].Message, "resolved with value 0.0000") {
				t.Errorf("resolution = %q, want a reason that the zero value passed", f.sent[0].Message)
			}
		})
	}
}

func TestRepeatedOKSamplesKeepTheStateStart(t *testing.T) {
	f := newGroupedFixture(t)
	f.withPolicy(t, models.AlertNoDataKeep, true, "service")
	at := time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC)
	wantSent(t, "first sample", f.evalAt(t, at, groupedResult(row("checkout", 1))))
	wantSent(t, "second sample", f.evalAt(t, at.Add(time.Minute), groupedResult(row("checkout", 2))))
	instances, err := f.db.ListAlertInstances(t.Context(), f.alert.ID)
	if err != nil || len(instances) != 1 {
		t.Fatalf("instances = %+v, %v, want one tracked group", instances, err)
	}
	if i := instances[0]; !i.StateSince.Equal(at) || i.LastSeenAt == nil || !i.LastSeenAt.Equal(at.Add(time.Minute)) {
		t.Errorf("instance = %+v, want the original state start and the latest sighting", i)
	}
}
