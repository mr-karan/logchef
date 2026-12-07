package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/mr-karan/logchef/internal/core/access"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

// Local-auth password writes. Each one runs in a single transaction that
// locks the user row, checks the locked row again, writes the hash, ends
// sessions and stores the audit event, so no password changes without its
// event and no check runs against a stale read.

var (
	// ErrPasswordWriteForbidden means the credential may not set a password.
	// A password lets its holder sign in as the user, so setting one needs
	// an admin's browser session or an admin's API token with '*' scope;
	// users:write alone is not enough.
	ErrPasswordWriteForbidden = errors.New("setting a password requires an admin browser session or an API token with '*' scope")
	// ErrOwnPasswordViaSettings refuses the admin route for the caller's own
	// account, which must change through the current-password check.
	ErrOwnPasswordViaSettings = errors.New("change your own password from Settings, which asks for your current password")
	// ErrPasswordChangedConcurrently means the stored password is no longer
	// the one the caller proved, because another change committed first.
	ErrPasswordChangedConcurrently = errors.New("the password changed while this request ran; sign in again and retry")
	// ErrLocalCredentialsChanged means a sign-in verified a password that is
	// no longer current, or the account stopped being able to sign in.
	ErrLocalCredentialsChanged = errors.New("local credentials changed during sign-in")
)

// AuthorizePasswordWrite allows a password-bearing write (create with a
// password, set or reset) only for the system, an active admin's browser
// session, or an active admin's API token with '*' scope.
func AuthorizePasswordWrite(principal access.Principal) error {
	switch principal.Method {
	case access.AuthSystem:
		return nil
	case access.AuthSession:
		if principal.User != nil && isActiveAdmin(principal.User) {
			return nil
		}
	case access.AuthAPIToken:
		if principal.User != nil && isActiveAdmin(principal.User) && principal.Require(models.TokenScopeAll) == nil {
			return nil
		}
	case access.AuthOAuth, access.AuthAssistant, access.AuthReport:
	}
	return ErrPasswordWriteForbidden
}

// PasswordGuard refuses a write for a reason core cannot see, such as the
// account whose password the server config owns. It sees the locked row.
type PasswordGuard func(user *models.User) error

// PasswordRecorder stores the audit event of a write through tx, after the
// write and before the commit. Its error aborts the transaction.
type PasswordRecorder func(tx store.StoreOps, before *models.User) error

