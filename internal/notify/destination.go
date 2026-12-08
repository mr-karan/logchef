// Package notify owns notification destinations and the SMTP mailer (RFC
// 0006): what a destination may hold, who it reaches, and how one email
// reaches one address. internal/alerts and internal/reports decide what to
// say.
package notify

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

// MaxEmailRecipients bounds the users and addresses of one email destination.
const MaxEmailRecipients = 20

// Webhook payload versions. Version 1 is the payload of a rule's webhook
// before destinations existed, kept for receivers that parse it; version 2
// is the RFC 0006 body, the default for a new destination.
const (
	WebhookPayloadV1 = 1
	WebhookPayloadV2 = 2
)

// ValidateWebhookURL accepts an absolute http or https URL with a host.
func ValidateWebhookURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() == "" {
		return errors.New("the webhook URL must be an absolute URL with a host")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return errors.New("the webhook URL must use http or https")
	}
	return nil
}

// slackWebhookHosts are the hosts of Slack incoming webhooks.
var slackWebhookHosts = []string{"hooks.slack.com", "hooks.slack-gov.com"}

// ValidateSlackWebhookURL accepts an https Slack incoming webhook URL, so a
// Slack destination cannot post its message to another host.
func ValidateSlackWebhookURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || !slices.Contains(slackWebhookHosts, strings.ToLower(parsed.Host)) {
		return errors.New("the Slack webhook URL must start with https://hooks.slack.com/ or https://hooks.slack-gov.com/")
	}
	return nil
}

// pagerDutyRoutingKey is the integration key of a PagerDuty Events API v2
// integration.
var pagerDutyRoutingKey = regexp.MustCompile(`^[A-Za-z0-9]{32}$`)

// ValidatePagerDutyRoutingKey accepts a 32-character routing key.
func ValidatePagerDutyRoutingKey(key string) error {
	if !pagerDutyRoutingKey.MatchString(key) {
		return errors.New("the PagerDuty routing key is the 32 letters and digits of an Events API v2 integration key")
	}
	return nil
}

// Bounds of one Alertmanager destination.
const (
	MaxAlertmanagerURLs   = 5
	MaxAlertmanagerLabels = 20
)

// labelNamePattern matches a Prometheus label name.
var labelNamePattern = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// NormalizeAlertmanagerConfig trims and checks the URLs, labels and auth of
// an Alertmanager destination. A URL is a base URL: the sender appends
// /api/v2/alerts. Credentials go in the secret, never in a URL.
func NormalizeAlertmanagerConfig(config models.DestinationConfig) (models.DestinationConfig, error) {
	out := models.DestinationConfig{Auth: config.Auth}
	for i, raw := range config.URLs {
		u := strings.TrimRight(strings.TrimSpace(raw), "/")
		if u == "" {
			continue
		}
		parsed, err := url.Parse(u)
		switch {
		case err != nil || parsed.Hostname() == "" || (parsed.Scheme != "http" && parsed.Scheme != "https"):
			return out, fmt.Errorf("urls[%d] must be an absolute http or https URL with a host", i)
		case parsed.User != nil || strings.ContainsAny(u, "?#"):
			return out, fmt.Errorf("urls[%d] must have no user info, query or fragment; credentials go in the secret", i)
		}
		if !slices.Contains(out.URLs, u) {
			out.URLs = append(out.URLs, u)
		}
	}
	switch n := len(out.URLs); {
	case n == 0:
		return out, errors.New("an Alertmanager destination needs at least one URL")
	case n > MaxAlertmanagerURLs:
		return out, fmt.Errorf("an Alertmanager destination has at most %d URLs", MaxAlertmanagerURLs)
	}
	if len(config.Labels) > MaxAlertmanagerLabels {
		return out, fmt.Errorf("an Alertmanager destination has at most %d labels", MaxAlertmanagerLabels)
	}
	for name, value := range config.Labels {
		name, value = strings.TrimSpace(name), strings.TrimSpace(value)
		if !labelNamePattern.MatchString(name) {
			return out, fmt.Errorf("invalid label name %q", name)
		}
		if strings.HasPrefix(name, alertmanagerReservedPrefix) {
			return out, fmt.Errorf("label %q: names starting with %s are Logchef's", name, alertmanagerReservedPrefix)
		}
		if value == "" {
			return out, fmt.Errorf("label %q has no value", name)
		}
		if out.Labels == nil {
			out.Labels = make(map[string]string, len(config.Labels))
		}
		out.Labels[name] = value
	}
	switch config.Auth {
	case models.AlertmanagerAuthNone, models.AlertmanagerAuthBearer, models.AlertmanagerAuthBasic:
	default:
		return out, errors.New("auth must be empty, bearer or basic")
	}
	return out, nil
}

// ValidateAlertmanagerSecret checks the credential of an Alertmanager
// destination: a bearer token, or user:password for basic auth.
func ValidateAlertmanagerSecret(auth, secret string) error {
	if strings.ContainsFunc(secret, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return errors.New("the credential has a control character")
	}
	if auth == models.AlertmanagerAuthBasic {
		if user, _, ok := strings.Cut(secret, ":"); !ok || user == "" {
			return errors.New("basic auth takes user:password")
		}
	}
	return nil
}

// NormalizeEmailConfig trims, deduplicates and checks the recipients of an
// email destination. It does not check that the users exist.
func NormalizeEmailConfig(config models.DestinationConfig) (models.DestinationConfig, error) {
	out := models.DestinationConfig{}
	for _, id := range config.UserIDs {
		if id <= 0 {
			return out, fmt.Errorf("invalid user id %d", id)
		}
		if !slices.Contains(out.UserIDs, id) {
			out.UserIDs = append(out.UserIDs, id)
		}
	}
	for _, raw := range config.Addresses {
		address := strings.TrimSpace(raw)
		if address == "" {
			continue
		}
		parsed, err := mail.ParseAddress(address)
		if err != nil || parsed.Address != address {
			return out, fmt.Errorf("invalid email address %q", address)
		}
		if !slices.Contains(out.Addresses, address) {
			out.Addresses = append(out.Addresses, address)
		}
	}
	switch n := len(out.UserIDs) + len(out.Addresses); {
	case n == 0:
		return out, errors.New("an email destination needs at least one recipient")
	case n > MaxEmailRecipients:
		return out, fmt.Errorf("an email destination has at most %d recipients", MaxEmailRecipients)
	}
	return out, nil
}

// Recipient is one recipient of an email destination: a Logchef user, kept
// as a user id, or an external address.
type Recipient struct {
	UserID  *models.UserID
	Address string
}

// ExpandEmailDestination returns the recipients of an email destination.
// A user is resolved to the current address, as at send time; a user who no
// longer exists, or has no address, is returned with an empty Address.
func ExpandEmailDestination(ctx context.Context, db store.StoreOps, d *models.NotificationDestination) ([]Recipient, error) {
	if d.Type != models.DestinationTypeEmail {
		return nil, fmt.Errorf("destination %d is not an email destination", d.ID)
	}
	out := make([]Recipient, 0, len(d.Config.UserIDs)+len(d.Config.Addresses))
	for _, id := range d.Config.UserIDs {
		userID := id
		recipient := Recipient{UserID: &userID}
		user, err := db.GetUser(ctx, id)
		switch {
		case err == nil:
			recipient.Address = strings.TrimSpace(user.Email)
		case !models.IsNotFound(err):
			return nil, fmt.Errorf("failed to resolve recipient user %d: %w", id, err)
		}
		out = append(out, recipient)
	}
	for _, address := range d.Config.Addresses {
		out = append(out, Recipient{Address: address})
	}
	return out, nil
}
