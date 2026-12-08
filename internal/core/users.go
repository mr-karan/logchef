package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/core/access"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

// --- User/Shared Error Definitions ---
// Keep shared errors here for now, or move to a dedicated errors.go later.

var (
	// ErrUserNotFound is returned when a user is not found.
	ErrUserNotFound = errors.New("user not found")
	// ErrCannotDeleteLastAdmin is returned when an operation would remove the last active admin.
	ErrCannotDeleteLastAdmin = errors.New("cannot delete, deactivate, or demote the last admin user")
	// ErrAdminGrantForbidden means the credential cannot grant active admin access.
	ErrAdminGrantForbidden = errors.New("granting active admin access requires a browser session or an API token with '*' scope")
	// ErrUserAlreadyExists is returned when trying to create a user that already exists.
	ErrUserAlreadyExists = errors.New("user already exists")
	// ErrTeamAlreadyExists is returned when trying to create a team that already exists.
	ErrTeamAlreadyExists = errors.New("team already exists")
	// ErrInvalidRole is returned for invalid user or team roles.
	ErrInvalidRole = errors.New("invalid role specified")
	// ErrInvalidStatus is returned for invalid user status.
	ErrInvalidStatus = errors.New("invalid status specified")

	// Define team/source errors here temporarily for IsNotFoundError, or reference from other files.
	// Ideally, these would live in teams.go and source.go respectively.
	ErrTeamNotFound = errors.New("team not found")
	// ErrTeamMemberNotFound is returned when a user is not a member of the team.
	ErrTeamMemberNotFound = errors.New("team member not found")
)

// --- User Validation Functions ---

// validateUserCreation validates parameters for creating a new user.
func validateUserCreation(email, fullName string, role models.UserRole) error {
	if len(email) > models.MaxEmailLength {
		return &ValidationError{Field: "email", Message: fmt.Sprintf("email must be at most %d bytes", models.MaxEmailLength)}
	}
	if email == "" {
		return &ValidationError{Field: "email", Message: "email is required"}
	}
	if !isValidEmail(email) { // Assumes isValidEmail is in validation.go
		return &ValidationError{Field: "email", Message: "invalid email format"}
	}
	if fullName == "" {
		return &ValidationError{Field: "fullName", Message: "full name is required"}
	}
	if len(fullName) < 2 || len(fullName) > 100 {
		return &ValidationError{Field: "fullName", Message: "full name must be between 2 and 100 characters"}
	}
	if !isValidFullName(fullName) { // Assumes isValidFullName is in validation.go
		return &ValidationError{Field: "fullName", Message: "full name contains invalid characters"}
	}
	if role != models.UserRoleAdmin && role != models.UserRoleMember {
		return &ValidationError{Field: "role", Message: "role must be either 'admin' or 'member'"}
	}
	return nil
}

// validateUserUpdate validates parameters for updating a user.
// It checks only the fields provided in updateData.
func validateUserUpdate(updateData models.User) error {
	// Full Name validation (if provided)
	if updateData.FullName != "" {
		if len(updateData.FullName) < 2 || len(updateData.FullName) > 100 {
			return &ValidationError{Field: "fullName", Message: "full name must be between 2 and 100 characters"}
		}
		if !isValidFullName(updateData.FullName) { // Assumes isValidFullName is in validation.go
			return &ValidationError{Field: "fullName", Message: "full name contains invalid characters"}
		}
	}

	// Role validation (if provided)
	if updateData.Role != "" {
		if updateData.Role != models.UserRoleAdmin && updateData.Role != models.UserRoleMember {
			return &ValidationError{Field: "role", Message: "role must be either 'admin' or 'member'"}
		}
	}

	// Status validation (if provided)
	if updateData.Status != "" {
		if updateData.Status != models.UserStatusActive && updateData.Status != models.UserStatusInactive {
			return &ValidationError{Field: "status", Message: "status must be either 'active' or 'inactive'"}
		}
	}

	return nil
}

// --- User Management Functions ---

// AuthorizeAdminTransition requires full credential authority to grant active admin access.
func AuthorizeAdminTransition(principal access.Principal, before, after models.User) error {
	if isActiveAdmin(&before) || !isActiveAdmin(&after) {
		return nil
	}
	if hasFullAuthority(principal) {
		return nil
	}
	return ErrAdminGrantForbidden
}