// CreateUserWithPassword creates a user with a local-auth password hash and
// stores its event, all in one transaction.
func CreateUserWithPassword(ctx context.Context, db store.Store, log *slog.Logger, principal access.Principal, email, fullName string, role models.UserRole, status models.UserStatus, passwordHash string, guard PasswordGuard, record PasswordRecorder) (*models.User, error) {
	if err := AuthorizePasswordWrite(principal); err != nil {
		return nil, err
	}
	var created *models.User
	err := db.WithTx(ctx, func(tx store.StoreOps) error {
		actor, err := freshActor(ctx, tx, principal)
		if err != nil {
			return err
		}
		user, err := CheckNewUser(ctx, tx, log, actor, email, fullName, role, status)
		if err != nil {
			return err
		}
		if err := guard(user); err != nil {
			return err
		}
		if err := tx.CreateUser(ctx, user); err != nil {
			return fmt.Errorf("error creating user: %w", err)
		}
		if err := tx.SetUserPasswordHash(ctx, user.ID, passwordHash); err != nil {
			return fmt.Errorf("error setting user password: %w", err)
		}
		if err := record(tx, user); err != nil {
			return err
		}
		created = user
		return nil
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

// SetUserPassword sets or replaces another user's local-auth password and
// ends all of that user's sessions. It returns the user as locked before the
// write, so the caller can tell a first password from a reset.
func SetUserPassword(ctx context.Context, db store.Store, principal access.Principal, userID models.UserID, passwordHash string, guard PasswordGuard, record PasswordRecorder) (*models.User, error) {
	var before *models.User
	err := db.WithTx(ctx, func(tx store.StoreOps) error {
		locked, err := lockHumanUser(ctx, tx, userID)
		if err != nil {
			return err
		}
		if principal.User != nil && principal.User.ID == locked.ID {
			return ErrOwnPasswordViaSettings
		}
		if err := guard(locked); err != nil {
			return err
		}
		if _, err := freshActor(ctx, tx, principal); err != nil {
			return err
		}
		if err := tx.SetUserPasswordHash(ctx, userID, passwordHash); err != nil {
			return fmt.Errorf("error setting user password: %w", err)
		}
		if err := tx.DeleteUserSessions(ctx, userID); err != nil {
			return fmt.Errorf("error deleting user sessions: %w", err)
		}
		if err := record(tx, locked); err != nil {
			return err
		}
		before = locked
		return nil
	})
	if err != nil {
		return nil, err
	}
	return before, nil
}

// ChangeOwnPassword replaces the caller's password after the handler checked
// the current one against verifiedHash. Under the row lock it requires that
// the account can still sign in, that verifiedHash is still the stored hash
// (so of two racing changes only one wins, and an admin reset in between
// stands), and that the session keep still exists. It ends the user's other
// sessions and keeps keep.
func ChangeOwnPassword(ctx context.Context, db store.Store, userID models.UserID, keep models.SessionID, verifiedHash, passwordHash string, guard PasswordGuard, record PasswordRecorder) error {
	return db.WithTx(ctx, func(tx store.StoreOps) error {
		locked, err := lockHumanUser(ctx, tx, userID)
		if err != nil {
			return err
		}
		if locked.Status != models.UserStatusActive {
			return ErrSessionNotFound
		}
		if err := guard(locked); err != nil {
			return err
		}
		if locked.PasswordHash == "" || locked.PasswordHash != verifiedHash {
			return ErrPasswordChangedConcurrently
		}
		session, err := tx.GetSession(ctx, keep)
		if err != nil {
			if models.IsNotFound(err) {
				return ErrSessionNotFound
			}
			return fmt.Errorf("error loading session: %w", err)
		}
		if session.UserID != userID || !time.Now().Before(session.ExpiresAt) {
			return ErrSessionNotFound
		}
		if err := tx.SetUserPasswordHash(ctx, userID, passwordHash); err != nil {
			return fmt.Errorf("error setting user password: %w", err)
		}
		if err := tx.DeleteUserSessionsExcept(ctx, userID, keep); err != nil {
			return fmt.Errorf("error deleting other user sessions: %w", err)
		}
		return record(tx, locked)
	})
}

// CreateLocalSession creates a session for a local sign-in whose password
// the handler checked against verifiedHash. Under the row lock it requires
// that verifiedHash is still the stored hash and that the account can still
// sign in, so a reset that commits between the check and the insert leaves
// no session behind.
func CreateLocalSession(ctx context.Context, db store.Store, log *slog.Logger, userID models.UserID, verifiedHash string, duration time.Duration, maxConcurrent int) (*models.Session, error) {
	var session *models.Session
	err := db.WithTx(ctx, func(tx store.StoreOps) error {
		locked, err := lockHumanUser(ctx, tx, userID)
		if err != nil {
			if errors.Is(err, ErrUserNotFound) {
				return ErrLocalCredentialsChanged
			}
			return err
		}
		if locked.Status != models.UserStatusActive || locked.PasswordHash == "" || locked.PasswordHash != verifiedHash {
			return ErrLocalCredentialsChanged
		}
		session, err = CreateSession(ctx, tx, log, userID, duration, maxConcurrent)
		return err
	})
	if err != nil {
		return nil, err
	}
	return session, nil
}

// freshActor re-reads the acting user inside the write transaction, so an
// admin demoted or deactivated after the request authenticated cannot still
// write a password. The read takes no lock: locking the actor's row as well
// as the target's could deadlock two admins acting on each other. The
// system principal has no user row and passes unchanged.
func freshActor(ctx context.Context, tx store.StoreOps, principal access.Principal) (access.Principal, error) {
	if principal.Method == access.AuthSystem {
		return principal, nil
	}
	if principal.User == nil {
		return principal, ErrPasswordWriteForbidden
	}
	actor, err := tx.GetUser(ctx, principal.User.ID)
	if err != nil {
		if models.IsNotFound(err) {
			return principal, ErrPasswordWriteForbidden
		}
		return principal, fmt.Errorf("error loading acting user: %w", err)
	}
	fresh := principal
	fresh.User = actor
	if err := AuthorizePasswordWrite(fresh); err != nil {
		return principal, err
	}
	return fresh, nil
}

// lockHumanUser locks a human user's row. A service account is not found.
func lockHumanUser(ctx context.Context, tx store.StoreOps, userID models.UserID) (*models.User, error) {
	locked, err := tx.GetUserForUpdate(ctx, userID)
	if err != nil {
		if models.IsNotFound(err) {
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("error loading user: %w", err)
	}
	if locked.AccountType == models.UserAccountTypeService {
		return nil, ErrUserNotFound
	}
	return locked, nil
}
