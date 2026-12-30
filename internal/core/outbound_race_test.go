package core

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mr-karan/logchef/internal/alerts"
	"github.com/mr-karan/logchef/internal/core/access"
	"github.com/mr-karan/logchef/internal/datasource"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

// Start the second writer while the first transaction is still open. Each
// test has a private database. Commit only once the competing writer has
// finished or Postgres reports that it is waiting on the first writer.
func compete(ctx context.Context, dsn string, write func() error) (<-chan error, error) {
	monitor, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, err
	}
	defer monitor.Close(ctx)
	result := make(chan error, 1)
	done := make(chan struct{})
	go func() { result <- write(); close(done) }()
	for {
		select {
		case <-done:
			return result, nil
		default:
		}
		var waiting bool
		err := monitor.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
 WHERE datname = current_database() AND cardinality(pg_blocking_pids(pid)) > 0)`).Scan(&waiting)
		if err != nil || waiting {
			return result, err
		}
	}
}

func TestOutboundReportRace(t *testing.T) {
	for _, source := range []string{"query", "dashboard"} {
		for _, write := range []string{"insert", "update"} {
			for _, action := range []string{"edit", "delete"} {
				t.Run(source+"/"+write+"/"+action, func(t *testing.T) { testOutboundReportRace(t, source, write, action) })
			}
		}
	}
}

func testOutboundReportRace(t *testing.T, source, write, action string) {
	e := newPGReportEnv(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	log := discardLogger()
	session := access.SessionPrincipal(e.owner)
	grant := access.OAuthPrincipal(e.owner, 1, "client", nil)
	for key, value := range map[string]string{SettingReportsExternalRecipients: "true", SettingReportsAllowedEmailDomains: "example.org"} {
		if err := e.db.UpsertSetting(ctx, key, value, "string", "reports", "", false); err != nil {
			t.Fatal(err)
		}
	}
	input := (&reportEnv{sq: e.sq}).input()
	edit := func() error {
		if action == "delete" {
			_, _, err := DeleteSavedQuery(ctx, e.db, log, grant, e.sq.ID, nil)
			return err
		}
		_, _, err := UpdateSavedQuery(ctx, e.db, nil, log, grant, e.sq.ID, "edited", "", e.sq.QueryContent, "", "", nil)
		return err
	}
	if source == "dashboard" {
		teams, err := e.db.ListUserTeams(ctx, e.owner.ID)
		if err != nil {
			t.Fatal(err)
		}
		panels := panelBlob(teams[0].ID, e.sq.SourceID)
		d, err := CreateDashboard(ctx, e.db, log, session, &models.CreateDashboardRequest{Name: "daily", Panels: panels})
		if err != nil {
			t.Fatal(err)
		}
		input.Source = ReportSourceRef{Kind: models.ReportSourceDashboard, DashboardID: &d.ID}
		client := schema2Client(t)
		edit = func() error {
			if action == "delete" {
				_, _, err := DeleteDashboard(ctx, e.db, log, grant, d.ID, nil)
				return err
			}
			_, _, err := UpdateDashboard(ctx, e.db, log, d.ID, grant, client, &models.UpdateDashboardRequest{Name: "edited", Panels: panels, Revision: &d.Revision}, nil)
			return err
		}
	}
	var result <-chan error
	race := func() error {
		var err error
		result, err = compete(ctx, e.dsn, edit)
		return err
	}
	outside := []json.RawMessage{emailRow("outside@example.org")}
	var err error
	if write == "insert" {
		input.Recipients = outside
		_, err = CreateReport(ctx, e.db, session, input, func(store.StoreOps, *SavedReport) error { return race() })
	} else {
		saved, createErr := CreateReport(ctx, e.db, session, input, nil)
		if createErr != nil {
			t.Fatal(createErr)
		}
		input.Recipients = outside
		_, _, err = UpdateReport(ctx, e.db, session, saved.Report.ID, input, func(store.StoreOps, *SavedReport, *SavedReport) error { return race() })
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, ErrOutboundApprovalRequired) {
		t.Fatalf("OAuth source write returned %v, want outbound refusal", err)
	}
}

func TestOutboundAlertRace(t *testing.T) {
	for _, op := range []string{"create", "edit", "resolve", "session", "manager"} {
		t.Run(op, func(t *testing.T) {
			e := newPGReportEnv(t)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			log := discardLogger()
			ds := datasource.NewService(e.db, log)
			ds.Register(datasource.NewClickHouseProvider(nil, log))
			d := &models.NotificationDestination{Name: "inside", Type: models.DestinationTypeEmail, Scope: models.DestinationScopeGlobal, IsActive: true}
			d.Config.Addresses = []string{e.owner.Email}
			if err := e.db.CreateNotificationDestination(ctx, d); err != nil {
				t.Fatal(err)
			}
			req := newTestCreateAlertRequest()
			req.DestinationIDs = []models.DestinationID{d.ID}
			alert, err := CreateAlert(ctx, e.db, ds, log, e.sq.SourceID, e.owner, req, nil)
			if err != nil {
				t.Fatal(err)
			}
			group := ""
			if _, err := e.db.InsertAlertHistory(ctx, alert.ID, group, nil, models.AlertStatusTriggered, nil, "open", nil); err != nil {
				t.Fatal(err)
			}
			manager := alerts.NewManager(alerts.Options{DB: e.db, Logger: log})
			grant := access.OAuthPrincipal(e.owner, 1, "client", nil)
			var result <-chan error
			err = e.db.WithTx(ctx, func(tx store.StoreOps) error {
				if op == "session" || op == "manager" {
					// Hold the lock an OAuth resolve takes, then close the same episode.
					if _, err := tx.GetAlertForUpdate(ctx, alert.ID); err != nil {
						return err
					}
					var err error
					result, err = compete(ctx, e.dsn, func() error {
						if op == "manager" {
							return manager.ManualResolve(ctx, alert.ID, &group, "session", nil, nil)
						}
						return ResolveAlert(ctx, e.db, nil, log, access.SessionPrincipal(e.owner), alert.ID, &group, "session", nil)
					})
					if err != nil {
						return err
					}
					return tx.ResolveAlertGroup(ctx, alert.ID, group, "grant", time.Now())
				}
				d.Config.Addresses = []string{"outside@example.org"}
				if err := tx.UpdateNotificationDestination(ctx, d); err != nil {
					return err
				}
				var err error
				result, err = compete(ctx, e.dsn, func() error {
					switch op {
					case "create":
						req.Name = "another"
						_, err := CreateAlertForPrincipal(ctx, e.db, ds, log, e.sq.SourceID, grant, req, nil)
						return err
					case "edit":
						name := "edited"
						_, _, err := UpdateAlertForPrincipal(ctx, e.db, ds, log, grant, alert.ID, &models.UpdateAlertRequest{Name: &name}, nil)
						return err
					default:
						return ResolveAlert(ctx, e.db, manager, log, grant, alert.ID, &group, "grant", nil)
					}
				})
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			want := ErrOutboundApprovalRequired
			if op == "session" {
				want = ErrAlertNotFound
			}
			if op == "manager" {
				want = models.ErrNotFound
			}
			if err := <-result; !errors.Is(err, want) {
				t.Fatalf("competing %s returned %v, want %v", op, err, want)
			}
		})
	}
}

// destinationLockHook runs hook once the create holds its destination locks.
type destinationLockHook struct {
	store.Store
	hook func() error
}

type destinationLockTx struct {
	store.StoreOps
	hook func() error
}

func (s destinationLockHook) WithTx(ctx context.Context, fn func(store.StoreOps) error) error {
	return s.Store.WithTx(ctx, func(tx store.StoreOps) error { return fn(destinationLockTx{tx, s.hook}) })
}

func (tx destinationLockTx) LockNotificationDestinations(ctx context.Context, ids []models.DestinationID) error {
	if err := tx.StoreOps.LockNotificationDestinations(ctx, ids); err != nil {
		return err
	}
	return tx.hook()
}

// Deleting a user locks the user, then clears created_by on the user's
// destinations. A create must hold the user before those destinations.
func TestOutboundAlertCreateUserDelete(t *testing.T) {
	e := newPGReportEnv(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	log := discardLogger()
	ds := datasource.NewService(e.db, log)
	ds.Register(datasource.NewClickHouseProvider(nil, log))
	d := &models.NotificationDestination{Name: "inside", Type: models.DestinationTypeEmail, Scope: models.DestinationScopeGlobal, IsActive: true, CreatedBy: &e.owner.ID}
	d.Config.Addresses = []string{e.owner.Email}
	if err := e.db.CreateNotificationDestination(ctx, d); err != nil {
		t.Fatal(err)
	}
	req := newTestCreateAlertRequest()
	req.DestinationIDs = []models.DestinationID{d.ID}
	var deleted <-chan error
	db := destinationLockHook{e.db, func() error {
		var err error
		deleted, err = compete(ctx, e.dsn, func() error { return e.db.DeleteUser(ctx, e.owner.ID) })
		return err
	}}
	grant := access.OAuthPrincipal(e.owner, 1, "client", nil)
	if _, err := CreateAlertForPrincipal(ctx, db, ds, log, e.sq.SourceID, grant, req, nil); err != nil {
		t.Errorf("create: %v", err)
	}
	if deleted == nil {
		t.Fatal("the create took no destination lock")
	}
	if err := <-deleted; err != nil {
		t.Errorf("delete user: %v", err)
	}
}
