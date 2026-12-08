package notify

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mr-karan/logchef/pkg/models"
)

var (
	amTriggered = time.Date(2026, 11, 15, 10, 0, 0, 0, time.UTC)
	amEvaluated = amTriggered.Add(5 * time.Minute)
)

// amMessage is one group's message as internal/alerts renders it: the rule
// carries labels and annotations of its own, and fires every two minutes.
func amMessage(event Event) Message {
	value := 412.5
	instance := WebhookInstance{Group: map[string]string{"service.name": "checkout"}, Status: InstanceFiring, Value: &value, TriggeredAt: amTriggered}
	switch event {
	case EventResolved:
		resolved := amEvaluated.Add(time.Minute)
		instance.Status, instance.ResolvedAt = InstanceResolved, &resolved
		value = 12
	case EventNoData:
		instance.Status, instance.Value = InstanceNoData, nil
	case EventFiring, EventTest:
	}
	return Message{
		Event: event, EvaluatedAt: amEvaluated,
		Webhook: &WebhookContent{
			Title: "High error rate", URL: "https://logchef.example.com/logs/alerts/42?source=7", Severity: "critical",
			Alert: WebhookRule{
				ID: 42, Name: "High error rate", Description: "5xx above normal", SourceName: "app-logs",
				ThresholdOperator: "gt", ThresholdValue: 100, FrequencySeconds: 120,
				Labels:      map[string]string{"team": "payments", "severity": "page-me", "empty": ""},
				Annotations: map[string]string{"runbook_url": "https://runbooks.example.com/5xx"},
			},
			Instances: []WebhookInstance{instance},
		},
	}
}

func TestAlertmanagerAlertRendering(t *testing.T) {
	now := amEvaluated.Add(10 * time.Second)
	extra := map[string]string{"cluster": "prod", "team": "overridden by the rule"}
	wantLabels := map[string]string{
		"alertname": "High error rate", "severity": "critical", "team": "payments",
		"cluster": "prod", "service_name": "checkout",
	}

	firing, err := alertmanagerAlertOf(extra, amMessage(EventFiring), now)
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(firing.Labels, wantLabels) {
		t.Errorf("labels = %v, want %v", firing.Labels, wantLabels)
	}
	wantAnnotations := map[string]string{
		"summary":     "High error rate [service.name=checkout]: value 412.5 > 100",
		"description": "5xx above normal", "value": "412.5", "threshold": "> 100", "source": "app-logs",
		"runbook_url": "https://runbooks.example.com/5xx",
	}
	if !maps.Equal(firing.Annotations, wantAnnotations) {
		t.Errorf("annotations = %v, want %v", firing.Annotations, wantAnnotations)
	}
	// Four intervals of two minutes after the evaluation.
	if !firing.StartsAt.Equal(amTriggered) || !firing.EndsAt.Equal(amEvaluated.Add(8*time.Minute)) {
		t.Errorf("firing startsAt %v endsAt %v, want the episode start and eight minutes after the evaluation", firing.StartsAt, firing.EndsAt)
	}
	if firing.GeneratorURL != "https://logchef.example.com/logs/alerts/42?source=7" {
		t.Errorf("generatorURL = %q", firing.GeneratorURL)
	}

	// A resend of a later evaluation keeps the episode's start and moves the end.
	resend := amMessage(EventFiring)
	resend.EvaluatedAt = amEvaluated.Add(2 * time.Minute)
	again, err := alertmanagerAlertOf(extra, resend, now)
	if err != nil {
		t.Fatal(err)
	}
	if !again.StartsAt.Equal(firing.StartsAt) || !again.EndsAt.Equal(firing.EndsAt.Add(2*time.Minute)) || !maps.Equal(again.Labels, firing.Labels) {
		t.Errorf("resend = %+v, want the same start and labels, and an end two minutes later", again)
	}

	resolved, err := alertmanagerAlertOf(extra, amMessage(EventResolved), now)
	if err != nil {
		t.Fatal(err)
	}
	if !resolved.StartsAt.Equal(amTriggered) || !resolved.EndsAt.Equal(amEvaluated.Add(time.Minute)) {
		t.Errorf("resolved startsAt %v endsAt %v, want the episode start and the resolve time", resolved.StartsAt, resolved.EndsAt)
	}
	if got := resolved.Annotations["summary"]; got != "High error rate [service.name=checkout]: resolved, value 12" {
		t.Errorf("resolved summary = %q", got)
	}
	if !maps.Equal(resolved.Labels, wantLabels) {
		t.Errorf("resolved labels = %v, want the firing labels", resolved.Labels)
	}

	noData, err := alertmanagerAlertOf(nil, amMessage(EventNoData), now)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := noData.Annotations["value"]; ok || noData.Annotations["summary"] != "High error rate [service.name=checkout]: no data" {
		t.Errorf("no-data annotations = %v", noData.Annotations)
	}

	// A message queued without an evaluation time is valid from the send.
	old := amMessage(EventFiring)
	old.EvaluatedAt = time.Time{}
	fallback, err := alertmanagerAlertOf(nil, old, now)
	if err != nil || !fallback.EndsAt.Equal(now.Add(8*time.Minute)) {
		t.Errorf("endsAt without an evaluation time = %v, %v; want eight minutes after the send", fallback.EndsAt, err)
	}

	if _, err := alertmanagerAlertOf(nil, Message{Event: EventFiring}, now); err == nil {
		t.Error("a message without version 2 content rendered")
	}
}

