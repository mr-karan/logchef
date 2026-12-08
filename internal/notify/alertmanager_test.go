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
		"logchef_rule_id": "42", "logchef_group": groupHash(map[string]string{"service.name": "checkout"}),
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

	// The send counts as sent, and names the URL that failed.
	err := sender.Send(t.Context(), dest, "", 7, fresh(EventFiring))
	if err == nil || !isPartial(err) || IsPermanent(err) || !strings.Contains(err.Error(), down.Listener.Addr().String()) || !strings.Contains(err.Error(), "1 of 2") {
		t.Fatalf("send with one Alertmanager up = %v, want a partial success naming the failed URL", err)
	}
	if out := outcome(1, err); out.Status != models.DeliverySent || !strings.Contains(out.Error, down.Listener.Addr().String()) {
		t.Errorf("outcome of a partial send = %+v, want sent with the failed URL", out)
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
	err = sender.Send(t.Context(), dest, "", 0, fresh(EventTest))
	if err == nil || !strings.Contains(err.Error(), down.Listener.Addr().String()) || !strings.Contains(err.Error(), "status 503") {
		t.Errorf("test send with one Alertmanager down = %v, want an error naming it", err)
	}
}

func TestAlertmanagerSenderFailures(t *testing.T) {
	sender := testAlertmanagerSender(t, slog.New(slog.NewTextHandler(io.Discard, nil)))
	unavailable := newAMReceiver(t, http.StatusServiceUnavailable, "")
	invalid := newAMReceiver(t, http.StatusBadRequest, `{"code":400,"message":"bad alert from user:hunter2, Basic dXNlcjpodW50ZXIy"}`)
	unauthorized := newAMReceiver(t, http.StatusUnauthorized, "")

	// A firing failure is not retried: the next evaluation sends it again.
	for _, event := range []Event{EventFiring, EventNoData} {
		if err := sender.Send(t.Context(), amDest("", "", unavailable.URL), "", 1, fresh(event)); err == nil || !IsPermanent(err) || !strings.Contains(err.Error(), "status 503") {
			t.Errorf("%s with Alertmanager unavailable = %v, want a permanent error", event, err)
		}
	}
	// A recent resolve is retried in a minute, or it stays firing until its
	// endsAt, four rule intervals later.
	recent := amMessage(EventResolved)
	resolvedAt := time.Now().Add(-time.Minute)
	recent.Webhook.Instances[0].ResolvedAt = &resolvedAt
	err := sender.Send(t.Context(), amDest("", "", unavailable.URL), "", 1, recent)
	if err == nil || IsPermanent(err) || !strings.Contains(err.Error(), "status 503") {
		t.Errorf("recent resolve with Alertmanager unavailable = %v, want a retry", err)
	}
	if out := outcome(1, err); out.Status != models.DeliveryPending || out.RetryAfter != alertmanagerResolveRetry {
		t.Errorf("outcome of a refused resolve = %+v, want a retry in %v", out, alertmanagerResolveRetry)
	}
	// Past the window, or refused for good, a resolve fails.
	if err := sender.Send(t.Context(), amDest("", "", unavailable.URL), "", 1, amMessage(EventResolved)); err == nil || !IsPermanent(err) {
		t.Errorf("old resolve with Alertmanager unavailable = %v, want a permanent error", err)
	}
	if err := sender.Send(t.Context(), amDest("", "", invalid.URL), "", 1, recent); err == nil || !IsPermanent(err) {
		t.Errorf("recent resolve refused with 400 = %v, want a permanent error", err)
	}
	err = sender.Send(t.Context(), amDest("", "", unavailable.URL, invalid.URL), "", 1, fresh(EventFiring))
	if err == nil || !IsPermanent(err) || !strings.Contains(err.Error(), "bad alert") {
		t.Errorf("one 503 and one 400 = %v, want a permanent error", err)
	}
	// An authenticated destination's errors carry the status only.
	err = sender.Send(t.Context(), amDest(models.AlertmanagerAuthBasic, "user:hunter2", invalid.URL, unauthorized.URL), "", 1, fresh(EventResolved))
	if err == nil || !IsPermanent(err) || !strings.Contains(err.Error(), "status 401") || !strings.Contains(err.Error(), "status 400") || strings.Contains(err.Error(), "bad alert") {
		t.Errorf("two permanent failures = %v, want a permanent error with both statuses and no body", err)
	}
	if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "dXNlcjpodW50ZXIy") {
		t.Errorf("error leaks the credential: %v", err)
	}
	if got := invalid.requests[len(invalid.requests)-1].Header.Get("Authorization"); got != "Basic dXNlcjpodW50ZXIy" {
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
		"reserved label": {URLs: []string{"http://am-0:9093"}, Labels: map[string]string{"logchef_rule_id": "1"}},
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

// TestAlertmanagerIdentityLabels: alerts that Alertmanager must keep apart
// have different labels, and no destination label, rule label or group
// value can set a logchef_ label.
func TestAlertmanagerIdentityLabels(t *testing.T) {
	now := amEvaluated.Add(10 * time.Second)
	labelsOf := func(msg Message, extra map[string]string) map[string]string {
		t.Helper()
		alert, err := alertmanagerAlertOf(extra, msg, now)
		if err != nil {
			t.Fatal(err)
		}
		return alert.Labels
	}

	// Two rules with the same name and severity, on different sources.
	other := amMessage(EventFiring)
	other.Webhook.Alert.ID, other.Webhook.Alert.SourceName = 43, "other-logs"
	first, second := labelsOf(amMessage(EventFiring), nil), labelsOf(other, nil)
	if maps.Equal(first, second) || second["logchef_rule_id"] != "43" {
		t.Errorf("two rules share labels %v", first)
	}

	// A rule grouped by severity: the rule's severity wins the label, and
	// the group hash keeps the groups apart.
	bySeverity := func(value string) Message {
		msg := amMessage(EventFiring)
		msg.Webhook.Instances[0].Group = map[string]string{"severity": value}
		return msg
	}
	low, high := labelsOf(bySeverity("low"), nil), labelsOf(bySeverity("high"), nil)
	if low["severity"] != "critical" || high["severity"] != "critical" {
		t.Errorf("severity labels %q and %q, want the rule's", low["severity"], high["severity"])
	}
	if maps.Equal(low, high) {
		t.Errorf("groups severity=low and severity=high share labels %v", low)
	}

	// Nothing else sets a logchef_ label.
	spoof := amMessage(EventFiring)
	spoof.Webhook.Alert.Labels = map[string]string{"logchef_rule_id": "1", "logchef_test": "true"}
	spoof.Webhook.Instances[0].Group = map[string]string{"logchef_group": "x", "service.name": "checkout"}
	got := labelsOf(spoof, map[string]string{"logchef_rule_id": "2", "logchef_extra": "y"})
	if got["logchef_rule_id"] != "42" || got["logchef_group"] != groupHash(spoof.Webhook.Instances[0].Group) {
		t.Errorf("spoofed identity labels = %v", got)
	}
	for _, name := range []string{"logchef_test", "logchef_extra"} {
		if _, ok := got[name]; ok {
			t.Errorf("label %s set by a rule or destination: %v", name, got)
		}
	}
	// An ungrouped rule has no group label.
	ungrouped := amMessage(EventFiring)
	ungrouped.Webhook.Instances[0].Group = nil
	if _, ok := labelsOf(ungrouped, nil)["logchef_group"]; ok {
		t.Error("an ungrouped rule has a logchef_group label")
	}
}

// TestAlertmanagerTestAlertIsResolved: a test alert starts and ends now, so
// Alertmanager routes it but notifies no one, and is labelled a test.
func TestAlertmanagerTestAlertIsResolved(t *testing.T) {
	now := time.Now()
	msg := amMessage(EventTest)
	msg.Webhook.Alert.ID = 0
	alert, err := alertmanagerAlertOf(map[string]string{"team": "payments"}, msg, now)
	if err != nil {
		t.Fatal(err)
	}
	if !alert.StartsAt.Equal(now.UTC()) || !alert.EndsAt.Equal(alert.StartsAt) {
		t.Errorf("test alert %v to %v, want it to start and end now", alert.StartsAt, alert.EndsAt)
	}
	if alert.Labels["logchef_test"] != "true" || alert.Labels["team"] != "payments" {
		t.Errorf("test labels = %v, want logchef_test and the destination's labels", alert.Labels)
	}
	if _, ok := alert.Labels["logchef_rule_id"]; ok {
		t.Errorf("test labels = %v, want no rule id", alert.Labels)
	}
	if !strings.Contains(alert.Annotations["summary"], "test") {
		t.Errorf("test summary = %q", alert.Annotations["summary"])
	}
}

// TestAlertmanagerAnnotationNames: annotation names follow the label name
// rules, which classic-mode Alertmanager enforces on both, and a name already
// valid wins a clash.
func TestAlertmanagerAnnotationNames(t *testing.T) {
	msg := amMessage(EventFiring)
	msg.Webhook.Alert.Annotations = map[string]string{
		"runbook.url": "https://dotted.example.com", "runbook_url": "https://plain.example.com",
		"dashboard-link": "https://grafana.example.com", "1st": "first", "empty": "",
	}
	alert, err := alertmanagerAlertOf(nil, msg, amEvaluated)
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range alert.Annotations {
		if alertmanagerLabelName(name) != name {
			t.Errorf("annotation %q=%q is not a valid name", name, value)
		}
	}
	if alert.Annotations["runbook_url"] != "https://plain.example.com" || alert.Annotations["dashboard_link"] != "https://grafana.example.com" || alert.Annotations["_st"] != "first" {
		t.Errorf("annotations = %v", alert.Annotations)
	}
	if _, ok := alert.Annotations["empty"]; ok {
		t.Error("an empty annotation was sent")
	}
}

// TestAlertmanagerSenderPostsInParallel: a hung Alertmanager does not hold
// back the post to the next URL.
func TestAlertmanagerSenderPostsInParallel(t *testing.T) {
	sender := testAlertmanagerSender(t, slog.New(slog.NewTextHandler(io.Discard, nil)))
	release := make(chan struct{})
	hung := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(hung.Close)
	t.Cleanup(func() { close(release) })
	up := newAMReceiver(t, http.StatusOK, "")

	done := make(chan error, 1)
	go func() { done <- sender.Send(t.Context(), amDest("", "", hung.URL, up.URL), "", 1, fresh(EventFiring)) }()
	deadline := time.Now().Add(3 * time.Second)
	for up.count() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if up.count() != 1 {
		t.Fatal("the second Alertmanager got nothing while the first hung")
	}
	select {
	case err := <-done:
		t.Fatalf("send returned %v while a post hung", err)
	default:
	}
	release <- struct{}{}
	if err := <-done; err == nil || !isPartial(err) {
		t.Errorf("send = %v, want a partial success", err)
	}
}

// TestAlertmanagerErrorHidesEchoedCredential: a proxy that echoes the
// Authorization header in a long error body leaks no part of it, even where
// the body excerpt would cut the credential.
func TestAlertmanagerErrorHidesEchoedCredential(t *testing.T) {
	const token = "tok-0123456789abcdefghijklmnopqrstuvwxyz"
	for pad := maxWebhookResponseBytes - 40; pad < maxWebhookResponseBytes; pad += 7 {
		echo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, strings.Repeat("x", pad)+" got "+r.Header.Get("Authorization"))
		}))
		sender := testAlertmanagerSender(t, slog.New(slog.NewTextHandler(io.Discard, nil)))
		err := sender.Send(t.Context(), amDest(models.AlertmanagerAuthBearer, token, echo.URL), "", 1, fresh(EventFiring))
		echo.Close()
		if err == nil || !strings.Contains(err.Error(), "status 401") {
			t.Fatalf("pad %d: send = %v, want a 401", pad, err)
		}
		if strings.Contains(err.Error(), "tok-") || strings.Contains(err.Error(), "xxxx") {
			t.Errorf("pad %d: error carries the echoed body: %v", pad, err)
		}
	}
}

