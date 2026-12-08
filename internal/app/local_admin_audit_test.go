package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"testing"

	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/auth"
	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/internal/store/postgres"
	"github.com/mr-karan/logchef/internal/store/postgres/postgrestest"
	"github.com/mr-karan/logchef/internal/store/sqlite"
	"github.com/mr-karan/logchef/internal/store/sqlite/sqlitetest"
	"github.com/mr-karan/logchef/pkg/models"
)

// RFC 0009 records each user that startup creates as user.create by the
// system actor; a later start that finds the admin records nothing.
func TestEnsureLocalAdminAuditsCreate(t *testing.T) {
	ctx := t.Context()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	db, err := sqlite.New(ctx, sqlite.Options{Logger: log, Config: config.SQLiteConfig{Path: sqlitetest.Path(t)}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	rec := audit.New(audit.Options{Store: db, Logger: log})
	cfg := &config.Config{Auth: config.AuthConfig{Local: config.LocalAuthConfig{
		Enabled: true, AdminEmail: "admin@example.com", AdminPassword: "correct horse battery",
	}}}

	if err := ensureLocalAdmin(ctx, cfg, db, rec, log); err != nil {
		t.Fatal(err)
	}
	admin, err := db.GetUserByEmail(ctx, "admin@example.com")
	if err != nil {
		t.Fatal(err)
	}
	events, err := db.ListAuditEvents(ctx, models.AuditFilter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("stored %d events, want one user.create: %+v", len(events), events)
	}
	e := events[0]
	if e.Action != string(audit.UserCreate) || e.Outcome != models.AuditOutcomeSuccess ||
		e.TargetType != "user" || e.TargetID != strconv.Itoa(int(admin.ID)) || e.TargetLabel != "admin@example.com" {
		t.Errorf("event = %s %s on %s %s (%s), want a successful user.create on user %d",
			e.Action, e.Outcome, e.TargetType, e.TargetID, e.TargetLabel, admin.ID)
	}
	if e.ActorType != models.AuditActorSystem || e.AuthMethod != models.AuditAuthStartup || e.ActorID != nil || e.ActorLabel != "auth.local" {
		t.Errorf("actor = %s/%s/%v/%q, want system/startup/nil/auth.local", e.ActorType, e.AuthMethod, e.ActorID, e.ActorLabel)
	}

	if err := ensureLocalAdmin(ctx, cfg, db, rec, log); err != nil {
		t.Fatal(err)
	}
	if again, _ := db.ListAuditEvents(ctx, models.AuditFilter{Limit: 10}); len(again) != 1 {
		t.Errorf("a second start left %d events, want the one from the first", len(again))
	}
}

// txAuditDownStore fails every audit insert inside a transaction.
type txAuditDownStore struct{ store.Store }

func (s txAuditDownStore) WithTx(ctx context.Context, fn func(store.StoreOps) error) error {
	return s.Store.WithTx(ctx, func(tx store.StoreOps) error { return fn(txAuditDownOps{tx}) })
}

type txAuditDownOps struct{ store.StoreOps }

func (txAuditDownOps) InsertAuditEvent(context.Context, *models.AuditEvent) error {
	return errors.New("audit table unavailable")
}

// Creating the admin and changing its configured password each commit with
// their event: a failed insert leaves neither and fails startup.
func TestEnsureLocalAdminFailsWhenAuditInsertFails(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			log := slog.New(slog.NewTextHandler(io.Discard, nil))
			var (
				db  store.Store
				err error
			)
			if backend == "postgres" {
				db, err = postgres.New(t.Context(), postgres.Options{Logger: log, Config: config.PostgresConfig{DSN: postgrestest.DSN(t)}})
			} else {
				db, err = sqlite.New(t.Context(), sqlite.Options{Logger: log, Config: config.SQLiteConfig{Path: sqlitetest.Path(t)}})
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			ensureLocalAdminFailsWhenAuditInsertFails(t, db, log)
		})
	}
}

func ensureLocalAdminFailsWhenAuditInsertFails(t *testing.T, db store.Store, log *slog.Logger) {
	ctx := t.Context()
	rec := audit.New(audit.Options{Store: db, Logger: log})
	cfg := &config.Config{Auth: config.AuthConfig{Local: config.LocalAuthConfig{
		Enabled: true, AdminEmail: "admin@example.com", AdminPassword: "correct horse battery",
	}}}

	if err := ensureLocalAdmin(ctx, cfg, txAuditDownStore{db}, rec, log); err == nil {
		t.Fatal("ensureLocalAdmin succeeded with a failing audit insert")
	}
	if _, err := db.GetUserByEmail(ctx, "admin@example.com"); !errors.Is(err, models.ErrNotFound) {
		t.Fatalf("admin after the failed start: %v, want not found", err)
	}
	if err := ensureLocalAdmin(ctx, cfg, db, rec, log); err != nil {
		t.Fatal(err)
	}

	cfg.Auth.Local.AdminPassword = "a different configured password"
	if err := ensureLocalAdmin(ctx, cfg, txAuditDownStore{db}, rec, log); err == nil {
		t.Fatal("password change succeeded with a failing audit insert")
	}
	admin, err := db.GetUserByEmail(ctx, "admin@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if !auth.VerifyLocalPassword(admin.PasswordHash, "correct horse battery") {
		t.Fatal("the rolled-back password change replaced the password")
	}
	if err := ensureLocalAdmin(ctx, cfg, db, rec, log); err != nil {
		t.Fatal(err)
	}
	events, err := db.ListAuditEvents(ctx, models.AuditFilter{Ascending: true, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[0].Action != string(audit.UserCreate) || events[1].Action != string(audit.UserPasswordSet) {
		t.Fatalf("events = %+v, want user.create then user_password.set", events)
	}
}
