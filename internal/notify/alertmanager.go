package notify

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/mr-karan/logchef/pkg/models"
)

// alertmanagerAlertsPath is the API v2 endpoint, under each base URL.
const alertmanagerAlertsPath = "/api/v2/alerts"

// A firing alert stays valid for four times the longer of the rule's
// frequency and one minute after its evaluation, as Prometheus keeps it for
// four times the longer of its evaluation interval and resend delay.
// Alertmanager resolves an alert whose endsAt passes without a resend.
const (
	alertmanagerValidIntervals = 4
	alertmanagerMinInterval    = time.Minute
)

// AlertmanagerSender posts a message as one alert to every URL of an
// Alertmanager destination. Alertmanager tells alerts apart by their labels:
// the destination's labels, then the rule's labels, the group values, the
// severity and the rule name as alertname, each overriding the one before.
//
// A send succeeds when at least one Alertmanager accepts the alert, as
// Prometheus counts it: the members of a cluster share their notifications,
// and the next evaluation's resend reaches a member that was down. A failure
// at the other URLs is logged. A test send needs every URL to accept.
type AlertmanagerSender struct {
	http   httpPoster
	logger *slog.Logger
}

// NewAlertmanagerSender posts through web's client, so Alertmanager follows
// the webhook address policy and request timeout.
func NewAlertmanagerSender(web *DynamicWebhookSender, logger *slog.Logger) *AlertmanagerSender {
	return &AlertmanagerSender{http: web, logger: logger.With("component", "alertmanager_sender")}
}

type alertmanagerAlert struct {
	Labels       map[string]string `json:"labels"`
	Annotations  map[string]string `json:"annotations"`
	StartsAt     time.Time         `json:"startsAt"`
	EndsAt       time.Time         `json:"endsAt"`
	GeneratorURL string            `json:"generatorURL,omitempty"`
}

// Send posts msg to each URL of dest. Alertmanager answers 200. A failure is
// final, never retried: a retrying row would hold back the later rows of its
// group, while the next evaluation's resend delivers a firing alert again,
// and an alert whose resolve failed ends at its own endsAt. A firing alert
// whose validity ended before the send is not sent, because Alertmanager
// would take it as resolved.
func (s *AlertmanagerSender) Send(ctx context.Context, dest *models.NotificationDestination, _ string, _ int64, msg Message) error {
	now := time.Now()
	alert, err := alertmanagerAlertOf(dest.Config.Labels, msg, now)
	if err != nil {
		return Permanent(fmt.Errorf("alertmanager delivery failed: %w", err))
	}
	if msg.Event != EventResolved && !alert.EndsAt.After(now) {
		return Permanent(errors.New("alertmanager delivery skipped: the alert expired before it could be sent; a later evaluation sends it again"))
	}
	body, err := json.Marshal([]alertmanagerAlert{alert})
	if err != nil {
		return Permanent(fmt.Errorf("alertmanager delivery failed: %w", err))
	}
	header := alertmanagerAuthHeader(dest)
	accepted := 0
	var failures []error
	for _, base := range dest.Config.URLs {
		host := base
		if parsed, err := url.Parse(base); err == nil {
			host = parsed.Host
		}
		answer, err := s.http.post(ctx, dest.Name, base+alertmanagerAlertsPath, header, body)
		if err == nil && !answer.ok() {
			err = answer.err(alertmanagerErrorMessage(answer.body, dest))
		}
		if err != nil {
			s.logger.Warn("alertmanager delivery failed", "destination", dest.Name, "alertmanager", host, "error", err)
			failures = append(failures, fmt.Errorf("%s: %w", host, err))
			continue
		}
		accepted++
	}
	if len(failures) == 0 || (accepted > 0 && msg.Event != EventTest) {
		return nil
	}
	return Permanent(fmt.Errorf("alertmanager delivery failed: %w", joinFailures(failures)))
}

// joinFailures is one error for the failures at several URLs. A single
// failure keeps its chain.
func joinFailures(failures []error) error {
	if len(failures) == 1 {
		return failures[0]
	}
	texts := make([]string, len(failures))
	for i, err := range failures {
		texts[i] = err.Error()
	}
	return errors.New(strings.Join(texts, "; "))
}

// alertmanagerAuthHeader is the Authorization header of dest's credential.
// A basic auth secret is user:password, which is what the header encodes.
func alertmanagerAuthHeader(dest *models.NotificationDestination) http.Header {
	switch dest.Config.Auth {
	case models.AlertmanagerAuthBearer:
		return http.Header{"Authorization": {"Bearer " + dest.Secret}}
	case models.AlertmanagerAuthBasic:
		return http.Header{"Authorization": {"Basic " + base64.StdEncoding.EncodeToString([]byte(dest.Secret))}}
	}
	return nil
}

