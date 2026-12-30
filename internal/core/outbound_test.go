package core

import (
	"reflect"
	"strings"
	"testing"

	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

func TestOutboundExposure(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		e := newReportEnv(t)
		testOutboundExposure(t, e.db, e.owner, e.sq)
	})
	t.Run("postgres", func(t *testing.T) {
		e := newPGReportEnv(t)
		testOutboundExposure(t, e.db, e.owner, e.sq)
	})
}

func testOutboundExposure(t *testing.T, db store.Store, owner *models.User, query *models.SavedQuery) {
	ctx := t.Context()
	var alert models.Alert
	var outside []models.DestinationID
	for _, kind := range []models.DestinationType{models.DestinationTypeWebhook, models.DestinationTypeSlack, models.DestinationTypePagerDuty, models.DestinationTypeAlertmanager, models.DestinationTypeEmail} {
		d := &models.NotificationDestination{Name: string(kind), Type: kind, Scope: models.DestinationScopeGlobal, IsActive: true}
		if kind == models.DestinationTypeEmail {
			d.Config.Addresses = []string{strings.ToUpper(owner.Email)}
		}
		if err := db.CreateNotificationDestination(ctx, d); err != nil {
			t.Fatal(err)
		}
		alert.DestinationIDs = append(alert.DestinationIDs, d.ID)
		if kind != models.DestinationTypeEmail {
			outside = append(outside, d.ID)
		}
	}
	got, err := OutboundExposure(ctx, db, &alert)
	if err != nil || !reflect.DeepEqual(got.DestinationIDs, outside) {
		t.Fatalf("destinations = %v, %v, want %v", got, err, outside)
	}

	add := func(name string, addresses ...string) models.ReportID {
		t.Helper()
		r := &models.Report{Name: name, OwnerID: &owner.ID, SourceKind: models.ReportSourceSavedQuery, SavedQueryID: &query.ID,
			Schedule: models.ReportSchedule{Frequency: models.ReportHourly}, Timezone: "UTC", RangeAnchor: models.ReportAnchorSendTime, MaxRows: 25}
		if err := db.CreateReport(ctx, r); err != nil {
			t.Fatal(err)
		}
		var rows []models.ReportRecipient
		for _, address := range addresses {
			rows = append(rows, models.ReportRecipient{Kind: models.ReportRecipientEmail, Email: address})
		}
		if err := db.ReplaceReportRecipients(ctx, r.ID, rows); err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	add("inside", strings.ToUpper(owner.Email))
	if got, err := OutboundExposure(ctx, db, query); err != nil || len(got.ReportEmails) != 0 {
		t.Fatalf("active user email counted as outside: %v, %v", got, err)
	}
	paused := add("paused", "a@example.org", owner.Email)
	if err := db.PauseReport(ctx, paused, models.ReportPauseUser); err != nil {
		t.Fatal(err)
	}
	active := add("active", "b@example.org", "c@example.org")
	want := map[models.ReportID][]string{paused: {"a@example.org"}, active: {"b@example.org", "c@example.org"}}
	got, err = OutboundExposure(ctx, db, query)
	if err != nil || !reflect.DeepEqual(got.ReportEmails, want) {
		t.Fatalf("dependent reports = %v, %v, want %v", got, err, want)
	}
}
