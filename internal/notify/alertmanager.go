package notify

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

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

// A resolve that no Alertmanager accepted, for a reason a retry can fix, is
// tried again every alertmanagerResolveRetry while the resolve is younger
// than alertmanagerResolveWindow, as Prometheus keeps sending a resolved
// alert for some minutes. Without it the alert would stay firing until its
// endsAt, four rule intervals later.
const (
	alertmanagerResolveWindow = 5 * time.Minute
	alertmanagerResolveRetry  = time.Minute
)

// alertmanagerParallelPosts bounds the URLs of one send posted to at once,
// so a slow Alertmanager delays a send by one request timeout, not one per
// URL.
const alertmanagerParallelPosts = MaxAlertmanagerURLs

// Labels that tell Logchef alerts apart in Alertmanager, which merges alerts
// with the same labels. Every label under logchef_ is Logchef's: a
// destination label, a rule label or a group value cannot set one.
const (
	alertmanagerReservedPrefix = "logchef_"
	// labelRuleID is the rule's ID, so rules that share a name stay apart.
	labelRuleID = "logchef_rule_id"
	// labelGroup is a hash of the group values, so groups stay apart even
	// when a group column's label is overridden, such as a group by severity.
	labelGroup = "logchef_group"
	// labelTest marks the alert of a test send.
	labelTest = "logchef_test"
)

// AlertmanagerSender posts a message as one alert to every URL of an
// Alertmanager destination. Alertmanager tells alerts apart by their labels:
// the destination's labels, then the rule's labels, the group values, the
// severity and the rule name as alertname, each overriding the one before,
// then the logchef_ labels that name the rule and the group.
//
// A send succeeds when at least one Alertmanager accepts the alert, as
// Prometheus counts it: the members of a cluster share their notifications,
// and the next evaluation's resend reaches a member that was down. The URLs
// that failed are logged and recorded with the sent delivery. A test send
// needs every URL to accept.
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

// Send posts msg to the URLs of dest in parallel. Alertmanager answers 200.
// A failed firing is final, never retried: a retrying row would hold back
// the later rows of its group, while the next evaluation's resend delivers
// the alert again. A failed resolve is retried within
// alertmanagerResolveWindow. A firing alert whose validity ended before the
// send is not sent, because Alertmanager would take it as resolved.
func (s *AlertmanagerSender) Send(ctx context.Context, dest *models.NotificationDestination, _ string, _ int64, msg Message) error {
	now := time.Now()
	alert, err := alertmanagerAlertOf(dest.Config.Labels, msg, now)
	if err != nil {
		return Permanent(fmt.Errorf("alertmanager delivery failed: %w", err))
	}
	if msg.Event != EventResolved && msg.Event != EventTest && !alert.EndsAt.After(now) {
		return Permanent(errors.New("alertmanager delivery skipped: the alert expired before it could be sent; a later evaluation sends it again"))
	}
	body, err := json.Marshal([]alertmanagerAlert{alert})
	if err != nil {
		return Permanent(fmt.Errorf("alertmanager delivery failed: %w", err))
	}
	failures := s.postAll(ctx, dest, body)
	switch {
	case len(failures) == 0:
		return nil
	case len(failures) < len(dest.Config.URLs) && msg.Event != EventTest:
		return Partial(&alertmanagerFailure{prefix: fmt.Sprintf("alertmanager delivery failed at %d of %d URLs", len(failures), len(dest.Config.URLs)), peers: failures})
	}
	err = &alertmanagerFailure{prefix: "alertmanager delivery failed", peers: failures}
	if msg.Event == EventResolved && slices.ContainsFunc(failures, func(f alertmanagerPeerFailure) bool { return !IsPermanent(f.err) }) {
		// The last retry is due by the end of the window, never after it.
		if left := alert.EndsAt.Add(alertmanagerResolveWindow).Sub(now); left >= time.Second {
			return RetryAfter(err, min(alertmanagerResolveRetry, left))
		}
	}
	return Permanent(err)
}

