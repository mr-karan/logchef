package core

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/core/access"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/internal/store/postgres"
	"github.com/mr-karan/logchef/internal/store/postgres/postgrestest"
	"github.com/mr-karan/logchef/pkg/models"
)

// Fixed fake hashes: these tests check which hash is stored, not bcrypt.
const (
	hashOne   = "$2a$10$hash-one-hash-one-hash-one-hash-one-hash-one-hash-one"
	hashTwo   = "$2a$10$hash-two-hash-two-hash-two-hash-two-hash-two-hash-two"
	hashThree = "$2a$10$hash-three-hash-three-hash-three-hash-three-hash-thr"
)

// eachPasswordStore runs fn on SQLite and, when LOGCHEF_TEST_POSTGRES_DSN is
// set, on Postgres, where the row lock is SELECT ... FOR UPDATE.
func eachPasswordStore(t *testing.T, fn func(t *testing.T, db store.Store)) {
	t.Run("sqlite", func(t *testing.T) { fn(t, newTestDB(t)) })
	t.Run("postgres", func(t *testing.T) {
		pg, err := postgres.New(context.Background(), postgres.Options{Logger: discardLogger(), Config: config.PostgresConfig{DSN: postgrestest.DSN(t)}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { pg.Close() })
		fn(t, pg)
	})
}

type passwordFixture struct {
	t  *testing.T
	db store.Store
}

func (f passwordFixture) user(ctx context.Context, email string, role models.UserRole, hash string) *models.User {
	f.t.Helper()
	u := &models.User{Email: email, FullName: email, Role: role, Status: models.UserStatusActive, AccountType: models.UserAccountTypeHuman}
	if err := f.db.CreateUser(ctx, u); err != nil {
		f.t.Fatal(err)
	}
	if hash != "" {
		if err := f.db.SetUserPasswordHash(ctx, u.ID, hash); err != nil {
			f.t.Fatal(err)
		}
		u.PasswordHash = hash
	}
	return u
}

func (f passwordFixture) session(ctx context.Context, u *models.User) models.SessionID {
	f.t.Helper()
	id := models.SessionID(fmt.Sprintf("pw-%d-%d", u.ID, time.Now().UnixNano()))
	if err := f.db.CreateSession(ctx, &models.Session{ID: id, UserID: u.ID, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		f.t.Fatal(err)
	}
	return id
}

func (f passwordFixture) storedHash(ctx context.Context, u *models.User) string {
	f.t.Helper()
	got, err := f.db.GetUser(ctx, u.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	return got.PasswordHash
}

func (f passwordFixture) sessionExists(ctx context.Context, id models.SessionID) bool {
	f.t.Helper()
	_, err := f.db.GetSession(ctx, id)
	if err != nil && !models.IsNotFound(err) {
		f.t.Fatal(err)
	}
	return err == nil
}

func noGuard(*models.User) error { return nil }

// countingRecorder counts the events a write tried to store.
type countingRecorder struct {
	mu    sync.Mutex
	calls int
	fail  error
}

func (r *countingRecorder) record(store.StoreOps, *models.User) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	return r.fail
}

func (r *countingRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func adminSession(u *models.User) access.Principal { return access.SessionPrincipal(u) }

// A self-service change verified the old password, then an admin reset
// committed. The change must fail and the admin's password must stand.
func TestChangeOwnPasswordLosesToAdminReset(t *testing.T) {
	eachPasswordStore(t, func(t *testing.T, db store.Store) {
		ctx := context.Background()
		f := passwordFixture{t, db}
		admin := f.user(ctx, "admin@example.com", models.UserRoleAdmin, "")
		user := f.user(ctx, "user@example.com", models.UserRoleMember, hashOne)
		keep := f.session(ctx, user)
		verified := user.PasswordHash // what the handler checked

		rec := &countingRecorder{}
		if _, err := SetUserPassword(ctx, db, adminSession(admin), user.ID, hashTwo, noGuard, rec.record); err != nil {
			t.Fatalf("admin reset: %v", err)
		}
		err := ChangeOwnPassword(ctx, db, user.ID, keep, verified, hashThree, noGuard, rec.record)
		if !errors.Is(err, ErrPasswordChangedConcurrently) {
			t.Fatalf("self change after reset: %v, want ErrPasswordChangedConcurrently", err)
		}
		if got := f.storedHash(ctx, user); got != hashTwo {
			t.Errorf("stored hash %q, want the admin's", got)
		}
		if rec.count() != 1 {
			t.Errorf("recorded %d events, want only the reset's", rec.count())
		}
	})
}

// Two self-service changes from two sessions, both after verifying the same
// current password: exactly one commits.
func TestTwoSelfChangesOnlyOneWins(t *testing.T) {
	eachPasswordStore(t, func(t *testing.T, db store.Store) {
		ctx := context.Background()
		f := passwordFixture{t, db}
		user := f.user(ctx, "user@example.com", models.UserRoleMember, hashOne)
		sessions := []models.SessionID{f.session(ctx, user), f.session(ctx, user)}
		next := []string{hashTwo, hashThree}

		rec := &countingRecorder{}
		errs := make([]error, 2)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range 2 {
			wg.Go(func() {
				<-start
				errs[i] = ChangeOwnPassword(ctx, db, user.ID, sessions[i], hashOne, next[i], noGuard, rec.record)
			})
		}
		close(start)
		wg.Wait()

		winner := -1
		for i, err := range errs {
			switch {
			case err == nil:
				if winner != -1 {
					t.Fatal("both changes committed")
				}
				winner = i
			case errors.Is(err, ErrPasswordChangedConcurrently), errors.Is(err, models.ErrDatabaseBusy):
			default:
				t.Fatalf("change %d: %v", i, err)
			}
		}
		if winner == -1 {
			t.Fatalf("neither change committed: %v", errs)
		}
		if got := f.storedHash(ctx, user); got != next[winner] {
			t.Errorf("stored hash %q, want the winner's %q", got, next[winner])
		}
		if !f.sessionExists(ctx, sessions[winner]) || f.sessionExists(ctx, sessions[1-winner]) {
			t.Error("the winner's session must survive and the loser's must end")
		}
		if rec.count() != 1 {
			t.Errorf("recorded %d events, want 1", rec.count())
		}
	})
}

func TestChangeOwnPasswordNeedsLiveSessionAndAccount(t *testing.T) {
	eachPasswordStore(t, func(t *testing.T, db store.Store) {
		ctx := context.Background()
		f := passwordFixture{t, db}
		rec := &countingRecorder{}

		// The calling session ended (signed out elsewhere) before the write.
		user := f.user(ctx, "gone@example.com", models.UserRoleMember, hashOne)
		keep := f.session(ctx, user)
		if err := db.DeleteSession(ctx, keep); err != nil {
			t.Fatal(err)
		}
		if err := ChangeOwnPassword(ctx, db, user.ID, keep, hashOne, hashTwo, noGuard, rec.record); !errors.Is(err, ErrSessionNotFound) {
			t.Errorf("ended session: %v, want ErrSessionNotFound", err)
		}
		// Another user's session cannot be the one kept.
		other := f.user(ctx, "other@example.com", models.UserRoleMember, hashOne)
		if err := ChangeOwnPassword(ctx, db, user.ID, f.session(ctx, other), hashOne, hashTwo, noGuard, rec.record); !errors.Is(err, ErrSessionNotFound) {
			t.Errorf("foreign session: %v, want ErrSessionNotFound", err)
		}
		// The account was deactivated after the session was validated.
		inactive := f.user(ctx, "inactive@example.com", models.UserRoleMember, hashOne)
		inactiveSession := f.session(ctx, inactive)
		inactive.Status = models.UserStatusInactive
		if err := db.UpdateUser(ctx, inactive); err != nil {
			t.Fatal(err)
		}
		if err := ChangeOwnPassword(ctx, db, inactive.ID, inactiveSession, hashOne, hashTwo, noGuard, rec.record); !errors.Is(err, ErrSessionNotFound) {
			t.Errorf("inactive account: %v, want ErrSessionNotFound", err)
		}
		// The guard sees the locked row.
		refused := errors.New("config owns this password")
		if err := ChangeOwnPassword(ctx, db, other.ID, f.session(ctx, other), hashOne, hashTwo, func(*models.User) error { return refused }, rec.record); !errors.Is(err, refused) {
			t.Errorf("guard: %v", err)
		}
		for _, u := range []*models.User{user, other, inactive} {
			if got := f.storedHash(ctx, u); got != hashOne {
				t.Errorf("%s: a refused change wrote %q", u.Email, got)
			}
		}
		if rec.count() != 0 {
			t.Errorf("refused changes recorded %d events", rec.count())
		}
	})
}

// preWriteStore commits a change right before each transaction starts, the
// way a concurrent request would between a handler's checks and its write.
type preWriteStore struct {
	store.Store
	pre func()
}

func (s *preWriteStore) WithTx(ctx context.Context, fn func(tx store.StoreOps) error) error {
	if s.pre != nil {
		s.pre()
		s.pre = nil
	}
	return s.Store.WithTx(ctx, fn)
}

func TestSetUserPasswordChecksTheLockedRow(t *testing.T) {
	eachPasswordStore(t, func(t *testing.T, db store.Store) {
		ctx := context.Background()
		f := passwordFixture{t, db}
		admin := f.user(ctx, "admin@example.com", models.UserRoleAdmin, "")
		user := f.user(ctx, "user@example.com", models.UserRoleMember, "")
		live := f.session(ctx, user)

		// The handler saw no password; another reset committed before the
		// lock. "initial" comes from the locked row, so it is a reset.
		racing := &preWriteStore{Store: db, pre: func() {
			if err := db.SetUserPasswordHash(ctx, user.ID, hashOne); err != nil {
				t.Fatal(err)
			}
		}}
		rec := &countingRecorder{}
		before, err := SetUserPassword(ctx, racing, adminSession(admin), user.ID, hashTwo, noGuard, rec.record)
		if err != nil {
			t.Fatal(err)
		}
		if before.PasswordHash != hashOne {
			t.Errorf("locked row hash %q, want the racing reset's", before.PasswordHash)
		}
		if f.sessionExists(ctx, live) {
			t.Error("the reset left a session alive")
		}

		// A users:write token is refused, whatever the target.
		token := &models.APIToken{ID: 1, UserID: admin.ID, Scopes: []models.TokenScope{models.TokenScopeUsersWrite}}
		if _, err := SetUserPassword(ctx, db, access.APITokenPrincipal(admin, token), user.ID, hashThree, noGuard, rec.record); !errors.Is(err, ErrPasswordWriteForbidden) {
			t.Errorf("users:write token: %v, want ErrPasswordWriteForbidden", err)
		}
		// The admin's own account goes through Settings.
		if _, err := SetUserPassword(ctx, db, adminSession(admin), admin.ID, hashThree, noGuard, rec.record); !errors.Is(err, ErrOwnPasswordViaSettings) {
			t.Errorf("own account: %v", err)
		}
		// A service account is not a user here.
		svc := &models.User{Email: "svc@example.com", FullName: "svc", Role: models.UserRoleMember, Status: models.UserStatusActive, AccountType: models.UserAccountTypeService}
		if err := db.CreateUser(ctx, svc); err != nil {
			t.Fatal(err)
		}
		if _, err := SetUserPassword(ctx, db, adminSession(admin), svc.ID, hashThree, noGuard, rec.record); !errors.Is(err, ErrUserNotFound) {
			t.Errorf("service account: %v, want ErrUserNotFound", err)
		}
		// A failed event insert rolls the write back.
		failing := &countingRecorder{fail: errors.New("audit down")}
		other := f.user(ctx, "other@example.com", models.UserRoleMember, hashOne)
		otherSession := f.session(ctx, other)
		if _, err := SetUserPassword(ctx, db, adminSession(admin), other.ID, hashTwo, noGuard, failing.record); err == nil {
			t.Fatal("a failed event insert did not fail the write")
		}
		if f.storedHash(ctx, other) != hashOne || !f.sessionExists(ctx, otherSession) {
			t.Error("a failed event insert left the write committed")
		}
		if got := f.storedHash(ctx, user); got != hashTwo {
			t.Errorf("refused writes changed the stored hash to %q", got)
		}
	})
}

func TestCreateUserWithPasswordIsOneTransaction(t *testing.T) {
	eachPasswordStore(t, func(t *testing.T, db store.Store) {
		ctx := context.Background()
		f := passwordFixture{t, db}
		admin := f.user(ctx, "admin@example.com", models.UserRoleAdmin, "")
		log := discardLogger()

		failing := &countingRecorder{fail: errors.New("audit down")}
		if _, err := CreateUserWithPassword(ctx, db, log, adminSession(admin), "rolled@example.com", "Rolled Back", "", "", hashOne, noGuard, failing.record); err == nil {
			t.Fatal("a failed event insert did not fail the create")
		}
		if _, err := db.GetUserByEmail(ctx, "rolled@example.com"); !models.IsNotFound(err) {
			t.Errorf("a failed event insert left the user: %v", err)
		}
		refused := errors.New("config owns this account")
		guard := func(u *models.User) error {
			if u.Email == "bootstrap@example.com" {
				return refused
			}
			return nil
		}
		if _, err := CreateUserWithPassword(ctx, db, log, adminSession(admin), " Bootstrap@Example.com ", "Bootstrap", "", "", hashOne, guard, failing.record); !errors.Is(err, refused) {
			t.Errorf("guard sees the normalized email: %v", err)
		}
		token := &models.APIToken{ID: 1, UserID: admin.ID, Scopes: []models.TokenScope{models.TokenScopeUsersWrite}}
		if _, err := CreateUserWithPassword(ctx, db, log, access.APITokenPrincipal(admin, token), "planted@example.com", "Planted", models.UserRoleAdmin, models.UserStatusInactive, hashOne, noGuard, failing.record); !errors.Is(err, ErrPasswordWriteForbidden) {
			t.Errorf("users:write token: %v", err)
		}
		rec := &countingRecorder{}
		created, err := CreateUserWithPassword(ctx, db, log, adminSession(admin), "made@example.com", "Made Here", "", "", hashOne, noGuard, rec.record)
		if err != nil {
			t.Fatal(err)
		}
		if f.storedHash(ctx, created) != hashOne || rec.count() != 1 {
			t.Errorf("create stored %q with %d events", f.storedHash(ctx, created), rec.count())
		}
	})
}

// A sign-in verified the old password, then a reset committed: the sign-in
// must not get a session that outlives the reset.
func TestCreateLocalSessionAfterReset(t *testing.T) {
	eachPasswordStore(t, func(t *testing.T, db store.Store) {
		ctx := context.Background()
		f := passwordFixture{t, db}
		admin := f.user(ctx, "admin@example.com", models.UserRoleAdmin, "")
		user := f.user(ctx, "user@example.com", models.UserRoleMember, hashOne)
		log := discardLogger()
		verified := user.PasswordHash

		if _, err := SetUserPassword(ctx, db, adminSession(admin), user.ID, hashTwo, noGuard, (&countingRecorder{}).record); err != nil {
			t.Fatal(err)
		}
		if _, err := CreateLocalSession(ctx, db, log, user.ID, verified, time.Hour, 5); !errors.Is(err, ErrLocalCredentialsChanged) {
			t.Fatalf("sign-in with a reset password: %v, want ErrLocalCredentialsChanged", err)
		}
		if n, err := db.CountUserSessions(ctx, user.ID); err != nil || n != 0 {
			t.Errorf("sessions after the refused sign-in: %d, %v", n, err)
		}

		// Deactivated between the check and the insert.
		user.Status = models.UserStatusInactive
		if err := db.UpdateUser(ctx, user); err != nil {
			t.Fatal(err)
		}
		if _, err := CreateLocalSession(ctx, db, log, user.ID, hashTwo, time.Hour, 5); !errors.Is(err, ErrLocalCredentialsChanged) {
			t.Errorf("inactive: %v", err)
		}

		fresh := f.user(ctx, "fresh@example.com", models.UserRoleMember, hashOne)
		session, err := CreateLocalSession(ctx, db, log, fresh.ID, hashOne, time.Hour, 5)
		if err != nil || session.UserID != fresh.ID {
			t.Fatalf("sign-in with the current password: %v", err)
		}
	})
}

// An admin demoted or deactivated after the request authenticated, but
// before the write, is refused: the transaction re-reads the actor.
func TestPasswordWritesRecheckTheActor(t *testing.T) {
	eachPasswordStore(t, func(t *testing.T, db store.Store) {
		ctx := context.Background()
		f := passwordFixture{t, db}
		log := discardLogger()
		target := f.user(ctx, "target@example.com", models.UserRoleMember, hashOne)
		targetSession := f.session(ctx, target)

		for _, tc := range []struct {
			name   string
			change func(actor *models.User)
		}{
			{"demoted", func(a *models.User) { a.Role = models.UserRoleMember }},
			{"deactivated", func(a *models.User) { a.Status = models.UserStatusInactive }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				actor := f.user(ctx, tc.name+"-admin@example.com", models.UserRoleAdmin, "")
				// The principal is what requireAuth loaded: an active admin.
				principal := adminSession(actor)
				staled := func() *preWriteStore {
					return &preWriteStore{Store: db, pre: func() {
						changed := *actor
						tc.change(&changed)
						if err := db.UpdateUser(ctx, &changed); err != nil {
							t.Fatal(err)
						}
					}}
				}
				rec := &countingRecorder{}
				if _, err := SetUserPassword(ctx, staled(), principal, target.ID, hashTwo, noGuard, rec.record); !errors.Is(err, ErrPasswordWriteForbidden) {
					t.Errorf("set: %v, want ErrPasswordWriteForbidden", err)
				}
				if err := db.UpdateUser(ctx, actor); err != nil { // restore for the create case
					t.Fatal(err)
				}
				email := tc.name + "-created@example.com"
				if _, err := CreateUserWithPassword(ctx, staled(), log, principal, email, "Created User", models.UserRoleAdmin, "", hashTwo, noGuard, rec.record); !errors.Is(err, ErrPasswordWriteForbidden) {
					t.Errorf("create: %v, want ErrPasswordWriteForbidden", err)
				}
				if _, err := db.GetUserByEmail(ctx, email); !models.IsNotFound(err) {
					t.Errorf("a stale actor created %s: %v", email, err)
				}
				if rec.count() != 0 {
					t.Errorf("refused writes recorded %d events", rec.count())
				}
			})
		}
		if f.storedHash(ctx, target) != hashOne || !f.sessionExists(ctx, targetSession) {
			t.Error("a stale actor changed the target's password or sessions")
		}

		// The system principal has no user row to re-read.
		if _, err := SetUserPassword(ctx, db, access.SystemPrincipal(), target.ID, hashThree, noGuard, (&countingRecorder{}).record); err != nil {
			t.Errorf("system principal: %v", err)
		}
	})
}