// hasFullAuthority reports whether the credential may grant or take over
// admin access: the system, a browser session, or an API token with '*' scope.
func hasFullAuthority(principal access.Principal) bool {
	return principal.Method == access.AuthSystem || principal.Method == access.AuthSession || (principal.Method == access.AuthAPIToken && principal.Require(models.TokenScopeAll) == nil)
}

// ListUsers returns all interactive users from the database.
func ListUsers(ctx context.Context, db store.StoreOps) ([]*models.User, error) {
	return db.ListUsers(ctx)
}

// ListServiceAccounts returns all non-login service principals.
func ListServiceAccounts(ctx context.Context, db store.StoreOps) ([]*models.User, error) {
	return db.ListServiceAccounts(ctx)
}

// CreateServiceAccount creates a service principal that can own scoped API tokens.
func CreateServiceAccount(ctx context.Context, db store.StoreOps, log *slog.Logger, name string) (*models.User, error) {
	name = strings.TrimSpace(name)
	if len(name) < 2 || len(name) > 100 {
		return nil, &ValidationError{Field: "name", Message: "service account name must be between 2 and 100 characters"}
	}

	email := fmt.Sprintf("svc-%d@service.logchef.internal", time.Now().UTC().UnixNano())
	user := &models.User{
		Email:       email,
		FullName:    name,
		Role:        models.UserRoleMember,
		Status:      models.UserStatusActive,
		AccountType: models.UserAccountTypeService,
		Timestamps: models.Timestamps{
			CreatedAt: time.Now().UTC(),
			UpdatedAt: time.Now().UTC(),
		},
	}
	if err := db.CreateUser(ctx, user); err != nil {
		log.Error("error creating service account in db", "error", err, "name", name)
		return nil, fmt.Errorf("error creating service account: %w", err)
	}
	return user, nil
}