// postAll posts body to each URL of dest, at most alertmanagerParallelPosts
// at once, and returns the failures in the order of the URLs.
func (s *AlertmanagerSender) postAll(ctx context.Context, dest *models.NotificationDestination, body []byte) []alertmanagerPeerFailure {
	header := alertmanagerAuthHeader(dest)
	results := make([]alertmanagerPeerFailure, len(dest.Config.URLs))
	slots := make(chan struct{}, alertmanagerParallelPosts)
	var wg sync.WaitGroup
	for i, base := range dest.Config.URLs {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			results[i].summary, results[i].err = s.postOne(ctx, dest, base, header, body)
		})
	}
	wg.Wait()
	var failures []alertmanagerPeerFailure
	for i, f := range results {
		if f.err == nil {
			continue
		}
		f.host = dest.Config.URLs[i]
		if parsed, err := url.Parse(f.host); err == nil {
			f.host = parsed.Host
		}
		s.logger.Warn("alertmanager delivery failed", "destination", dest.Name, "alertmanager", f.host, "error", f.err)
		failures = append(failures, f)
	}
	return failures
}

// postOne posts body to one Alertmanager. It returns the error's summary,
// which leaves out the answer's body, and the error. The error of an authenticated
// destination's refusal has the status only: a proxy in front may echo the
// credential in its body, and a cut excerpt could keep a part that no mask
// would recognize.
func (s *AlertmanagerSender) postOne(ctx context.Context, dest *models.NotificationDestination, base string, header http.Header, body []byte) (summary string, err error) {
	answer, err := s.http.post(ctx, dest, base+alertmanagerAlertsPath, header, body)
	if err != nil {
		return err.Error(), err
	}
	if answer.ok() {
		return "", nil
	}
	summary = fmt.Sprintf("status %d", answer.status)
	if dest.Secret != "" {
		return summary, answer.err("")
	}
	return summary, answer.err(answer.body)
}

// alertmanagerPeerFailure is the failure of one URL of a send.
type alertmanagerPeerFailure struct {
	host    string
	err     error
	summary string
}

// alertmanagerFailure is a send that failed at some or all URLs. Its text
// names every failed URL, each with its error cut to a share of the stored
// error, so a long answer cannot push a later URL out. Summary leaves out
// what each Alertmanager answered, which may echo a rule's labels. It does
// not unwrap to the URLs' errors: Send classifies the send as a whole.
type alertmanagerFailure struct {
	prefix string
	peers  []alertmanagerPeerFailure
}

func (f *alertmanagerFailure) Error() string {
	if len(f.peers) == 1 {
		return f.prefix + ": " + f.peers[0].host + ": " + f.peers[0].err.Error()
	}
	share := (maxDeliveryErrorBytes-len(f.prefix)-2)/len(f.peers) - 2
	parts := make([]string, len(f.peers))
	for i, p := range f.peers {
		parts[i] = p.host + ": " + cutBytes(p.err.Error(), max(share-len(p.host)-2, 24))
	}
	return f.prefix + ": " + strings.Join(parts, "; ")
}

func (f *alertmanagerFailure) Summary() string {
	parts := make([]string, len(f.peers))
	for i, p := range f.peers {
		parts[i] = p.host + ": " + p.summary
	}
	return f.prefix + ": " + strings.Join(parts, "; ")
}