// TestAlertmanagerAlertAccepted: what Alertmanager would reject is left out
// or clamped. A generatorURL that is not an absolute http(s) URL is dropped,
// and a resolve never ends before it starts.
func TestAlertmanagerAlertAccepted(t *testing.T) {
	now := amEvaluated.Add(time.Hour)
	for raw, want := range map[string]string{
		"":                                   "",
		"/logs/alerts/42":                    "",
		"logchef.example.com/logs/alerts/42": "",
		"ftp://logchef.example.com/alerts":   "",
		"http://%zz":                         "",
		"http://logchef.local:5173/alerts/1": "http://logchef.local:5173/alerts/1",
	} {
		msg := amMessage(EventFiring)
		msg.Webhook.URL = raw
		alert, err := alertmanagerAlertOf(nil, msg, now)
		if err != nil || alert.GeneratorURL != want {
			t.Errorf("generatorURL of %q = %q, %v; want %q", raw, alert.GeneratorURL, err, want)
		}
	}

	resolve := amMessage(EventResolved)
	early := amTriggered.Add(-time.Second)
	resolve.Webhook.Instances[0].ResolvedAt = &early
	alert, err := alertmanagerAlertOf(nil, resolve, now)
	if err != nil || !alert.EndsAt.Equal(amTriggered) || !alert.StartsAt.Equal(amTriggered) {
		t.Errorf("resolve before its start = %v to %v, %v; want it to end at its start", alert.StartsAt, alert.EndsAt, err)
	}
}

func TestAlertmanagerLabelName(t *testing.T) {
	for in, want := range map[string]string{"service": "service", "service.name": "service_name", "k8s-pod": "k8s_pod", "1st": "_st", "": ""} {
		if got := alertmanagerLabelName(in); got != want {
			t.Errorf("alertmanagerLabelName(%q) = %q, want %q", in, got, want)
		}
	}
}

// amReceiver stands in for one Alertmanager: it answers with status and
// keeps each request.
type amReceiver struct {
	*httptest.Server
	mu       sync.Mutex
	requests []*http.Request
	bodies   [][]alertmanagerAlert
}

func newAMReceiver(t *testing.T, status int, answer string) *amReceiver {
	t.Helper()
	r := &amReceiver{}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var alerts []alertmanagerAlert
		raw, _ := io.ReadAll(req.Body)
		if err := json.Unmarshal(raw, &alerts); err != nil {
			t.Errorf("body %s: %v", raw, err)
		}
		r.mu.Lock()
		r.requests = append(r.requests, req)
		r.bodies = append(r.bodies, alerts)
		r.mu.Unlock()
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(r.Close)
	return r
}

func (r *amReceiver) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.requests)
}

func testAlertmanagerSender(t *testing.T, logger *slog.Logger) *AlertmanagerSender {
	t.Helper()
	web := NewWebhookSender(WebhookSenderOptions{AllowedHosts: webhookTestAllowlist(t, "127.0.0.1"), Logger: logger})
	t.Cleanup(web.client.CloseIdleConnections)
	return &AlertmanagerSender{http: web, logger: logger}
}