// alertmanagerErrorMessage is the excerpt of an error body, with the
// credential, and the encoded user:password of basic auth, masked in case a
// proxy in front echoes it.
func alertmanagerErrorMessage(body string, dest *models.NotificationDestination) string {
	if dest.Secret == "" {
		return body
	}
	body = strings.ReplaceAll(body, dest.Secret, "[credential]")
	if dest.Config.Auth == models.AlertmanagerAuthBasic {
		body = strings.ReplaceAll(body, base64.StdEncoding.EncodeToString([]byte(dest.Secret)), "[credential]")
		if _, password, ok := strings.Cut(dest.Secret, ":"); ok && password != "" {
			body = strings.ReplaceAll(body, password, "[credential]")
		}
	}
	return body
}

// alertmanagerAlertOf renders msg as an Alertmanager alert. startsAt is the
// start of the episode, the same for every send of it. endsAt is the resolve
// time of a resolved message, and the end of a firing one's validity.
func alertmanagerAlertOf(extraLabels map[string]string, msg Message, now time.Time) (alertmanagerAlert, error) {
	c := msg.Webhook
	if c == nil || len(c.Instances) == 0 {
		return alertmanagerAlert{}, errors.New("the message has no alert content")
	}
	rule, instance := c.Alert, c.Instances[0]
	alert := alertmanagerAlert{
		Labels:      alertmanagerLabels(extraLabels, c),
		Annotations: alertmanagerAnnotations(msg.Event, c),
		StartsAt:    instance.TriggeredAt.UTC(),
	}
	if alert.StartsAt.IsZero() {
		alert.StartsAt = now.UTC()
	}
	// Alertmanager rejects a generatorURL that is not an absolute URL.
	if u, err := url.Parse(c.URL); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
		alert.GeneratorURL = c.URL
	}
	if msg.Event == EventResolved {
		alert.EndsAt = now.UTC()
		if instance.ResolvedAt != nil {
			alert.EndsAt = instance.ResolvedAt.UTC()
		}
		// Alertmanager rejects an alert that ends before it starts.
		if alert.EndsAt.Before(alert.StartsAt) {
			alert.EndsAt = alert.StartsAt
		}
		return alert, nil
	}
	evaluated := msg.EvaluatedAt
	if evaluated.IsZero() {
		evaluated = now
	}
	interval := max(time.Duration(rule.FrequencySeconds)*time.Second, alertmanagerMinInterval)
	alert.EndsAt = evaluated.Add(alertmanagerValidIntervals * interval).UTC()
	return alert, nil
}

// alertmanagerLabels are the destination's labels, then the rule's labels
// and the group values, each set overriding the one before, then severity and
// alertname. A label without a value is left out, as Prometheus does.
func alertmanagerLabels(extra map[string]string, c *WebhookContent) map[string]string {
	group := c.Instances[0].Group
	labels := make(map[string]string, len(extra)+len(c.Alert.Labels)+len(group)+2)
	for _, set := range []map[string]string{extra, c.Alert.Labels, group} {
		for _, name := range slices.Sorted(maps.Keys(set)) {
			if key := alertmanagerLabelName(name); key != "" && set[name] != "" {
				labels[key] = set[name]
			}
		}
	}
	if c.Severity != "" {
		labels["severity"] = c.Severity
	}
	labels["alertname"] = c.Alert.Name
	return labels
}

// alertmanagerAnnotations are a summary, the description, value, threshold
// and source, then the rule's own annotations, such as a summary or a
// runbook_url, which win.
func alertmanagerAnnotations(event Event, c *WebhookContent) map[string]string {
	rule, instance := c.Alert, c.Instances[0]
	name := rule.Name
	if len(instance.Group) > 0 {
		name += " [" + formatGroupValues(instance.Group) + "]"
	}
	threshold := thresholdText(rule.ThresholdOperator, rule.ThresholdValue)
	annotations := map[string]string{"threshold": threshold}
	value := ""
	if instance.Value != nil && instance.Status != InstanceNoData {
		value = formatNumber(*instance.Value)
		annotations["value"] = value
	}
	switch {
	case event == EventResolved && value != "":
		annotations["summary"] = fmt.Sprintf("%s: resolved, value %s", name, value)
	case event == EventResolved:
		annotations["summary"] = name + ": resolved"
	case value == "":
		annotations["summary"] = name + ": no data"
	default:
		annotations["summary"] = fmt.Sprintf("%s: value %s %s", name, value, threshold)
	}
	if rule.Description != "" {
		annotations["description"] = rule.Description
	}
	if rule.SourceName != "" {
		annotations["source"] = rule.SourceName
	}
	maps.Copy(annotations, rule.Annotations)
	return annotations
}

// alertmanagerLabelName makes name a Prometheus label name: each character
// other than a letter, a digit or an underscore, and a leading digit, become
// an underscore, so a group column such as service.name is service_name.
func alertmanagerLabelName(name string) string {
	var b strings.Builder
	for i, r := range name {
		switch {
		case r == '_', r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', i > 0 && r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}
