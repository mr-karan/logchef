package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/mr-karan/logchef/internal/core/access"
	"github.com/mr-karan/logchef/internal/reports"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

// When a write locks several existing rows, take the locks in this order.
//
//	jobs, dashboards, saved queries, reports, alerts, notification destinations
//	(ascending ID), alert history.
//
// Lock a user before any of these: a user delete cascades from the user.
//
// New rows and their new jobs are private until commit. A report insert takes
// a key share lock on its source through the foreign key. An edit takes the
// same lock explicitly before updating the report. Source writers take FOR
// UPDATE before reading dependencies in a separate statement so READ COMMITTED
// sees recipients committed while they waited. Resolve uses the locked alert
// for both the check and the outbox. Hold all locks through commit.

var ErrOutboundApprovalRequired = errors.New("this change affects delivery outside Logchef and requires human approval. Use the web UI or an API token")

// Exposure identifies the targets a reviewer must approve. Recipient addresses
// and dependent report IDs stay out of the error returned to the editor.
type Exposure struct {
	DestinationIDs []models.DestinationID
	ReportEmails   map[models.ReportID][]string
}

type outboundTarget interface {
	*models.Alert | *models.SavedQuery | *models.Dashboard | models.ReportID | *SavedReport
}

// OutboundExposure follows alert destinations, a report's stored or proposed
// recipients, or all reports that use a query or dashboard, even paused ones.
func OutboundExposure[T outboundTarget](ctx context.Context, db store.StoreOps, target T) (Exposure, error) {
	var out Exposure
	var recipients []models.ReportRecipient
	var reportID models.ReportID
	var err error
	switch t := any(target).(type) {
	case *models.Alert:
		for _, id := range t.DestinationIDs {
			d, err := db.GetNotificationDestination(ctx, id)
			if err != nil && !models.IsNotFound(err) {
				return Exposure{}, fmt.Errorf("checking destination %d: %w", id, err)
			}
			outside, err := IsOutsideDestination(ctx, db, d)
			if err != nil {
				return Exposure{}, err
			}
			if outside {
				out.DestinationIDs = append(out.DestinationIDs, id)
			}
		}
		return out, nil
	case *models.SavedQuery:
		recipients, err = db.ListDependentReportEmails(ctx, &t.ID, nil)
	case *models.Dashboard:
		recipients, err = db.ListDependentReportEmails(ctx, nil, &t.ID)
	case models.ReportID:
		recipients, err = db.ListReportRecipients(ctx, t)
	case *SavedReport:
		reportID = t.Report.ID
		recipients = t.Recipients
	}
	if err != nil {
		return Exposure{}, err
	}
	// Team and user rows can only deliver to Logchef users. Raw addresses
	// may now belong to a user who joined after the report was saved.
	var users map[string]*models.User
	for _, r := range recipients {
		if r.Kind != models.ReportRecipientEmail {
			continue
		}
		if users == nil {
			all, err := db.ListUsers(ctx)
			if err != nil {
				return Exposure{}, err
			}
			users = reports.UsersByAddress(slices.Values(all))
		}
		if internalAddress(users, r.Email) {
			continue
		}
		id := r.ReportID
		if reportID != 0 {
			id = reportID
		}
		if out.ReportEmails == nil {
			out.ReportEmails = make(map[models.ReportID][]string)
		}
		out.ReportEmails[id] = append(out.ReportEmails[id], r.Email)
	}
	return out, nil
}

// Lock the union once so changing the destination list cannot invert the
// lock order. Previews use checkOutbound without taking write-path locks.
func checkAlertWrite(ctx context.Context, tx store.StoreOps, p access.Principal, ids []models.DestinationID) error {
	if p.Method != access.AuthOAuth || len(ids) == 0 {
		return nil
	}
	if err := tx.LockNotificationDestinations(ctx, ids); err != nil {
		return fmt.Errorf("locking alert destinations: %w", err)
	}
	return checkOutbound(ctx, tx, p, &models.Alert{DestinationIDs: ids})
}

func checkOutbound[T outboundTarget](ctx context.Context, db store.StoreOps, p access.Principal, target T) error {
	if p.Method != access.AuthOAuth {
		return nil
	}
	out, err := OutboundExposure(ctx, db, target)
	if err != nil {
		return err
	}
	if len(out.DestinationIDs) != 0 || len(out.ReportEmails) != 0 {
		return ErrOutboundApprovalRequired
	}
	return nil
}

func internalAddress(users map[string]*models.User, address string) bool {
	u := users[strings.ToLower(strings.TrimSpace(address))]
	return u != nil && reports.CanReceive(u) == ""
}

// IsOutsideDestination treats missing, unknown and empty destinations as
// outside. Only email to active human users is internal.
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
			if !internalAddress(byAddress, addr) {
				return true, nil
			}
		}
	}
	return false, nil
}