// TestAlertmanagerDenialNamesType: an address outside the allowed hosts is
// refused as an Alertmanager destination, not a webhook.
func TestAlertmanagerDenialNamesType(t *testing.T) {
	web := NewWebhookSender(WebhookSenderOptions{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	t.Cleanup(web.client.CloseIdleConnections)
	sender := &AlertmanagerSender{http: web, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	up := newAMReceiver(t, http.StatusOK, "")
	err := sender.Send(t.Context(), amDest("", "", up.URL), "", 1, fresh(EventFiring))
	if err == nil || !strings.Contains(err.Error(), "alertmanager destination is not allowed") || strings.Contains(err.Error(), "webhook destination") {
		t.Errorf("send to a private address = %v, want an Alertmanager denial", err)
	}
	if up.count() != 0 {
		t.Error("a denied address was posted to")
	}
}

// TestAlertmanagerResolveRetryWindow: a resolve's last retry is due by the
// end of its window, never after it.
func TestAlertmanagerResolveRetryWindow(t *testing.T) {
	sender := testAlertmanagerSender(t, slog.New(slog.NewTextHandler(io.Discard, nil)))
	unavailable := newAMReceiver(t, http.StatusServiceUnavailable, "")
	resolveAt := func(age time.Duration) Message {
		msg := amMessage(EventResolved)
		at := time.Now().Add(-age)
		msg.Webhook.Instances[0].ResolvedAt = &at
		return msg
	}
	err := sender.Send(t.Context(), amDest("", "", unavailable.URL), "", 1, resolveAt(alertmanagerResolveWindow-10*time.Second))
	if out := outcome(1, err); out.Status != models.DeliveryPending || out.RetryAfter <= 0 || out.RetryAfter > 10*time.Second {
		t.Errorf("resolve with 10s of its window left = %+v, want a retry within those 10s", out)
	}
	err = sender.Send(t.Context(), amDest("", "", unavailable.URL), "", 1, resolveAt(alertmanagerResolveWindow-500*time.Millisecond))
	if err == nil || !IsPermanent(err) {
		t.Errorf("resolve with under a second of its window left = %v, want a permanent error", err)
	}
}

// TestAlertmanagerFailureNamesEveryURL: long answers do not push a later
// failed URL out of the stored error, and the destination's error leaves
// the answers out.
func TestAlertmanagerFailureNamesEveryURL(t *testing.T) {
	sender := testAlertmanagerSender(t, slog.New(slog.NewTextHandler(io.Discard, nil)))
	echo := `{"error":"invalid label value tenant=secret-tenant ` + strings.Repeat("x", 300) + `"}`
	receivers := []*amReceiver{newAMReceiver(t, http.StatusBadRequest, echo), newAMReceiver(t, http.StatusBadRequest, echo), newAMReceiver(t, http.StatusBadRequest, echo)}
	urls := make([]string, len(receivers))
	for i, r := range receivers {
		urls[i] = r.URL
	}
	err := sender.Send(t.Context(), amDest("", "", urls...), "", 1, fresh(EventFiring))
	stored, summary := outcome(1, err).Error, DestinationError(err)
	for _, r := range receivers {
		host := r.Listener.Addr().String()
		if !strings.Contains(stored, host) || !strings.Contains(summary, host+": status 400") {
			t.Errorf("stored %q / summary %q, want %s in both", stored, summary, host)
		}
	}
	if !strings.Contains(stored, "secret-tenant") || len(stored) > maxDeliveryErrorBytes {
		t.Errorf("stored error = %q (%d bytes), want each answer cut within the limit", stored, len(stored))
	}
	if strings.Contains(summary, "secret-tenant") || strings.Contains(summary, "xxx") {
		t.Errorf("destination error = %q, want no answer body", summary)
	}

	partial := []string{newAMReceiver(t, http.StatusOK, "").URL, receivers[0].URL}
	err = sender.Send(t.Context(), amDest("", "", partial...), "", 1, fresh(EventFiring))
	if summary := DestinationError(err); !strings.Contains(summary, "1 of 2") || strings.Contains(summary, "secret-tenant") {
		t.Errorf("partial destination error = %q", summary)
	}
}
