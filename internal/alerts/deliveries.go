package alerts

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

// holdRecheck is the longest a held delivery waits before its silences are
// read again, so a silence that is deleted or cut short releases it soon.
const holdRecheck = time.Minute

// discardedError is the last_error of a queued notification that a silent
// closure cancelled.
const discardedError = "not sent: the episode ended while a silence held its notifications back"

// HoldDelivery is the delivery drain's hold function, asked right before a
// row is sent. It holds back an alert row whose group a silence mutes now,
// until the earliest end of those silences or holdRecheck, whichever comes
// first. This covers rows queued before the silence started and their
// retries: the evaluation mutes only the rows it would enqueue. A row of a
// deleted rule is not held.
func (m *Manager) HoldDelivery(ctx context.Context, row *models.NotificationDelivery) (time.Duration, error) {
	if row.Producer != DeliveryProducer && row.Producer != ResendProducer {
		return 0, nil
	}
	var msg struct {
		Group map[string]string `json:"group"`
	}
	if err := json.Unmarshal([]byte(row.MessageJSON), &msg); err != nil {
		// The drain fails a row whose message it cannot read, so it is not held.
		m.log.Debug("alert delivery message cannot be read; it is not held", "delivery_id", row.ID, "error", err)
		return 0, nil
	}
	alertID, err := deliveryAlertID(row.ProducerRef)
	if err != nil {
		m.log.Error("alert delivery has an unreadable producer ref; it is not held", "delivery_id", row.ID, "error", err)
		return 0, nil
	}
	alert, err := m.db.GetAlert(ctx, alertID)
	if models.IsNotFound(err) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("failed to load alert %d: %w", alertID, err)
	}
	silences, err := m.db.ListAlertSilences(ctx, alert.SourceID)
	if err != nil {
		return 0, fmt.Errorf("failed to list alert silences: %w", err)
	}
	now := time.Now()
	if ids, until := silencedBy(m.log, alert, silences, msg.Group, now); len(ids) > 0 {
		return min(until.Sub(now), holdRecheck), nil
	}
	return 0, nil
}

// deliveryAlertID reads the alert id of a DeliveryRef.
func deliveryAlertID(ref string) (models.AlertID, error) {
	id, _, ok := strings.Cut(ref, ":")
	if !ok {
		return 0, fmt.Errorf("producer ref %q has no history id", ref)
	}
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("producer ref %q: %w", ref, err)
	}
	return models.AlertID(n), nil
}

// discardsQueued reports whether closing an episode cancels its queued
// notifications: when a silence mutes the closure, or a silence kept the
// episode's current state unannounced. A firing that the drain held back
// during the silence would otherwise go out after it, for an episode that
// is over and whose resolved never comes.
func discardsQueued(announced bool, silencedBy []int64) bool {
	return !announced || len(silencedBy) > 0
}

// discardQueued cancels the pending deliveries and resends of one episode.
func discardQueued(ctx context.Context, tx store.StoreOps, alertID models.AlertID, historyID int64) error {
	for _, producer := range []string{DeliveryProducer, ResendProducer} {
		if _, err := tx.CancelDeliveries(ctx, producer, DeliveryRef(alertID, historyID), discardedError); err != nil {
			return fmt.Errorf("failed to cancel the queued notifications of episode %d: %w", historyID, err)
		}
	}
	return nil
}

// episodeCloser settles the notifications of episodes closed outside an
// evaluation: a manual resolve or a rule change.
type episodeCloser struct {
	alert    *models.Alert
	silences []*models.AlertSilence
	mc       *messageContext
	out      *outbox
	log      *slog.Logger
	now      time.Time
	message  string
	extra    map[string]string
	tag      string
}

// closed settles one episode that the caller closes in tx. An announced
// episode that no silence mutes now gets its resolved notification: at every
// destination when the rule notifies on resolve, at its Alertmanager
// destinations otherwise. Otherwise its queued notifications are cancelled
// when discardsQueued says so.
func (c *episodeCloser) closed(ctx context.Context, tx store.StoreOps, entry *models.AlertHistoryEntry, announced bool) error {
	silenced, _ := silencedBy(c.log, c.alert, c.silences, entry.Group, c.now)
	if len(silenced) > 0 {
		c.log.Debug("silenced alert resolve", "alert_id", c.alert.ID, "group_key", entry.GroupKey, "silences", silenced)
	}
	if discardsQueued(announced, silenced) {
		if err := discardQueued(ctx, tx, c.alert.ID, entry.ID); err != nil {
			return err
		}
	}
	if !announced || len(silenced) > 0 {
		return nil
	}
	resolved := *entry
	resolved.Message = c.message
	resolved.ResolvedAt = &c.now
	resolved.Status = models.AlertStatusResolved
	value := float64(0)
	if entry.Value != nil {
		value = *entry.Value
	}
	return c.out.add(ctx, tx, c.mc.resolvedNotification(&resolved, value, c.extra), entry, c.tag)
}