// GetUser retrieves a specific user by their ID.
func GetUser(ctx context.Context, db store.StoreOps, id models.UserID) (*models.User, error) {
	user, err := db.GetUser(ctx, id)
	if err != nil {
		if models.IsNotFound(err) {
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("error getting user from db: %w", err)
	}
	return user, nil
}

// GetUserByEmail retrieves a specific user by their email address.
func GetUserByEmail(ctx context.Context, db store.StoreOps, email string) (*models.User, error) {
	user, err := db.GetUserByEmail(ctx, email)
	if err != nil {
		if models.IsNotFound(err) {
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("error getting user by email from db: %w", err)
	}
	return user, nil
}

// CreateUser creates a new user in the database.
func CreateUser(ctx context.Context, db store.StoreOps, log *slog.Logger, principal access.Principal, email, fullName string, role models.UserRole, status models.UserStatus) (*models.User, error) {
	user, err := CheckNewUser(ctx, db, log, principal, email, fullName, role, status)
	if err != nil {
		return nil, err
	}

	// Save to database
	if err := db.CreateUser(ctx, user); err != nil {
		log.Error("error creating user in db", "error", err, "email", user.Email)
		return nil, fmt.Errorf("error creating user: %w", err)
	}

	log.Debug("user created", "user_id", user.ID, "email", user.Email)
	// The user object now contains the ID and timestamps assigned by the DB
	return user, nil
}

// CheckNewUser runs every check of CreateUser without writing: defaults,
// authorization, validation and the duplicate-email check. It returns the
// user that CreateUser would insert.
func CheckNewUser(ctx context.Context, db store.StoreOps, log *slog.Logger, principal access.Principal, email, fullName string, role models.UserRole, status models.UserStatus) (*models.User, error) {
	email = models.NormalizeEmail(email)
	// Default role if empty
	if role == "" {
		role = models.UserRoleMember
	}
	// Default status if empty
	if status == "" {
		status = models.UserStatusActive
	}

	if err := AuthorizeAdminTransition(principal, models.User{}, models.User{Role: role, Status: status}); err != nil {
		return nil, err
	}

	// Validate input parameters
	if err := validateUserCreation(email, fullName, role); err != nil {
		return nil, err
	}
	// Validate status separately as it's not part of create validation func
	if status != models.UserStatusActive && status != models.UserStatusInactive {
		return nil, &ValidationError{Field: "status", Message: "status must be either 'active' or 'inactive'"}
	}

	// Check if user already exists
	_, err := db.GetUserByEmail(ctx, email)
	if err == nil {
		return nil, fmt.Errorf("%w: user with email %s", ErrUserAlreadyExists, email)
	}

	// Only proceed if it's a "not found" error, which is expected
	if !models.IsNotFound(err) {
		log.Error("error checking if user exists", "error", err, "email", email)
		return nil, fmt.Errorf("error checking if user exists: %w", err)
	}

	now := time.Now().UTC()
	return &models.User{
		Email:    email,
		FullName: fullName,
		Role:     role,
		Status:   status,
		Timestamps: models.Timestamps{
			CreatedAt: now,
			UpdatedAt: now,
		},
	}, nil
}

// GetOrCreateAutoProvisionedUser gets or creates a regular (member) user for
// JIT OIDC auto-provisioning. Unlike CreateUser, it does not pre-check
// existence before inserting: it always attempts the insert and, on a unique
// email conflict, re-fetches the existing row. This makes it safe for two
// concurrent first logins from the same email to both succeed instead of
// racing on a check-then-act window.
//
// The created user is left unmanaged (the DB default) so the provisioning
// reconciler never adopts or deletes it. created is true only for the call
// whose insert made the user.
func GetOrCreateAutoProvisionedUser(ctx context.Context, db store.StoreOps, log *slog.Logger, email, fullName string) (user *models.User, created bool, err error) {
	email = models.NormalizeEmail(email)
	if fullName == "" {
		fullName = email
	}
	if err := validateUserCreation(email, fullName, models.UserRoleMember); err != nil {
		return nil, false, err
	}

	now := time.Now().UTC()
	user = &models.User{
		Email:       email,
		FullName:    fullName,
		Role:        models.UserRoleMember,
		Status:      models.UserStatusActive,
		AccountType: models.UserAccountTypeHuman,
		Timestamps: models.Timestamps{
			CreatedAt: now,
			UpdatedAt: now,
		},
	}

	if err := db.CreateUser(ctx, user); err != nil {
		if models.IsConflict(err) {
			// Another concurrent login (or a pre-existing user) won the race;
			// re-fetch the row that now exists under the unique email constraint.
			existing, getErr := db.GetUserByEmail(ctx, email)
			if getErr != nil {
				log.Error("failed to re-fetch user after auto-provision conflict", "error", getErr, "email", email)
				return nil, false, fmt.Errorf("error re-fetching user after conflict: %w", getErr)
			}
			return existing, false, nil
		}
		log.Error("error auto-provisioning user in db", "error", err, "email", email)
		return nil, false, fmt.Errorf("error auto-provisioning user: %w", err)
	}

	log.Debug("user auto-provisioned", "user_id", user.ID, "email", user.Email)
	return user, true, nil
}

// requestMayRemoveAdmin reports whether an update could leave its target
// without an active admin role. Unknown values count as removals.
func requestMayRemoveAdmin(u models.User) bool {
	return (u.Role != "" && u.Role != models.UserRoleAdmin) ||
		(u.Status != "" && u.Status != models.UserStatusActive)
}

// UpdateUser authorizes the transition while preserving an active admin and
// revoking deactivated sessions. It returns the user before and after the
// update, both read under the row lock of the write.
// record, when set, runs last in the transaction with the result.
func UpdateUser(ctx context.Context, db store.Store, log *slog.Logger, principal access.Principal, userID models.UserID, updateData models.User,
	record func(tx store.StoreOps, before, after *models.User) error,
) (before, after *models.User, err error) {
	if err := validateUserUpdate(updateData); err != nil {
		return nil, nil, err
	}

	// Decide from the request alone so the advisory lock is always taken
	// before the row lock and never after a stale read.
	mayRemoveAdmin := requestMayRemoveAdmin(updateData)
	var deactivated bool
	if err := db.WithTx(ctx, thenRecord(func(tx store.StoreOps) error {
		var err error
		before, after, deactivated, err = writeUserUpdate(ctx, tx, log, principal, userID, updateData, mayRemoveAdmin)
		return err
	}, func(tx store.StoreOps) error {
		if record == nil {
			return nil
		}
		return record(tx, before, after)
	})); err != nil {
		if !errors.Is(err, ErrCannotDeleteLastAdmin) && !errors.Is(err, ErrUserNotFound) && !errors.Is(err, ErrAdminGrantForbidden) {
			log.Error("failed to update user", "error", err, "user_id", userID)
		}
		return nil, nil, err
	}

	if deactivated {
		log.Info("user.deactivated", "user_id", userID)
	} else {
		log.Debug("user updated", "user_id", userID)
	}
	return before, after, nil
}

// writeUserUpdate applies updateData to the locked user inside tx and
// returns the user before and after, and whether the update deactivated
// it. before and after are equal when nothing changed.
func writeUserUpdate(ctx context.Context, tx store.StoreOps, log *slog.Logger, principal access.Principal, userID models.UserID, updateData models.User, mayRemoveAdmin bool) (before, after *models.User, deactivated bool, err error) {
	if mayRemoveAdmin {
		if err := tx.LockMembershipWrites(ctx); err != nil {
			return nil, nil, false, err
		}
	}
	existing, err := tx.GetUserForUpdate(ctx, userID)
	if err != nil {
		if models.IsNotFound(err) {
			return nil, nil, false, ErrUserNotFound
		}
		return nil, nil, false, fmt.Errorf("error getting user for update: %w", err)
	}

	prior := *existing
	updated, deactivating, err := applyUserUpdates(existing, updateData)
	if err != nil {
		return nil, nil, false, err
	}
	if !updated {
		return &prior, existing, false, nil
	}
	if err := AuthorizeAdminTransition(principal, prior, *existing); err != nil {
		return nil, nil, false, err
	}
	if isActiveAdmin(&prior) && !isActiveAdmin(existing) {
		if err := ensureAnotherActiveAdmin(ctx, tx); err != nil {
			return nil, nil, false, err
		}
	}

	existing.UpdatedAt = time.Now().UTC()
	if err := tx.UpdateUser(ctx, existing); err != nil {
		return nil, nil, false, fmt.Errorf("error updating user: %w", err)
	}
	if deactivating {
		if err := RevokeUserSessions(ctx, tx, log, userID); err != nil {
			return nil, nil, false, fmt.Errorf("error revoking sessions for deactivated user: %w", err)
		}
	}
	return &prior, existing, deactivating, nil
}

// applyUserUpdates mutates existing in place from the provided updateData and
// reports whether anything changed, plus whether this update transitions the
// user to inactive (which the caller handles transactionally). It performs
// validation only — the last-admin guard and session revocation are the
// caller's responsibility so they can run atomically with the write.
func applyUserUpdates(existing *models.User, updateData models.User) (updated, deactivating bool, err error) {
	if updateData.FullName != "" && updateData.FullName != existing.FullName {
		existing.FullName = updateData.FullName
		updated = true
	}

	if changed, err := applyRoleUpdate(existing, updateData); err != nil {
		return false, false, err
	} else if changed {
		updated = true
	}

	changed, toInactive, err := applyStatusUpdate(existing, updateData)
	if err != nil {
		return false, false, err
	}
	if changed {
		updated = true
		deactivating = toInactive
	}

	return updated, deactivating, nil
}

func isActiveAdmin(user *models.User) bool {
	return user.Role == models.UserRoleAdmin && user.Status == models.UserStatusActive
}

// ensureAnotherActiveAdmin must run under LockMembershipWrites.
func ensureAnotherActiveAdmin(ctx context.Context, tx store.StoreOps) error {
	count, err := tx.CountAdminUsers(ctx)
	if err != nil {
		return fmt.Errorf("error counting admin users: %w", err)
	}
	if count <= 1 {
		return ErrCannotDeleteLastAdmin
	}
	return nil
}

func applyRoleUpdate(existing *models.User, updateData models.User) (bool, error) {
	if updateData.Role == "" || updateData.Role == existing.Role {
		return false, nil
	}
	if updateData.Role != models.UserRoleAdmin && updateData.Role != models.UserRoleMember {
		return false, fmt.Errorf("%w: must be '%s' or '%s'", ErrInvalidRole, models.UserRoleAdmin, models.UserRoleMember)
	}
	existing.Role = updateData.Role
	return true, nil
}

// applyStatusUpdate validates and applies a status change to existing in place.
// It returns whether the status changed and whether the new status is inactive
// (a deactivation). The last-admin guard is enforced by the caller inside the
// write transaction (see UpdateUser), not here.
func applyStatusUpdate(existing *models.User, updateData models.User) (changed, deactivating bool, err error) {
	if updateData.Status == "" || updateData.Status == existing.Status {
		return false, false, nil
	}
	if updateData.Status != models.UserStatusActive && updateData.Status != models.UserStatusInactive {
		return false, false, fmt.Errorf("%w: must be '%s' or '%s'", ErrInvalidStatus, models.UserStatusActive, models.UserStatusInactive)
	}
	existing.Status = updateData.Status
	return true, updateData.Status == models.UserStatusInactive, nil
}

// DeleteUser deletes a user from the database, along with any sessions the
// user holds. The user row and session rows are removed in the same
// transaction so a deleted user can never be left with a live session. It
// returns the user as read under the row lock of the delete.
// record, when set, runs last in the transaction with the result.
func DeleteUser(ctx context.Context, db store.Store, log *slog.Logger, id models.UserID,
	record func(tx store.StoreOps, deleted *models.User) error,
) (*models.User, error) {
	var deleted *models.User
	if err := db.WithTx(ctx, thenRecord(func(tx store.StoreOps) error {
		if err := tx.LockMembershipWrites(ctx); err != nil {
			return err
		}
		existing, err := tx.GetUserForUpdate(ctx, id)
		if err != nil {
			if models.IsNotFound(err) {
				return ErrUserNotFound
			}
			return fmt.Errorf("error checking existing user: %w", err)
		}
		if isActiveAdmin(existing) {
			if err := ensureAnotherActiveAdmin(ctx, tx); err != nil {
				return err
			}
		}
		if err := tx.DeleteUser(ctx, id); err != nil {
			return fmt.Errorf("error deleting user: %w", err)
		}
		if err := tx.DeleteUserSessions(ctx, id); err != nil {
			return fmt.Errorf("error deleting user sessions: %w", err)
		}
		deleted = existing
		return nil
	}, func(tx store.StoreOps) error {
		if record == nil {
			return nil
		}
		return record(tx, deleted)
	})); err != nil {
		// The last-admin guard is an expected validation rejection, not a
		// failure — don't log it at Error level.
		if !errors.Is(err, ErrCannotDeleteLastAdmin) {
			log.Error("failed to delete user and sessions", "error", err, "user_id", id)
		}
		return nil, err
	}

	log.Debug("user deleted", "user_id", id)
	return deleted, nil
}

// DeleteServiceAccount deletes a service principal and its
// tokens/memberships, and returns it as read under the row lock of the delete.
// record, when set, runs last in the transaction with the result.
func DeleteServiceAccount(ctx context.Context, db store.Store, log *slog.Logger, id models.UserID,
	record func(tx store.StoreOps, deleted *models.User) error,
) (*models.User, error) {
	var deleted *models.User
	err := db.WithTx(ctx, thenRecord(func(tx store.StoreOps) error {
		if err := tx.LockMembershipWrites(ctx); err != nil {
			return err
		}
		existing, err := tx.GetUserForUpdate(ctx, id)
		if err != nil {
			if models.IsNotFound(err) {
				return ErrUserNotFound
			}
			return fmt.Errorf("error checking existing service account: %w", err)
		}
		if existing.AccountType != models.UserAccountTypeService {
			return ErrUserNotFound
		}
		if err := tx.DeleteUser(ctx, id); err != nil {
			log.Error("failed to delete service account from db", "error", err, "user_id", id)
			return fmt.Errorf("error deleting service account: %w", err)
		}
		deleted = existing
		return nil
	}, func(tx store.StoreOps) error {
		if record == nil {
			return nil
		}
		return record(tx, deleted)
	}))
	if err != nil {
		return nil, err
	}
	return deleted, nil
}

// InitAdminUsers ensures that specified admin users exist and are configured
// correctly. Each user it creates or promotes is recorded as an audit event by
// the system actor, in the transaction of the change: a change whose event
// cannot be stored rolls back and fails initialization. Users already done
// stay done, and the next start skips them.
func InitAdminUsers(ctx context.Context, db store.Store, rec *audit.Recorder, log *slog.Logger, adminEmails []string) error {
	if len(adminEmails) == 0 {
		log.Warn("no admin emails configured, skipping admin user initialization")
		return nil
	}

	log.Debug("initializing admin users", "count", len(adminEmails))
	var setupErrors []error

	for _, email := range adminEmails {
		existing, err := db.GetUserByEmail(ctx, email)
		if err != nil {
			// Log the error type for debugging

			// Check if it's a "not found" error, which means we need to create the user
			if models.IsNotFound(err) {
				// User doesn't exist, create a new admin user
				log.Debug("creating admin user", "email", email)
				var batch *audit.Batch
				createErr := db.WithTx(ctx, func(tx store.StoreOps) error {
					created, err := CreateUser(ctx, tx, log, access.SystemPrincipal(), email, "Admin User", models.UserRoleAdmin, models.UserStatusActive)
					if err != nil {
						return err
					}
					batch, err = recordAdminUser(ctx, rec, tx, audit.UserCreate, nil, created)
					return err
				})
				if createErr != nil {
					errMsg := fmt.Sprintf("failed to create admin user %s: %v", email, createErr)
					log.Error(errMsg)
					setupErrors = append(setupErrors, errors.New(errMsg))
					continue
				}
				batch.Publish(ctx)
				continue
			}

			// If it's a different error (not "not found"), log and continue
			errMsg := fmt.Sprintf("failed to check existing admin user %s: %v", email, err)
			log.Error(errMsg)
			setupErrors = append(setupErrors, errors.New(errMsg))
			continue // Try next email
		}

		after, err := promoteToActiveAdmin(ctx, db, rec, existing.ID)
		switch {
		case err != nil:
			errMsg := fmt.Sprintf("failed to update admin user %s: %v", email, err)
			log.Error(errMsg)
			setupErrors = append(setupErrors, errors.New(errMsg))
		case after != nil:
			log.Info("updated existing user to active admin", "email", email, "user_id", after.ID)
		}
	}

	// After iterating, check if any admin users exist at all
	count, err := db.CountAdminUsers(ctx)
	switch {
	case err != nil:
		errMsg := fmt.Sprintf("failed to count admin users after initialization: %v", err)
		log.Error(errMsg)
		setupErrors = append(setupErrors, errors.New(errMsg))
	case count == 0:
		errMsg := "initialization finished, but no active admin users found in the database"
		log.Error(errMsg)
		setupErrors = append(setupErrors, errors.New(errMsg))
	default:
		log.Info("admin users initialized successfully", "count", count)
	}

	if len(setupErrors) > 0 {
		// Combine errors into a single error message
		var combinedError strings.Builder
		combinedError.WriteString("errors during admin user initialization:")
		for _, e := range setupErrors {
			combinedError.WriteString("\n - " + e.Error())
		}
		return errors.New(combinedError.String())
	}

	log.Info("admin user initialization complete")
	return nil
}

// promoteToActiveAdmin makes a user an active admin. It reads the user under
// the row lock of the write, records the change in the same transaction and
// returns the user after it, or nil when the user already is an active admin.
func promoteToActiveAdmin(ctx context.Context, db store.Store, rec *audit.Recorder, userID models.UserID) (after *models.User, err error) {
	var batch *audit.Batch
	err = db.WithTx(ctx, func(tx store.StoreOps) error {
		current, err := tx.GetUserForUpdate(ctx, userID)
		if err != nil {
			return err
		}
		if current.Role == models.UserRoleAdmin && current.Status == models.UserStatusActive {
			return nil
		}
		updated := *current
		updated.Role, updated.Status = models.UserRoleAdmin, models.UserStatusActive
		if err := tx.UpdateUser(ctx, &updated); err != nil {
			return err
		}
		after = &updated
		batch, err = recordAdminUser(ctx, rec, tx, audit.UserUpdate, current, after)
		return err
	})
	if err != nil {
		return nil, err
	}
	if batch != nil {
		batch.Publish(ctx)
	}
	return after, nil
}

// recordAdminUser stores the event of a change that auth.admin_emails made at
// startup through tx. The caller publishes the batch after the commit.
func recordAdminUser(ctx context.Context, rec *audit.Recorder, tx store.AuditStore, action audit.Action, before, after *models.User) (*audit.Batch, error) {
	var beforeFields *audit.Fields
	if before != nil {
		beforeFields = audit.UserFields(before)
	}
	batch := rec.Batch(tx)
	err := batch.Add(ctx, audit.Event{
		Action:  action,
		Outcome: models.AuditOutcomeSuccess,
		Actor: audit.Actor{
			Type:       models.AuditActorSystem,
			Label:      "auth.admin_emails",
			AuthMethod: models.AuditAuthStartup,
		},
		Target: audit.UserTarget(after),
		Before: beforeFields,
		After:  audit.UserFields(after),
	})
	return batch, err
}
