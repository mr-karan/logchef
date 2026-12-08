package alerts

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/datasource"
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
