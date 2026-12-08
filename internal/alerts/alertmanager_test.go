package alerts

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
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
	if err := m.ManualResolve(t.Context(), alert.ID, nil, "done"); err != nil {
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
