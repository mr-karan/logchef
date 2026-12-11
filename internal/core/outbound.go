package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/mr-karan/logchef/internal/reports"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

// ErrOutboundApprovalRequired is returned when an OAuth grant tries to attach
// an outside notification destination or edit a rule already attached to one.
var ErrOutboundApprovalRequired = errors.New("outbound notification destination requires human approval")

// IsOutsideDestination reports whether a notification destination reaches
// outside Logchef (RFC 0012 S3, P3). Defined in one place so P8 can extend it
// for scheduled reports and per-action approvals.
//
// Definition:
//   - Any non-email destination (webhook, slack, pagerduty, alertmanager, or
//     any unknown type — fail closed) is outside, regardless of scope
//     (private, team, or global).
//   - An email destination is inside only when it has at least one recipient
//     and every recipient resolves to an active human Logchef user:
//   - every ID in Config.UserIDs is an existing active human user with an email;
//   - every raw address in Config.Addresses matches (case-insensitively) an
//     active human Logchef user's email.
//     Any other email destination is outside.
func IsOutsideDestination(ctx context.Context, db store.StoreOps, d *models.NotificationDestination) (bool, error) {
	if d == nil {
		return true, nil
	}
	if d.Type != models.DestinationTypeEmail {
		return true, nil
	}
	if len(d.Config.UserIDs) == 0 && len(d.Config.Addresses) == 0 {
		return true, nil
	}
	for _, userID := range d.Config.UserIDs {
		u, err := db.GetUser(ctx, userID)
		if models.IsNotFound(err) {
			return true, nil
		}
		if err != nil {
			return true, fmt.Errorf("loading email destination user %d: %w", userID, err)
		}
		if reports.CanReceive(u) != "" {
			return true, nil
		}
	}
	if len(d.Config.Addresses) > 0 {
		users, err := db.ListUsers(ctx)
		if err != nil {
			return true, fmt.Errorf("listing users for email destination check: %w", err)
		}
		byAddress := reports.UsersByAddress(slices.Values(users))
		for _, addr := range d.Config.Addresses {
			u := byAddress[strings.ToLower(strings.TrimSpace(addr))]
			if u == nil || reports.CanReceive(u) != "" {
				return true, nil
			}
		}
	}
	return false, nil
}

// CheckAlertDestinationsOutbound returns ErrOutboundApprovalRequired when any
// destination in ids is an outside destination.
func CheckAlertDestinationsOutbound(ctx context.Context, db store.StoreOps, ids []models.DestinationID) error {
	for _, id := range ids {
		d, err := db.GetNotificationDestination(ctx, id)
		if models.IsNotFound(err) {
			// Fail closed if a referenced destination disappeared mid-flight.
			return fmt.Errorf("%w: destination %d cannot be verified as internal", ErrOutboundApprovalRequired, id)
		}
		if err != nil {
			return fmt.Errorf("checking outbound policy for destination %d: %w", id, err)
		}
		outside, err := IsOutsideDestination(ctx, db, d)
		if err != nil {
			return err
		}
		if outside {
			return fmt.Errorf("%w: destination %q (%s) sends notifications outside Logchef; use the web UI or an API token", ErrOutboundApprovalRequired, d.Name, d.Type)
		}
	}
	return nil
}
