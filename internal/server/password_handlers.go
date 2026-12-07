package server

import (
	"context"
	"errors"
	"strings"

	"github.com/gofiber/fiber/v3"

	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/auth"
	"github.com/mr-karan/logchef/internal/core"
	"github.com/mr-karan/logchef/internal/core/access"
	"github.com/mr-karan/logchef/internal/metrics"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

// Local-auth password management. Every route here 404s when auth.local is
// disabled, as the local login route does.

const (
	msgLocalAuthDisabled  = "Local authentication is not enabled"
	msgConfigManagedLocal = "This account's password comes from auth.local.admin_password in the server config and is reset on every restart. Change it there."
	msgNoLocalPassword    = "This account has no password. It signs in with single sign-on."
	msgWrongPassword      = "Current password is incorrect"
	msgPasswordUnchanged  = "New password must be different from the current password"
	msgPasswordNeedsLogin = "Changing your password requires a browser session"
	// #nosec G101 -- an error message, not a credential
	msgPasswordAuditFailed = "Audit log unavailable: the password was not changed"
)

// errConfigManagedLocal refuses a password write for the account whose
// password startup takes from auth.local.admin_password.
var errConfigManagedLocal = errors.New("password managed by auth.local.admin_password")

// isConfigLocalAdmin reports whether user is the auth.local.admin_email
// account, whose password startup overwrites from config.
func (s *Server) isConfigLocalAdmin(user *models.User) bool {
	local := s.config.Auth.Local
	return local.Enabled && local.AdminEmail != "" && models.NormalizeEmail(local.AdminEmail) == models.NormalizeEmail(user.Email)
}

// guardConfigLocalAdmin is the core.PasswordGuard for every password write.
func (s *Server) guardConfigLocalAdmin(user *models.User) error {
	if s.isConfigLocalAdmin(user) {
		return errConfigManagedLocal
	}
	return nil
}

// requireJSON refuses a body that is not application/json. A cross-site HTML
// form can send form-encoded or multipart bodies with the user's cookie, but
// a cross-origin JSON request needs a CORS preflight, which this server never
// grants. On failure it writes the response and returns false.
func requireJSON(c fiber.Ctx) bool {
	mediaType, _, _ := strings.Cut(c.Get(fiber.HeaderContentType), ";")
	if strings.EqualFold(strings.TrimSpace(mediaType), fiber.MIMEApplicationJSON) {
		return true
	}
	_ = SendErrorWithType(c, fiber.StatusUnsupportedMediaType, "Content-Type must be application/json", models.ValidationErrorType)
	return false
}

// requireSessionOrigin is the Origin check for session callers of the
// password routes. The server knows its browser origin only when it runs
// Logchef OAuth (server.browser_url or server.public_url), so without OAuth
// the JSON-only body is the CSRF control. Token callers carry no cookie and
// pass.
func (s *Server) requireSessionOrigin(c fiber.Ctx) error {
	if s.oauth == nil || c.Locals("auth_method") != "session" {
		return c.Next()
	}
	if c.Get(fiber.HeaderOrigin) != s.oauth.BrowserOrigin() {
		return SendErrorWithType(c, fiber.StatusForbidden, "Request origin is not allowed", models.AuthorizationErrorType)
	}
	return c.Next()
}

// validateNewLocalPassword checks a password set through the API. On failure
// it writes the response and returns false.
func validateNewLocalPassword(c fiber.Ctx, password string) bool {
	if err := auth.ValidateLocalPassword(password); err != nil {
		_ = SendErrorWithType(c, fiber.StatusBadRequest, err.Error(), models.ValidationErrorType)
		return false
	}
	return true
}

// hashLocalPassword hashes a validated password. On failure it writes the
// response and returns false.
func (s *Server) hashLocalPassword(c fiber.Ctx, password string) (string, bool) {
	hash, err := auth.HashLocalPassword(password)
	if err != nil {
		s.log.Error("failed to hash local password", "error", err)
		_ = SendError(c, fiber.StatusInternalServerError, "Error setting password")
		return "", false
	}
	return hash, true
}

// passwordEventRecorder stages the route's event through the transaction of
// the write. stage sets its target and detail from the locked row. After the
// commit the caller calls publish.
type passwordEventRecorder struct {
	s        *Server
	c        fiber.Ctx
	status   int
	batch    *audit.Batch
	auditErr error
}

func (r *passwordEventRecorder) record(stage func(before *models.User)) core.PasswordRecorder {
	return func(tx store.StoreOps, before *models.User) error {
		stage(before)
		r.batch = r.s.audit.Batch(tx)
		r.auditErr = r.s.addRouteEvent(r.c.Context(), r.c, r.batch, r.status)
		return r.auditErr
	}
}

// publish writes the log lines after a commit and tells the middleware the
// event is stored.
func (r *passwordEventRecorder) publish(ctx context.Context) {
	r.batch.Publish(ctx)
	markAuditRecorded(r.c)
}

// failed reports whether err came from the audit insert, after clearing the
// staged target, fields and detail of the rolled-back write.
func (r *passwordEventRecorder) failed(err error) bool {
	clearAuditStage(r.c)
	if r.auditErr != nil && errors.Is(err, r.auditErr) {
		r.s.log.Error("password not changed: audit event not stored", "error", r.auditErr)
		return true
	}
	return false
}

// sendPasswordWriteError answers the errors that the core password writes
// share. ok is false for an error it does not know.
func (s *Server) sendPasswordWriteError(c fiber.Ctx, principal access.Principal, err error) (ok bool, handled error) {
	switch {
	case errors.Is(err, core.ErrPasswordWriteForbidden), errors.Is(err, core.ErrAdminGrantForbidden):
		metrics.RecordAuthorizationFailure(c.Route().Path, principal.User, "password_write_scope")
		return true, SendErrorWithType(c, fiber.StatusForbidden, err.Error(), models.AuthorizationErrorType)
	case errors.Is(err, errConfigManagedLocal):
		return true, SendErrorWithType(c, fiber.StatusBadRequest, msgConfigManagedLocal, models.ValidationErrorType)
	case errors.Is(err, core.ErrOwnPasswordViaSettings):
		return true, SendErrorWithType(c, fiber.StatusBadRequest, "Change your own password from Settings, which asks for your current password", models.ValidationErrorType)
	case errors.Is(err, core.ErrUserNotFound):
		return true, SendError(c, fiber.StatusNotFound, "User not found")
	case models.IsDatabaseBusy(err):
		return true, sendDatabaseBusy(c)
	}
	return false, nil
}

// sendDatabaseBusy answers a write that the database could not lock in time.
// Nothing was written, so the caller retries the whole request.
func sendDatabaseBusy(c fiber.Ctx) error {
	c.Set(fiber.HeaderRetryAfter, "1")
	return SendErrorWithType(c, fiber.StatusServiceUnavailable, "The database is busy, retry the request", models.DatabaseErrorType)
}

// handleSetUserPassword sets or resets a user's local-auth password and ends
// all of that user's sessions.
// URL: POST /api/v1/admin/users/:userID/password
// Requires: an admin browser session, or an admin API token with '*' scope
func (s *Server) handleSetUserPassword(c fiber.Ctx) error {
	if !s.config.Auth.Local.Enabled {
		return SendErrorWithType(c, fiber.StatusNotFound, msgLocalAuthDisabled, models.NotFoundErrorType)
	}
	if !requireJSON(c) {
		return nil
	}
	target, ok := s.loadHumanUser(c)
	if !ok {
		return nil
	}
	var req struct {
		Password string `json:"password"`
	}
	if err := c.Bind().JSON(&req); err != nil {
		return SendError(c, fiber.StatusBadRequest, "Invalid request body")
	}

	// Cheap refusals before bcrypt; the transaction checks them again on
	// the locked row.
	principal := principalFromLocals(c)
	if err := core.AuthorizePasswordWrite(principal); err != nil {
		_, handled := s.sendPasswordWriteError(c, principal, err)
		return handled
	}
	if principal.User != nil && principal.User.ID == target.ID {
		_, handled := s.sendPasswordWriteError(c, principal, core.ErrOwnPasswordViaSettings)
		return handled
	}
	if s.isConfigLocalAdmin(target) {
		_, handled := s.sendPasswordWriteError(c, principal, errConfigManagedLocal)
		return handled
	}
	if !validateNewLocalPassword(c, req.Password) {
		return nil
	}
	hash, ok := s.hashLocalPassword(c, req.Password)
	if !ok {
		return nil
	}

	rec := &passwordEventRecorder{s: s, c: c, status: fiber.StatusOK}
	_, err := core.SetUserPassword(c.Context(), s.store, principal, target.ID, hash, s.guardConfigLocalAdmin,
		rec.record(func(before *models.User) {
			auditTarget(c, audit.UserTarget(before))
			auditDetail(c, "initial", before.PasswordHash == "")
			auditDetail(c, "sessions_revoked", "all")
		}))
	if err != nil {
		if rec.failed(err) {
			return SendError(c, fiber.StatusServiceUnavailable, msgPasswordAuditFailed)
		}
		if ok, handled := s.sendPasswordWriteError(c, principal, err); ok {
			return handled
		}
		s.log.Error("failed to set user password", "error", err, "user_id", target.ID)
		return SendError(c, fiber.StatusInternalServerError, "Error setting password")
	}
	rec.publish(c.Context())
	s.log.Info("user password set by admin", "user_id", target.ID, "actor_id", principal.User.ID)
	return SendSuccess(c, fiber.StatusOK, fiber.Map{"message": "Password set. The user's sessions have ended."})
}

// handleChangeOwnPassword changes the caller's local-auth password after
// checking the current one. It ends the caller's other sessions and keeps
// the one that made the request.
// URL: PUT /api/v1/me/password
// Requires: a browser session
func (s *Server) handleChangeOwnPassword(c fiber.Ctx) error {
	if !s.config.Auth.Local.Enabled {
		return SendErrorWithType(c, fiber.StatusNotFound, msgLocalAuthDisabled, models.NotFoundErrorType)
	}
	principal := principalFromLocals(c)
	session, _ := c.Locals("session").(*models.Session)
	if principal.Method != access.AuthSession || session == nil {
		return SendErrorWithType(c, fiber.StatusForbidden, msgPasswordNeedsLogin, models.AuthorizationErrorType)
	}
	if !requireJSON(c) {
		return nil
	}
	user := principal.User

	var req struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := c.Bind().JSON(&req); err != nil || req.CurrentPassword == "" || req.NewPassword == "" {
		return SendErrorWithType(c, fiber.StatusBadRequest, "current_password and new_password are required", models.ValidationErrorType)
	}
	if s.isConfigLocalAdmin(user) {
		return SendErrorWithType(c, fiber.StatusBadRequest, msgConfigManagedLocal, models.ValidationErrorType)
	}
	if user.PasswordHash == "" {
		return SendErrorWithType(c, fiber.StatusBadRequest, msgNoLocalPassword, models.ValidationErrorType)
	}
	if !s.passwordChangeLimiter.Allow(c.IP(), user.Email) {
		return SendErrorWithType(c, fiber.StatusTooManyRequests, "Too many attempts, try again shortly", models.ValidationErrorType)
	}
	// No stored password is longer than bcrypt's limit, so a longer current
	// password is wrong; refusing it here keeps bcrypt and the equality check
	// below from disagreeing about bytes past the limit.
	verifiedHash := user.PasswordHash
	if len(req.CurrentPassword) > auth.MaxLocalPasswordBytes || !auth.VerifyLocalPassword(verifiedHash, req.CurrentPassword) {
		return SendErrorWithType(c, fiber.StatusBadRequest, msgWrongPassword, models.ValidationErrorType)
	}
	if req.NewPassword == req.CurrentPassword {
		return SendErrorWithType(c, fiber.StatusBadRequest, msgPasswordUnchanged, models.ValidationErrorType)
	}
	if !validateNewLocalPassword(c, req.NewPassword) {
		return nil
	}
	hash, ok := s.hashLocalPassword(c, req.NewPassword)
	if !ok {
		return nil
	}

	rec := &passwordEventRecorder{s: s, c: c, status: fiber.StatusOK}
	err := core.ChangeOwnPassword(c.Context(), s.store, user.ID, session.ID, verifiedHash, hash, s.guardConfigLocalAdmin,
		rec.record(func(before *models.User) {
			auditTarget(c, audit.UserTarget(before))
			auditDetail(c, "sessions_revoked", "others")
		}))
	if err != nil {
		return s.sendChangePasswordError(c, rec, user.ID, err)
	}
	rec.publish(c.Context())
	s.log.Info("user changed own password", "user_id", user.ID)
	return SendSuccess(c, fiber.StatusOK, fiber.Map{"message": "Password changed. Your other sessions have ended."})
}

// sendChangePasswordError answers a self-service change whose transaction
// failed.
func (s *Server) sendChangePasswordError(c fiber.Ctx, rec *passwordEventRecorder, userID models.UserID, err error) error {
	switch {
	case rec.failed(err):
		return SendError(c, fiber.StatusServiceUnavailable, msgPasswordAuditFailed)
	case errors.Is(err, core.ErrPasswordChangedConcurrently):
		return SendErrorWithType(c, fiber.StatusConflict, err.Error(), models.ConflictErrorType)
	case errors.Is(err, core.ErrSessionNotFound), errors.Is(err, core.ErrUserNotFound):
		return SendErrorWithType(c, fiber.StatusUnauthorized, "Your session ended. Sign in again.", models.AuthenticationErrorType)
	case errors.Is(err, errConfigManagedLocal):
		return SendErrorWithType(c, fiber.StatusBadRequest, msgConfigManagedLocal, models.ValidationErrorType)
	case models.IsDatabaseBusy(err):
		return sendDatabaseBusy(c)
	}
	s.log.Error("failed to change own password", "error", err, "user_id", userID)
	return SendError(c, fiber.StatusInternalServerError, "Error changing password")
}

// localPasswordStatus is the /me summary of the caller's local password, or
// nil when local auth is disabled.
func (s *Server) localPasswordStatus(user *models.User) fiber.Map {
	if !s.config.Auth.Local.Enabled {
		return nil
	}
	return fiber.Map{
		"set":               user.PasswordHash != "",
		"managed_by_config": s.isConfigLocalAdmin(user),
	}
}
