package core

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"

	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/internal/store/postgres"
	"github.com/mr-karan/logchef/internal/store/postgres/postgrestest"
	"github.com/mr-karan/logchef/pkg/models"
)

func TestInitAdminUsersAuditsCreatesAndPromotions(t *testing.T) {
	db := newTestDB(t)
	ctx := t.Context()
	rec := audit.New(audit.Options{Store: db, Logger: discardLogger()})
	member := &models.User{Email: "member@example.com", FullName: "Member", Role: models.UserRoleMember, Status: models.UserStatusActive, AccountType: models.UserAccountTypeHuman}
	admin := &models.User{Email: "admin@example.com", FullName: "Admin", Role: models.UserRoleAdmin, Status: models.UserStatusActive, AccountType: models.UserAccountTypeHuman}
	for _, u := range []*models.User{member, admin} {
		if err := db.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}

	emails := []string{"new@example.com", "member@example.com", "admin@example.com"}
	if err := InitAdminUsers(ctx, db, rec, discardLogger(), emails); err != nil {
		t.Fatalf("InitAdminUsers: %v", err)
	}
	created, err := db.GetUserByEmail(ctx, "new@example.com")
	if err != nil {
		t.Fatal(err)
	}

	events, err := db.ListAuditEvents(ctx, models.AuditFilter{Ascending: true, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("stored %d events, want user.create and user.update (none for the admin): %+v", len(events), events)
	}
	create, update := events[0], events[1]
	for _, e := range events {
		if e.ActorType != models.AuditActorSystem || e.AuthMethod != models.AuditAuthStartup || e.ActorID != nil {
			t.Errorf("%s actor = %s/%s/%v, want system/startup", e.Action, e.ActorType, e.AuthMethod, e.ActorID)
		}
	}
	if create.Action != string(audit.UserCreate) || create.TargetID != strconv.Itoa(int(created.ID)) {
		t.Errorf("first event = %s on %s, want user.create on %d", create.Action, create.TargetID, created.ID)
	}
	if update.Action != string(audit.UserUpdate) || update.TargetID != strconv.Itoa(int(member.ID)) {
		t.Errorf("second event = %s on %s, want user.update on %d", update.Action, update.TargetID, member.ID)
	}
	var changes map[string]struct {
		From any `json:"from"`
		To   any `json:"to"`
	}
	if err := json.Unmarshal(update.Changes, &changes); err != nil {
		t.Fatal(err)
	}
	if len(changes) != 1 || changes["role"].From != "member" || changes["role"].To != "admin" {
		t.Errorf("promotion changes = %+v, want only role member to admin", changes)
	}

	if err := InitAdminUsers(ctx, db, rec, discardLogger(), emails); err != nil {
		t.Fatal(err)
	}
	if again, _ := db.ListAuditEvents(ctx, models.AuditFilter{Limit: 10}); len(again) != 2 {
		t.Errorf("a second start recorded %d new events, want none", len(again)-2)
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

// A create or promotion whose event cannot be stored rolls back and fails
// initialization; the next start does it.
func TestInitAdminUsersFailsWhenAuditInsertFails(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			var db store.Store
			if backend == "postgres" {
				pg, err := postgres.New(context.Background(), postgres.Options{Logger: discardLogger(), Config: config.PostgresConfig{DSN: postgrestest.DSN(t)}})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = pg.Close() })
				db = pg
			} else {
				db = newTestDB(t)
			}
			initAdminUsersFailsWhenAuditInsertFails(t, db)
		})
	}
}

func initAdminUsersFailsWhenAuditInsertFails(t *testing.T, db store.Store) {
	ctx := t.Context()
	rec := audit.New(audit.Options{Store: db, Logger: discardLogger()})
	member := &models.User{Email: "member@example.com", FullName: "Member", Role: models.UserRoleMember, Status: models.UserStatusActive, AccountType: models.UserAccountTypeHuman}
	if err := db.CreateUser(ctx, member); err != nil {
		t.Fatal(err)
	}
	emails := []string{"new@example.com", "member@example.com"}

	if err := InitAdminUsers(ctx, txAuditDownStore{db}, rec, discardLogger(), emails); err == nil {
		t.Fatal("InitAdminUsers succeeded with a failing audit insert")
	}
	if _, err := db.GetUserByEmail(ctx, "new@example.com"); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("new admin after the failed start: %v, want not found", err)
	}
	if u, err := db.GetUser(ctx, member.ID); err != nil || u.Role != models.UserRoleMember {
		t.Errorf("member after the failed start: %+v, %v; want still a member", u, err)
	}

	if err := InitAdminUsers(ctx, db, rec, discardLogger(), emails); err != nil {
		t.Fatalf("InitAdminUsers after the audit table recovered: %v", err)
	}
	if events, _ := db.ListAuditEvents(ctx, models.AuditFilter{Limit: 10}); len(events) != 2 {
		t.Errorf("stored %d events, want the create and the promotion", len(events))
	}
}