func amDest(auth, secret string, urls ...string) *models.NotificationDestination {
	return &models.NotificationDestination{
		Name: "alertmanager", Type: models.DestinationTypeAlertmanager, IsActive: true, Secret: secret,
		Config: models.DestinationConfig{URLs: urls, Labels: map[string]string{"cluster": "prod"}, Auth: auth},
	}
}

// fresh is a firing message evaluated now, so its validity has not ended.
func fresh(event Event) Message {
	msg := amMessage(event)
	msg.EvaluatedAt = time.Now()
	return msg
}

func TestAlertmanagerSenderPostsToEachURL(t *testing.T) {
	var logs bytes.Buffer
	sender := testAlertmanagerSender(t, slog.New(slog.NewTextHandler(&logs, nil)))
	up := newAMReceiver(t, http.StatusOK, "")
	down := newAMReceiver(t, http.StatusServiceUnavailable, "cluster not ready")
	// The failing URL comes first, so a failure cannot stop the next send.
	dest := amDest(models.AlertmanagerAuthBearer, "s3cret-token", down.URL, up.URL+"/prefix")

	if err := sender.Send(t.Context(), dest, "", 7, fresh(EventFiring)); err != nil {
		t.Fatalf("send with one Alertmanager up = %v, want success", err)
	}
	if down.count() != 1 || up.count() != 1 {
		t.Fatalf("requests: down %d, up %d; want one each", down.count(), up.count())
	}
	request := up.requests[0]
	if request.Method != http.MethodPost || request.URL.Path != "/prefix/api/v2/alerts" {
		t.Errorf("request %s %s, want POST /prefix/api/v2/alerts", request.Method, request.URL.Path)
	}
	if got := request.Header.Get("Authorization"); got != "Bearer s3cret-token" {
		t.Errorf("Authorization = %q", got)
	}
	if request.Header.Get("Logchef-Delivery-Id") != "" {
		t.Error("an Alertmanager request carries Logchef-Delivery-Id")
	}
	if alerts := up.bodies[0]; len(alerts) != 1 || alerts[0].Labels["cluster"] != "prod" || alerts[0].Labels["alertname"] != "High error rate" {
		t.Errorf("body = %+v, want one alert with the destination's labels", alerts)
	}
	if !strings.Contains(logs.String(), "alertmanager delivery failed") || !strings.Contains(logs.String(), down.Listener.Addr().String()) {
		t.Errorf("logs = %s, want the failing Alertmanager logged", logs.String())
	}
	if strings.Contains(logs.String(), "s3cret-token") {
		t.Errorf("logs leak the token: %s", logs.String())
	}

	// A test must reach every Alertmanager.
	err := sender.Send(t.Context(), dest, "", 0, fresh(EventTest))
	if err == nil || !strings.Contains(err.Error(), down.Listener.Addr().String()) || !strings.Contains(err.Error(), "status 503") {
		t.Errorf("test send with one Alertmanager down = %v, want an error naming it", err)
	}
}