// ruleChangedMessage closes the episodes of a rule whose groups changed.
const ruleChangedMessage = "rule changed"

// CloseForRuleChange closes every open episode of alert in tx with "rule
// changed" and deletes its instances, after an edit that leaves the stored
// group keys naming no group of the result. Each closed group that was
// announced gets its resolved notification, as a manual resolve does, so the
// incident its firing opened closes: unless a silence mutes the group now.
// A rule that does not notify on resolve sends it to Alertmanager only. The
// notification describes before, the rule as the episode announced it, so
// it carries the labels its firing had. The rows go to the rule's
// destinations as tx sees them. It returns how many rows it enqueued.
func CloseForRuleChange(ctx context.Context, tx store.StoreOps, log *slog.Logger, before, alert *models.Alert) (int, error) {
	open, err := tx.ListOpenAlertHistory(ctx, alert.ID)
	if err != nil {
		return 0, err
	}
	if len(open) == 0 {
		// The no_data and keep policies also track ok groups, which have no
		// episode to close.
		return 0, tx.DeleteAlertInstances(ctx, alert.ID)
	}
	instances, err := tx.ListAlertInstances(ctx, alert.ID)
	if err != nil {
		return 0, err
	}
	silences, err := tx.ListAlertSilences(ctx, alert.SourceID)
	if err != nil {
		return 0, fmt.Errorf("failed to list alert silences: %w", err)
	}
	now := time.Now().UTC()
	c := &episodeCloser{alert: alert, silences: silences, out: &outbox{alert: alert, at: now}, log: log, now: now, message: ruleChangedMessage, tag: "rule_changed",
		mc: newMessageContext(ctx, tx, log, before)}
	// ResolveAlertHistory closes every open row and deletes every instance.
	if err := tx.ResolveAlertHistory(ctx, open[0].ID, ruleChangedMessage); err != nil {
		return 0, err
	}
	for _, entry := range newestPerGroup(open, nil) {
		if err := c.closed(ctx, tx, entry, announcedEpisode(instances, entry)); err != nil {
			return 0, err
		}
	}
	return c.out.enqueued, nil
}

// Relabeled reports whether an edit from before to after changes the labels
// that name the rule's alerts in Alertmanager: its name, severity or labels.
// Alertmanager tells alerts apart by their labels, so the edited rule's
// alerts are new ones there.
func Relabeled(before, after *models.Alert) bool {
	return before.Name != after.Name || before.Severity != after.Severity || !maps.Equal(before.Labels, after.Labels)
}

// ResolveRelabeled enqueues in tx, after an edit that Relabeled reports, the
// resolve of each open, announced episode of after that no silence mutes, to
// the rule's Alertmanager destinations, under the labels of before. Without
// it the alert under the old labels would stay firing beside the new one
// until its endsAt. The episodes stay open: the next evaluation's resend
// fires them under the new labels. It returns how many rows it enqueued.
func ResolveRelabeled(ctx context.Context, tx store.StoreOps, log *slog.Logger, before, after *models.Alert) (int, error) {
	open, err := tx.ListOpenAlertHistory(ctx, after.ID)
	if err != nil || len(open) == 0 {
		return 0, err
	}
	instances, err := tx.ListAlertInstances(ctx, after.ID)
	if err != nil {
		return 0, err
	}
	silences, err := tx.ListAlertSilences(ctx, after.SourceID)
	if err != nil {
		return 0, fmt.Errorf("failed to list alert silences: %w", err)
	}
	now := time.Now().UTC()
	out := &outbox{alert: after, at: now}
	mc := newMessageContext(ctx, tx, log, before)
	tag := "relabeled:" + strconv.FormatInt(now.UnixNano(), 10)
	for _, entry := range newestPerGroup(open, nil) {
		if !announcedEpisode(instances, entry) {
			continue
		}
		if muted, _ := silencedBy(log, after, silences, entry.Group, now); len(muted) > 0 {
			continue
		}
		resolved := *entry
		resolved.Message = ruleChangedMessage
		resolved.ResolvedAt = &now
		resolved.Status = models.AlertStatusResolved
		value := float64(0)
		if entry.Value != nil {
			value = *entry.Value
		}
		if err := out.enqueue(ctx, tx, mc.resolvedNotification(&resolved, value, nil), entry, tag, toAlertmanager); err != nil {
			return 0, err
		}
	}
	return out.enqueued, nil
}
