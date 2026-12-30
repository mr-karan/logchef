package alerts

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/notify"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

// alertmanagerDestination stores an Alertmanager destination for url.
func alertmanagerDestination(t *testing.T, db store.Store, url string, active bool) models.DestinationID {
	t.Helper()
	d := &models.NotificationDestination{Name: "am", Type: models.DestinationTypeAlertmanager, Scope: models.DestinationScopeGlobal,
		Config: models.DestinationConfig{URLs: []string{url}, Labels: map[string]string{"cluster": "prod"}}, IsActive: active}
	if err := db.CreateNotificationDestination(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	return d.ID
}

// rowMessage reads the message of a delivery row.
func rowMessage(t *testing.T, row *models.NotificationDelivery) notify.Message {
	t.Helper()
	var msg notify.Message
	if err := json.Unmarshal([]byte(row.MessageJSON), &msg); err != nil {
		t.Fatal(err)
	}
	return msg
}

// TestAlertmanagerResendsWhileFiring: a firing group goes to every
// destination once, then to the active Alertmanager destinations at each
// evaluation, with the episode's start; its resolve goes to every
// destination. Resends stay out of the history entry's deliveries.
func TestAlertmanagerResendsWhileFiring(t *testing.T) {
	db, alert, logger := newManagerTestAlert(t)
	hook := webhookDestination(t, db, "https://hooks.example.com/x")
	am := alertmanagerDestination(t, db, "https://am.example.com", true)
	off := alertmanagerDestination(t, db, "https://am-off.example.com", false)
	linkDestinations(t, db, alert, hook, am, off)
	m := NewManager(Options{DB: db, Logger: logger, Config: config.AlertsConfig{HistoryLimit: 100}})
	queue := &queueRecorder{t: t, db: db}
	ctx := t.Context()

	if err := m.handleTriggered(ctx, alert, 12); err != nil {
		t.Fatal(err)
	}
	first := queue.rows()
	if len(first) != 3 {
		t.Fatalf("firing wrote %d rows, want one per destination", len(first))
	}
	triggeredAt := rowMessage(t, first[0]).Alert.TriggeredAt

	for _, value := range []float64{15, 20} {
		if err := m.handleTriggered(ctx, alert, value); err != nil {
			t.Fatal(err)
		}
		rows := queue.rows()
		if len(rows) != 1 || rows[0].DestinationID != am || rows[0].Producer != ResendProducer || rows[0].Event != string(notify.EventFiring) {
			t.Fatalf("evaluation at %v wrote %+v, want one resend to the active Alertmanager destination", value, rows)
		}
		msg := rowMessage(t, rows[0])
		instance := msg.Webhook.Instances[0]
		if msg.Alert != nil || msg.Text != "" || msg.EvaluatedAt.IsZero() {
			t.Errorf("resend message = %+v, want a slim resend with its evaluation time", msg)
		}
		if !instance.TriggeredAt.Equal(triggeredAt) || instance.Value == nil || *instance.Value != value {
			t.Errorf("resend instance = %+v, want the episode start %v and value %v", instance, triggeredAt, value)
		}
	}

	if err := m.handleResolved(ctx, alert, 1); err != nil {
		t.Fatal(err)
	}
	if rows := queue.rows(); len(rows) != 3 || rows[0].Event != string(notify.EventResolved) || rows[0].Producer != DeliveryProducer {
		t.Fatalf("resolve wrote %+v, want a resolved row per destination", rows)
	}
	history, err := db.ListAlertHistory(ctx, alert.ID, 10)
	if err != nil || len(history) != 1 {
		t.Fatalf("history = %+v, %v", history, err)
	}
	ref := DeliveryRef(alert.ID, history[0].ID)
	summaries, err := db.ListDeliverySummaries(ctx, DeliveryProducer, []string{ref})
	if err != nil || len(summaries[ref]) != 6 {
		t.Errorf("history deliveries = %+v, %v; want the firing and resolved rows only", summaries[ref], err)
	}
}

// TestAlertmanagerResolveWithoutNotifyOnResolve: a rule that does not notify
// on resolve still resolves its alert in Alertmanager, and nowhere else.
func TestAlertmanagerResolveWithoutNotifyOnResolve(t *testing.T) {
	db, alert, logger := newManagerTestAlert(t)
	alert.NotifyOnResolve = false
	if err := db.UpdateAlert(t.Context(), alert); err != nil {
		t.Fatal(err)
	}
	hook := webhookDestination(t, db, "https://hooks.example.com/x")
	am := alertmanagerDestination(t, db, "https://am.example.com", true)
	linkDestinations(t, db, alert, hook, am)
	m := NewManager(Options{DB: db, Logger: logger, Config: config.AlertsConfig{HistoryLimit: 100}})
	queue := &queueRecorder{t: t, db: db}

	if err := m.handleTriggered(t.Context(), alert, 12); err != nil {
		t.Fatal(err)
	}
	if rows := queue.rows(); len(rows) != 2 {
		t.Fatalf("firing wrote %d rows, want two", len(rows))
	}
	if err := m.handleResolved(t.Context(), alert, 1); err != nil {
		t.Fatal(err)
	}
	rows := queue.rows()
	if len(rows) != 1 || rows[0].DestinationID != am || rows[0].Event != string(notify.EventResolved) {
		t.Fatalf("resolve wrote %+v, want one resolved row for Alertmanager", rows)
	}

	// A manual resolve of a later episode does the same.
	if err := m.handleTriggered(t.Context(), alert, 12); err != nil {
		t.Fatal(err)
	}
	queue.rows()
	if err := m.ManualResolve(t.Context(), alert.ID, nil, "done", nil, nil); err != nil {
		t.Fatal(err)
	}
	if rows := queue.rows(); len(rows) != 1 || rows[0].DestinationID != am || rows[0].Event != string(notify.EventResolved) {
		t.Fatalf("manual resolve wrote %+v, want one resolved row for Alertmanager", rows)
	}
}

// alertmanagerDrainer drains the queue to Alertmanager destinations on
// 127.0.0.1.
func alertmanagerDrainer(t *testing.T, db store.Store, logger *slog.Logger) *notify.Drainer {
	t.Helper()
	allowlist, err := config.ParseWebhookAllowlist([]string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	web := notify.NewDynamicWebhookSender(db, notify.WebhookSenderOptions{AllowedHosts: allowlist, Logger: logger})
	return notify.NewDrainer(notify.DrainerOptions{Store: db, Logger: logger,
		Senders: map[models.DestinationType]notify.Sender{models.DestinationTypeAlertmanager: notify.NewAlertmanagerSender(web, logger)}})
}

// TestAlertmanagerFailedFiringDoesNotBlockResend: a firing post that
// Alertmanager refuses with a 503 fails at once instead of waiting for a
// retry, so the next evaluation's resend is delivered.
func TestAlertmanagerFailedFiringDoesNotBlockResend(t *testing.T) {
	var mu sync.Mutex
	posts := 0
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		posts++
		if posts == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer receiver.Close()

	db, alert, logger := newManagerTestAlert(t)
	linkDestinations(t, db, alert, alertmanagerDestination(t, db, receiver.URL, true))
	m := NewManager(Options{DB: db, Logger: logger, Config: config.AlertsConfig{HistoryLimit: 100}})
	drainer := alertmanagerDrainer(t, db, logger)

	for _, value := range []float64{12, 15} {
		if err := m.evaluateValue(t.Context(), alert, value); err != nil {
			t.Fatal(err)
		}
		if err := drainer.Drain(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if posts != 2 {
		t.Fatalf("Alertmanager got %d posts, want the refused firing and the delivered resend", posts)
	}
	history, err := db.ListAlertHistory(t.Context(), alert.ID, 10)
	if err != nil || len(history) != 1 {
		t.Fatalf("history = %+v, %v", history, err)
	}
	ref := DeliveryRef(alert.ID, history[0].ID)
	summaries, err := db.ListDeliverySummaries(t.Context(), DeliveryProducer, []string{ref})
	if err != nil || len(summaries[ref]) != 1 || summaries[ref][0].Status != models.DeliveryFailed || summaries[ref][0].Attempts != 1 {
		t.Errorf("firing deliveries = %+v, %v; want one failed after one attempt", summaries[ref], err)
	}
	resends, err := db.ListDeliverySummaries(t.Context(), ResendProducer, []string{ref})
	if err != nil || len(resends[ref]) != 1 || resends[ref][0].Status != models.DeliverySent {
		t.Errorf("resends = %+v, %v; want one sent", resends[ref], err)
	}
}

// TestAlertmanagerEpisodeEndToEnd drains an episode to a fake Alertmanager:
// every post of the episode has the same labels and startsAt, the firing ones
// end in the future, and the resolve ends at the resolve time.
func TestAlertmanagerEpisodeEndToEnd(t *testing.T) {
	type amAlert struct {
		Labels       map[string]string `json:"labels"`
		Annotations  map[string]string `json:"annotations"`
		StartsAt     time.Time         `json:"startsAt"`
		EndsAt       time.Time         `json:"endsAt"`
		GeneratorURL string            `json:"generatorURL"`
	}
	var mu sync.Mutex
	var posts []amAlert
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var alerts []amAlert
		if r.URL.Path != "/api/v2/alerts" || json.NewDecoder(r.Body).Decode(&alerts) != nil || len(alerts) != 1 {
			t.Errorf("request %s, want one alert at /api/v2/alerts", r.URL.Path)
		}
		mu.Lock()
		posts = append(posts, alerts...)
		mu.Unlock()
	}))
	defer receiver.Close()

	db, alert, logger := newManagerTestAlert(t)
	linkDestinations(t, db, alert, alertmanagerDestination(t, db, receiver.URL, true))
	m := NewManager(Options{DB: db, Logger: logger, Config: config.AlertsConfig{HistoryLimit: 100}})
	drainer := alertmanagerDrainer(t, db, logger)

	for _, value := range []float64{12, 15, 1} {
		if err := m.evaluateValue(t.Context(), alert, value); err != nil {
			t.Fatal(err)
		}
		if err := drainer.Drain(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(posts) != 3 {
		t.Fatalf("Alertmanager got %d alerts, want firing, resend and resolve", len(posts))
	}
	firing, resend, resolved := posts[0], posts[1], posts[2]
	if firing.Labels["alertname"] != "errors" || firing.Labels["severity"] != "warning" || firing.Labels["cluster"] != "prod" {
		t.Errorf("labels = %v", firing.Labels)
	}
	for _, later := range []amAlert{resend, resolved} {
		if !later.StartsAt.Equal(firing.StartsAt) || len(later.Labels) != len(firing.Labels) {
			t.Errorf("post %+v, want the firing's startsAt %v and labels", later, firing.StartsAt)
		}
	}
	if resend.Annotations["value"] != "15" || !firing.EndsAt.After(time.Now()) || !resend.EndsAt.After(firing.EndsAt.Add(-time.Second)) {
		t.Errorf("resend = %+v, want value 15 and an end in the future", resend)
	}
	if resolved.EndsAt.After(time.Now()) || resolved.EndsAt.Before(firing.StartsAt) {
		t.Errorf("resolved endsAt = %v, want the resolve time", resolved.EndsAt)
	}
}

// TestAlertmanagerResendsCoalesce: a resend replaces the episode's resend
// that still waits, so a slow Alertmanager holds back one row per group.
func TestAlertmanagerResendsCoalesce(t *testing.T) {
	db, alert, logger := newManagerTestAlert(t)
	am := alertmanagerDestination(t, db, "https://am.example.com", true)
	linkDestinations(t, db, alert, am)
	m := NewManager(Options{DB: db, Logger: logger, Config: config.AlertsConfig{HistoryLimit: 100}})
	queue := &queueRecorder{t: t, db: db}
	ctx := t.Context()

	for _, value := range []float64{12, 15, 20, 25} {
		if err := m.handleTriggered(ctx, alert, value); err != nil {
			t.Fatal(err)
		}
	}
	rows := queue.rows()
	if len(rows) != 4 {
		t.Fatalf("wrote %d rows, want the firing and three resends", len(rows))
	}
	var pending []float64
	for _, row := range rows[1:] {
		row, err := db.GetDelivery(ctx, row.ID)
		if err != nil {
			t.Fatal(err)
		}
		switch row.Status {
		case models.DeliveryPending:
			pending = append(pending, *rowMessage(t, row).Webhook.Instances[0].Value)
		case models.DeliveryFailed:
			if row.LastError != supersededError {
				t.Errorf("superseded resend error = %q", row.LastError)
			}
		default:
			t.Errorf("resend status = %s", row.Status)
		}
	}
	if len(pending) != 1 || pending[0] != 25 {
		t.Errorf("pending resends carry %v, want the latest one only", pending)
	}
	if first, err := db.GetDelivery(ctx, rows[0].ID); err != nil || first.Status != models.DeliveryPending {
		t.Errorf("the firing row = %+v, %v; want it still pending", first, err)
	}
}

// TestAlertmanagerKeepPolicyResendsLastValue: under the keep policy a group
// that returns no row stays firing, and its resend reports the last value
// read, not the 0 it compared.
func TestAlertmanagerKeepPolicyResendsLastValue(t *testing.T) {
	db, alert, logger := newManagerTestAlert(t)
	alert.NoDataPolicy = models.AlertNoDataKeep
	if err := db.UpdateAlert(t.Context(), alert); err != nil {
		t.Fatal(err)
	}
	linkDestinations(t, db, alert, alertmanagerDestination(t, db, "https://am.example.com", true))
	m := NewManager(Options{DB: db, Logger: logger, Config: config.AlertsConfig{HistoryLimit: 100}})
	queue := &queueRecorder{t: t, db: db}
	ctx := t.Context()

	if err := m.handleTriggered(ctx, alert, 42); err != nil {
		t.Fatal(err)
	}
	queue.rows()
	stored, err := db.GetAlert(ctx, alert.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.commitEvaluation(ctx, alert, stored.EvalSeq, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	rows := queue.rows()
	if len(rows) != 1 || rows[0].Producer != ResendProducer {
		t.Fatalf("evaluation without a row wrote %+v, want one resend", rows)
	}
	if v := rowMessage(t, rows[0]).Webhook.Instances[0].Value; v == nil || *v != 42 {
		t.Errorf("resend value = %v, want the last value read, 42", v)
	}
}

// TestAlertmanagerRelabelResolvesOldAlert: an edit that changes the rule's
// name, severity or labels during an episode resolves the alert under the
// old labels in Alertmanager; the next resend fires it under the new ones.
func TestAlertmanagerRelabelResolvesOldAlert(t *testing.T) {
	db, alert, logger := newManagerTestAlert(t)
	hook := webhookDestination(t, db, "https://hooks.example.com/x")
	am := alertmanagerDestination(t, db, "https://am.example.com", true)
	linkDestinations(t, db, alert, hook, am)
	m := NewManager(Options{DB: db, Logger: logger, Config: config.AlertsConfig{HistoryLimit: 100}})
	queue := &queueRecorder{t: t, db: db}
	ctx := t.Context()

	if err := m.handleTriggered(ctx, alert, 12); err != nil {
		t.Fatal(err)
	}
	queue.rows()

	before := *alert
	edited := *alert
	edited.Name, edited.Severity = "errors renamed", models.AlertSeverityCritical
	if !Relabeled(&before, &edited) {
		t.Fatal("a rename is not a relabel")
	}
	unchanged := before
	unchanged.ThresholdValue = 99
	if Relabeled(&before, &unchanged) {
		t.Error("a threshold edit is a relabel")
	}
	var enqueued int
	err := db.WithTx(ctx, func(tx store.StoreOps) error {
		if err := tx.UpdateAlert(ctx, &edited); err != nil {
			return err
		}
		var err error
		enqueued, err = ResolveRelabeled(ctx, tx, logger, &before, &edited)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	rows := queue.rows()
	if enqueued != 1 || len(rows) != 1 || rows[0].DestinationID != am || rows[0].Event != string(notify.EventResolved) {
		t.Fatalf("relabel wrote %d: %+v, want one resolve for Alertmanager", enqueued, rows)
	}
	msg := rowMessage(t, rows[0])
	if msg.Webhook.Alert.Name != "errors" || msg.Webhook.Severity != string(models.AlertSeverityWarning) {
		t.Errorf("relabel resolve names %q (%s), want the old name and severity", msg.Webhook.Alert.Name, msg.Webhook.Severity)
	}
	if value := msg.Webhook.Instances[0].Value; value == nil || *value != 12 {
		t.Errorf("relabel resolve value = %v, want the last firing value 12", value)
	}
	if open, err := db.ListOpenAlertHistory(ctx, alert.ID); err != nil || len(open) != 1 {
		t.Fatalf("open episodes after the relabel = %d, %v; want the episode still open", len(open), err)
	}

	if err := m.handleTriggered(ctx, &edited, 15); err != nil {
		t.Fatal(err)
	}
	rows = queue.rows()
	if len(rows) != 1 || rows[0].Producer != ResendProducer {
		t.Fatalf("next evaluation wrote %+v, want one resend", rows)
	}
	if msg := rowMessage(t, rows[0]); msg.Webhook.Alert.Name != "errors renamed" || msg.Webhook.Severity != string(models.AlertSeverityCritical) {
		t.Errorf("resend names %q (%s), want the new name and severity", msg.Webhook.Alert.Name, msg.Webhook.Severity)
	}
}

// TestCloseForRuleChangeResolvesOldLabels: a group_by edit that also renames
// the rule resolves its episodes under the name their firing had.
func TestCloseForRuleChangeResolvesOldLabels(t *testing.T) {
	db, alert, logger := newManagerTestAlert(t)
	linkDestinations(t, db, alert, alertmanagerDestination(t, db, "https://am.example.com", true))
	m := NewManager(Options{DB: db, Logger: logger, Config: config.AlertsConfig{HistoryLimit: 100}})
	queue := &queueRecorder{t: t, db: db}
	ctx := t.Context()

	if err := m.handleTriggered(ctx, alert, 12); err != nil {
		t.Fatal(err)
	}
	queue.rows()
	before := *alert
	edited := *alert
	edited.Name, edited.GroupBy = "errors by host", []string{"host"}
	var enqueued int
	err := db.WithTx(ctx, func(tx store.StoreOps) error {
		if err := tx.UpdateAlert(ctx, &edited); err != nil {
			return err
		}
		var err error
		enqueued, err = CloseForRuleChange(ctx, tx, logger, &before, &edited)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	rows := queue.rows()
	if enqueued != 1 || len(rows) != 1 || rows[0].Event != string(notify.EventResolved) {
		t.Fatalf("rule change reported %d queued and wrote %+v, want one resolve", enqueued, rows)
	}
	msg := rowMessage(t, rows[0])
	if name := msg.Webhook.Alert.Name; name != "errors" {
		t.Errorf("resolve names %q, want the name the firing had", name)
	}
	if value := msg.Webhook.Instances[0].Value; value == nil || *value != 12 {
		t.Errorf("rule-change resolve value = %v, want the last firing value 12", value)
	}
}

// TestAlertmanagerPartialFailureRecorded: a send that one Alertmanager
// accepts is sent, and the delivery and the destination name the URL that
// refused it.
func TestAlertmanagerPartialFailureRecorded(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer up.Close()
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	defer down.Close()

	db, alert, logger := newManagerTestAlert(t)
	d := &models.NotificationDestination{Name: "am", Type: models.DestinationTypeAlertmanager, Scope: models.DestinationScopeGlobal,
		Config: models.DestinationConfig{URLs: []string{up.URL, down.URL}}, IsActive: true}
	if err := db.CreateNotificationDestination(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	linkDestinations(t, db, alert, d.ID)
	m := NewManager(Options{DB: db, Logger: logger, Config: config.AlertsConfig{HistoryLimit: 100}})
	if err := m.evaluateValue(t.Context(), alert, 12); err != nil {
		t.Fatal(err)
	}
	if err := alertmanagerDrainer(t, db, logger).Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	downHost := down.Listener.Addr().String()
	history, err := db.ListAlertHistory(t.Context(), alert.ID, 10)
	if err != nil || len(history) != 1 {
		t.Fatalf("history = %+v, %v", history, err)
	}
	ref := DeliveryRef(alert.ID, history[0].ID)
	summaries, err := db.ListDeliverySummaries(t.Context(), DeliveryProducer, []string{ref})
	if err != nil || len(summaries[ref]) != 1 {
		t.Fatalf("deliveries = %+v, %v", summaries[ref], err)
	}
	if row := summaries[ref][0]; row.Status != models.DeliverySent || !strings.Contains(row.LastError, downHost) || strings.Contains(row.LastError, up.Listener.Addr().String()) {
		t.Errorf("delivery = %+v, want sent naming only %s", row, downHost)
	}
	stored, err := db.GetNotificationDestination(t.Context(), d.ID)
	if err != nil || stored.LastDelivery == nil || stored.LastDelivery.Status != models.DeliverySent || !strings.Contains(stored.LastDelivery.Error, downHost) {
		t.Errorf("destination last delivery = %+v, %v; want sent naming %s", stored.LastDelivery, err, downHost)
	}
}

func TestAlertmanagerFailureOmitsResponseBody(t *testing.T) {
	const marker = "alertmanager-response-marker"
	const status = "status 400: Bad Request"
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(marker))
	}))
	defer receiver.Close()
	db, alert, _ := newManagerTestAlert(t)
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	am := alertmanagerDestination(t, db, receiver.URL, true)
	linkDestinations(t, db, alert, am)
	m := NewManager(Options{DB: db, Logger: logger, Config: config.AlertsConfig{HistoryLimit: 100}})
	if err := m.evaluateValue(t.Context(), alert, 12); err != nil {
		t.Fatal(err)
	}
	if err := alertmanagerDrainer(t, db, logger).Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	history, err := db.ListAlertHistory(t.Context(), alert.ID, 10)
	if err != nil || len(history) != 1 {
		t.Fatalf("history = %+v, %v", history, err)
	}
	ref := DeliveryRef(alert.ID, history[0].ID)
	summaries, err := db.ListDeliverySummaries(t.Context(), DeliveryProducer, []string{ref})
	if err != nil || len(summaries[ref]) != 1 {
		t.Fatalf("history deliveries = %+v, %v; want one delivery", summaries[ref], err)
	}
	if row := summaries[ref][0]; row.Status != models.DeliveryFailed || !strings.Contains(row.LastError, status) || strings.Contains(row.LastError, marker) {
		t.Errorf("history delivery = %+v, want a failed delivery with %q and no response body", row, status)
	}
	if got := logs.String(); !strings.Contains(got, status) || strings.Contains(got, marker) {
		t.Errorf("server logs = %s, want %q and no response body", got, status)
	}
	stored, err := db.GetNotificationDestination(t.Context(), am)
	if err != nil || stored.LastDelivery == nil {
		t.Fatalf("destination = %+v, %v", stored, err)
	}
	host := receiver.Listener.Addr().String()
	if last := stored.LastDelivery; last.Status != models.DeliveryFailed || !strings.Contains(last.Error, host+": status 400") || strings.Contains(last.Error, marker) {
		t.Errorf("destination last delivery = %+v, want the host and status without the response body", last)
	}
}

func TestAlertmanagerResendPreservesHistoryAndAvoidsAnOldDeliveryKey(t *testing.T) {
	db, alert, logger := newManagerTestAlert(t)
	ctx := t.Context()
	destination := alertmanagerDestination(t, db, "https://am.example.com", true)
	linkDestinations(t, db, alert, destination)
	m := NewManager(Options{DB: db, Logger: logger, Config: config.AlertsConfig{HistoryLimit: 100}})
	queue := &queueRecorder{t: t, db: db}
	for _, value := range []float64{12, 13} {
		if err := m.handleTriggered(ctx, alert, value); err != nil {
			t.Fatal(err)
		}
	}
	rows := queue.rows()
	if len(rows) != 2 {
		t.Fatalf("setup queued %d rows, want a notification and a resend", len(rows))
	}
	current, err := db.GetAlert(ctx, alert.ID)
	if err != nil {
		t.Fatal(err)
	}
	open, err := db.ListOpenAlertHistory(ctx, alert.ID)
	if err != nil || len(open) != 1 {
		t.Fatalf("open history = %+v, %v, want one firing episode", open, err)
	}
	// Seed a resend with an earlier committed sequence, independently of
	// the evaluator that will choose the next sequence.
	legacy := outbox{alert: current, at: time.Now()}
	if err := db.WithTx(ctx, func(tx store.StoreOps) error {
		return legacy.resend(ctx, tx, AlertNotification{
			Status: models.AlertStatusTriggered, TriggeredAt: open[0].TriggeredAt,
		}, open[0], strconv.FormatInt(current.EvalSeq-1, 10))
	}); err != nil {
		t.Fatal(err)
	}
	if oldRows := queue.rows(); len(oldRows) != 1 {
		t.Fatalf("setup wrote %d historical rows, want one", len(oldRows))
	}
	if err := m.handleTriggered(ctx, alert, 14); err != nil {
		t.Fatal(err)
	}
	if newRows := queue.rows(); len(newRows) != 1 || newRows[0].Producer != ResendProducer {
		t.Errorf("new evaluation queued %+v, want a resend despite the old delivery key", newRows)
	}
	history, err := db.ListOpenAlertHistory(ctx, alert.ID)
	if err != nil || len(history) != 1 || history[0].Payload["status"] != string(models.AlertStatusTriggered) {
		t.Errorf("open history = %+v, %v, want the initial trigger metadata after resends", history, err)
	}
}
