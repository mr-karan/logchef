package alerts

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/mr-karan/logchef/internal/notify"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

type notificationLookup struct {
	store.Store
	users    map[models.UserID]string
	userErr  error
	source   *models.Source
	settings map[string]string
}

func (s notificationLookup) GetUser(_ context.Context, id models.UserID) (*models.User, error) {
	if s.userErr != nil {
		return nil, s.userErr
	}
	address, found := s.users[id]
	if !found {
		return nil, models.ErrNotFound
	}
	return &models.User{ID: id, Email: address}, nil
}

func (s notificationLookup) GetSource(context.Context, models.SourceID) (*models.Source, error) {
	if s.source == nil {
		return nil, models.ErrNotFound
	}
	return s.source, nil
}

func (s notificationLookup) GetSetting(_ context.Context, key string) (string, error) {
	value, found := s.settings[key]
	if !found {
		return "", models.ErrNotFound
	}
	return value, nil
}

type destinationSenderFunc func(*models.NotificationDestination, string, notify.Message) error

func (send destinationSenderFunc) Send(_ context.Context, d *models.NotificationDestination, recipient string, _ int64, msg notify.Message) error {
	return send(d, recipient, msg)
}

func TestDestinationReportsEachSend(t *testing.T) {
	recipientErr := errors.New("recipient unavailable")
	var sent []string
	sender := destinationSenderFunc(func(d *models.NotificationDestination, recipient string, msg notify.Message) error {
		if msg.Event != notify.EventTest || msg.Webhook == nil || len(msg.Webhook.Instances) != 1 ||
			msg.Webhook.Instances[0].HistoryID != nil {
			t.Errorf("test payload = %+v, want a test without alert history", msg)
		}
		sent = append(sent, string(d.Type)+"/"+recipient)
		if recipient == notify.UserRecipient(2) {
			return recipientErr
		}
		return nil
	})
	m := NewManager(Options{
		DB:     notificationLookup{users: map[models.UserID]string{1: "user@example.com"}},
		Logger: slog.New(slog.DiscardHandler),
		Senders: map[models.DestinationType]notify.Sender{
			models.DestinationTypeEmail: sender, models.DestinationTypeWebhook: sender,
		},
	})
	d := &models.NotificationDestination{Type: models.DestinationTypeEmail, Config: models.DestinationConfig{
		UserIDs: []models.UserID{1, 2}, Addresses: []string{"outside@example.com"},
	}}
	got := m.TestDestination(t.Context(), d)
	want := []models.DestinationTestResult{
		{Target: "user@example.com", OK: true},
		{Target: notify.UserRecipient(2), Error: recipientErr.Error()},
		{Target: "outside@example.com", OK: true},
	}
	if !slices.Equal(got, want) {
		t.Errorf("email outcomes = %+v, want %+v", got, want)
	}
	got = m.TestDestination(t.Context(), &models.NotificationDestination{Type: models.DestinationTypeWebhook})
	if !slices.Equal(got, []models.DestinationTestResult{{Target: "webhook", OK: true}}) {
		t.Errorf("webhook outcomes = %+v, want one success", got)
	}
	got = m.TestDestination(t.Context(), &models.NotificationDestination{Type: models.DestinationTypePagerDuty})
	if len(got) != 1 || got[0].OK || !strings.Contains(got[0].Error, "no sender") {
		t.Errorf("unconfigured outcomes = %+v, want a single missing sender failure", got)
	}
	m.db = notificationLookup{userErr: errors.New("database unavailable")}
	got = m.TestDestination(t.Context(), d)
	if !slices.Equal(got, []models.DestinationTestResult{{Target: "email", Error: "recipient resolution failed"}}) {
		t.Errorf("recipient lookup outcomes = %+v, want a single resolution failure", got)
	}
	wantSends := []string{"email/" + notify.UserRecipient(1), "email/" + notify.UserRecipient(2), "email/outside@example.com", "webhook/"}
	if !slices.Equal(sent, wantSends) {
		t.Errorf("sends = %q, want %q", sent, wantSends)
	}
}

func TestAlertMessageEnrichesAvailableMetadata(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	ctx := t.Context()
	alert := &models.Alert{
		ID: 7, SourceID: 42, Name: "errors", Severity: models.AlertSeverityCritical,
		Description: "  check errors  ", Query: "  SELECT count()  ", ConditionJSON: `{"op":"gt"}`,
		LookbackSeconds: 300, FrequencySeconds: 60,
	}
	db := notificationLookup{source: &models.Source{Name: "production"}, settings: map[string]string{
		"alerts.frontend_url": " https://frontend.example.com/ ",
		"alerts.external_url": "https://external.example.com/",
	}}
	mc := newMessageContext(ctx, db, logger, alert)
	labels, annotations := mc.metadata(models.AlertStatusTriggered, 12, map[string]string{"service": "checkout"})
	wantLabels := map[string]string{
		"alertname": "errors", "alert_id": "7", "source": "production", "source_id": "42",
		"severity": string(models.AlertSeverityCritical), "service": "checkout",
	}
	if !maps.Equal(labels, wantLabels) {
		t.Errorf("labels = %v, want %v", labels, wantLabels)
	}
	for key, want := range map[string]string{
		"description": "check errors", "query": "SELECT count()", "condition_json": `{"op":"gt"}`,
		"value": "12.0000", "lookback_seconds": "300", "frequency_seconds": "60", "group": "service=checkout",
	} {
		if annotations[key] != want {
			t.Errorf("annotation %q = %q, want %q", key, annotations[key], want)
		}
	}
	if mc.generatorURL != "https://frontend.example.com/logs/alerts/7?source=42" {
		t.Errorf("notification URL = %q, want the frontend URL", mc.generatorURL)
	}

	alert.Description, alert.Query, alert.ConditionJSON, alert.LookbackSeconds = " ", " ", "", 0
	db.source = nil
	delete(db.settings, "alerts.frontend_url")
	mc = newMessageContext(ctx, db, logger, alert)
	labels, annotations = mc.metadata(models.AlertStatusNoData, 0, nil)
	if _, ok := labels["source"]; ok {
		t.Error("message added a name for a missing source")
	}
	for _, key := range []string{"description", "query", "condition_json", "lookback_seconds", "group", "value"} {
		if _, ok := annotations[key]; ok {
			t.Errorf("missing metadata produced annotation %q", key)
		}
	}
	if mc.generatorURL != "https://external.example.com/logs/alerts/7?source=42" {
		t.Errorf("notification URL = %q, want the external fallback", mc.generatorURL)
	}
	alert.GeneratorURL = " https://rule.example.com/errors "
	if got := newMessageContext(ctx, db, logger, alert).generatorURL; got != "https://rule.example.com/errors" {
		t.Errorf("notification URL = %q, want the rule URL", got)
	}
	alert.GeneratorURL = ""
	if got := newMessageContext(ctx, notificationLookup{}, logger, alert).generatorURL; got != "" {
		t.Errorf("notification URL = %q without any configured URL", got)
	}
}