// cutBytes keeps s within limit bytes of valid UTF-8, ending a cut with an
// ellipsis.
func cutBytes(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	const ellipsis = "…"
	n := max(limit-len(ellipsis), 0)
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + ellipsis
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

// alertmanagerAlertOf renders msg as an Alertmanager alert. startsAt is the
// start of the episode, the same for every send of it. endsAt is the resolve
// time of a resolved message, and the end of a firing one's validity. A test
// alert is sent already resolved, starting and ending now, so Alertmanager
// accepts and routes it but notifies no one.
func alertmanagerAlertOf(extraLabels map[string]string, msg Message, now time.Time) (alertmanagerAlert, error) {
	c := msg.Webhook
	if c == nil || len(c.Instances) == 0 {
		return alertmanagerAlert{}, errors.New("the message has no alert content")
	}
	rule, instance := c.Alert, c.Instances[0]
	alert := alertmanagerAlert{
		Labels:      alertmanagerLabels(extraLabels, msg.Event, c),
		Annotations: alertmanagerAnnotations(msg.Event, c),
		StartsAt:    instance.TriggeredAt.UTC(),
	}
	if alert.StartsAt.IsZero() || msg.Event == EventTest {
		alert.StartsAt = now.UTC()
	}
	// Alertmanager rejects a generatorURL that is not an absolute URL.
	if u, err := url.Parse(c.URL); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
		alert.GeneratorURL = c.URL
	}
	switch msg.Event {
	case EventTest:
		alert.EndsAt = alert.StartsAt
		return alert, nil
	case EventResolved:
		alert.EndsAt = now.UTC()
		if instance.ResolvedAt != nil {
			alert.EndsAt = instance.ResolvedAt.UTC()
		}
		// Alertmanager rejects an alert that ends before it starts.
		if alert.EndsAt.Before(alert.StartsAt) {
			alert.EndsAt = alert.StartsAt
		}
		return alert, nil
	case EventFiring, EventNoData:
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
// alertname, then the logchef_ labels: the rule's ID and, for a grouped rule,
// the group's hash, or logchef_test on a test. A label without a value is
// left out, as Prometheus does.
func alertmanagerLabels(extra map[string]string, event Event, c *WebhookContent) map[string]string {
	group := c.Instances[0].Group
	labels := make(map[string]string, len(extra)+len(c.Alert.Labels)+len(group)+4)
	for _, set := range []map[string]string{extra, c.Alert.Labels, group} {
		copyPrometheusNames(labels, set)
	}
	if c.Severity != "" {
		labels["severity"] = c.Severity
	}
	labels["alertname"] = c.Alert.Name
	for name := range labels {
		if strings.HasPrefix(name, alertmanagerReservedPrefix) {
			delete(labels, name)
		}
	}
	if event == EventTest {
		labels[labelTest] = "true"
	} else {
		labels[labelRuleID] = strconv.FormatInt(c.Alert.ID, 10)
	}
	if len(group) > 0 {
		labels[labelGroup] = groupHash(group)
	}
	return labels
}

// groupHash is a short stable hash of a group's values.
func groupHash(group map[string]string) string {
	h := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(group)) {
		// Length prefixes keep "a=b,c" and "a=b" "c" apart.
		fmt.Fprintf(h, "%d:%s%d:%s", len(name), name, len(group[name]), group[name])
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// copyPrometheusNames copies the entries of src with a value into dst under
// Prometheus label names. A name already valid wins over another that only
// becomes it, so runbook_url beats runbook.url whatever the order.
func copyPrometheusNames(dst, src map[string]string) {
	var renamed []string
	for _, name := range slices.Sorted(maps.Keys(src)) {
		if src[name] == "" {
			continue
		}
		if key := alertmanagerLabelName(name); key != name {
			renamed = append(renamed, name)
		}
	}
	for _, name := range renamed {
		if key := alertmanagerLabelName(name); key != "" {
			dst[key] = src[name]
		}
	}
	for _, name := range slices.Sorted(maps.Keys(src)) {
		if src[name] != "" && alertmanagerLabelName(name) == name && name != "" {
			dst[name] = src[name]
		}
	}
}

// alertmanagerAnnotations are a summary, the description, value, threshold
// and source, then the rule's own annotations, such as a summary or a
// runbook_url, which win. Annotation names follow the label name rules,
// which Alertmanager applies to both unless it runs in UTF-8 mode.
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
	case event == EventTest:
		annotations["summary"] = name + ": test from Logchef, sent resolved so it notifies no one"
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
	copyPrometheusNames(annotations, rule.Annotations)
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