func TestAlertmanagerSenderFailures(t *testing.T) {
	sender := testAlertmanagerSender(t, slog.New(slog.NewTextHandler(io.Discard, nil)))
	unavailable := newAMReceiver(t, http.StatusServiceUnavailable, "")
	invalid := newAMReceiver(t, http.StatusBadRequest, `{"code":400,"message":"bad alert from user:hunter2, Basic dXNlcjpodW50ZXIy"}`)
	unauthorized := newAMReceiver(t, http.StatusUnauthorized, "")

	// No failure is retried: a firing alert is sent again by the next
	// evaluation, and a failed resolve ends at the alert's own endsAt.
	for _, event := range []Event{EventFiring, EventNoData, EventResolved} {
		if err := sender.Send(t.Context(), amDest("", "", unavailable.URL), "", 1, fresh(event)); err == nil || !IsPermanent(err) || !strings.Contains(err.Error(), "status 503") {
			t.Errorf("%s with Alertmanager unavailable = %v, want a permanent error", event, err)
		}
	}
	err := sender.Send(t.Context(), amDest("", "", unavailable.URL, invalid.URL), "", 1, fresh(EventFiring))
	if err == nil || !IsPermanent(err) {
		t.Errorf("one 503 and one 400 = %v, want a permanent error", err)
	}
	err = sender.Send(t.Context(), amDest(models.AlertmanagerAuthBasic, "user:hunter2", invalid.URL, unauthorized.URL), "", 1, fresh(EventResolved))
	if err == nil || !IsPermanent(err) || !strings.Contains(err.Error(), "status 401") || !strings.Contains(err.Error(), "bad alert") {
		t.Errorf("two permanent failures = %v, want a permanent error with both", err)
	}
	if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "dXNlcjpodW50ZXIy") {
		t.Errorf("error leaks the credential: %v", err)
	}
	if got := invalid.requests[1].Header.Get("Authorization"); got != "Basic dXNlcjpodW50ZXIy" {
		t.Errorf("basic Authorization = %q", got)
	}

	before := unavailable.count()
	stale := amMessage(EventFiring)
	stale.EvaluatedAt = time.Now().Add(-time.Hour)
	if err := sender.Send(t.Context(), amDest("", "", unavailable.URL), "", 1, stale); err == nil || !IsPermanent(err) || !strings.Contains(err.Error(), "expired") {
		t.Errorf("stale firing = %v, want a permanent error", err)
	}
	if unavailable.count() != before {
		t.Error("a stale firing was posted")
	}
	// A resolve is sent whatever its age.
	ok := newAMReceiver(t, http.StatusOK, "")
	if err := sender.Send(t.Context(), amDest("", "", ok.URL), "", 1, amMessage(EventResolved)); err != nil || ok.count() != 1 {
		t.Errorf("old resolve = %v with %d requests, want sent", err, ok.count())
	}
}

func TestNormalizeAlertmanagerConfig(t *testing.T) {
	got, err := NormalizeAlertmanagerConfig(models.DestinationConfig{
		URLs:   []string{" http://am-0:9093/ ", "", "http://am-0:9093", "https://am.example.com/alertmanager"},
		Labels: map[string]string{" team ": " payments "},
		Auth:   models.AlertmanagerAuthBearer,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := models.DestinationConfig{URLs: []string{"http://am-0:9093", "https://am.example.com/alertmanager"}, Labels: map[string]string{"team": "payments"}, Auth: "bearer"}
	if strings.Join(got.URLs, " ") != strings.Join(want.URLs, " ") || !maps.Equal(got.Labels, want.Labels) || got.Auth != want.Auth {
		t.Errorf("normalized = %+v, want %+v", got, want)
	}

	tooMany := make([]string, MaxAlertmanagerURLs+1)
	for i := range tooMany {
		tooMany[i] = "http://am-" + string(rune('a'+i)) + ":9093"
	}
	for name, config := range map[string]models.DestinationConfig{
		"no URL":         {},
		"too many URLs":  {URLs: tooMany},
		"relative URL":   {URLs: []string{"am-0:9093"}},
		"ftp URL":        {URLs: []string{"ftp://am-0"}},
		"credentials":    {URLs: []string{"http://user:pass@am-0:9093"}},
		"query":          {URLs: []string{"http://am-0:9093?x=1"}},
		"empty query":    {URLs: []string{"http://am-0:9093?"}},
		"empty fragment": {URLs: []string{"http://am-0:9093#"}},
		"bad label name": {URLs: []string{"http://am-0:9093"}, Labels: map[string]string{"service.name": "x"}},
		"empty label":    {URLs: []string{"http://am-0:9093"}, Labels: map[string]string{"team": " "}},
		"unknown auth":   {URLs: []string{"http://am-0:9093"}, Auth: "digest"},
	} {
		_, err := NormalizeAlertmanagerConfig(config)
		if err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "pass") {
			t.Errorf("%s: error %q echoes the credential", name, err)
		}
	}

	for _, tc := range []struct {
		auth, secret string
		ok           bool
	}{
		{models.AlertmanagerAuthBearer, "token", true},
		{models.AlertmanagerAuthBasic, "user:pass", true},
		{models.AlertmanagerAuthBasic, "user:", true},
		{models.AlertmanagerAuthBasic, "no-colon", false},
		{models.AlertmanagerAuthBasic, ":pass", false},
		{models.AlertmanagerAuthBearer, "line\nbreak", false},
	} {
		if err := ValidateAlertmanagerSecret(tc.auth, tc.secret); (err == nil) != tc.ok {
			t.Errorf("ValidateAlertmanagerSecret(%q, %q) = %v, want ok=%t", tc.auth, tc.secret, err, tc.ok)
		}
	}
}
