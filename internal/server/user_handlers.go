package server

import (
	"errors"
	"strconv"

	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/core"
	"github.com/mr-karan/logchef/internal/core/access"
	"github.com/mr-karan/logchef/internal/metrics"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"

	// "github.com/mr-karan/logchef/internal/identity" // Removed

	"github.com/gofiber/fiber/v3"
)

// --- Admin User Management Handlers ---

// handleListUsers lists all users in the system.
// URL: GET /api/v1/admin/users
// Requires: Admin privileges (requireAdmin middleware)
func (s *Server) handleListUsers(c fiber.Ctx) error {
	users, err := core.ListUsers(c.Context(), s.store)
	if err != nil {
		s.log.Error("failed to list users", "error", err)
		return SendError(c, fiber.StatusInternalServerError, "Error listing users")
	}
	return SendSuccess(c, fiber.StatusOK, users)
}

// handleGetUser gets a specific user by ID.
// URL: GET /api/v1/admin/users/:userID
// Requires: Admin privileges (requireAdmin middleware)
func (s *Server) handleGetUser(c fiber.Ctx) error {
	user, ok := s.loadHumanUser(c)
	if !ok {
		return nil
	}
	return SendSuccess(c, fiber.StatusOK, user)
}

// handleListAllTeamMemberships lists all team memberships across all teams for
// admin list views.
// URL: GET /api/v1/admin/team-memberships
// Requires: Admin privileges (requireAdmin middleware)
func (s *Server) handleListAllTeamMemberships(c fiber.Ctx) error {
	memberships, err := s.store.ListAllTeamMemberships(c.Context())
	if err != nil {
		s.log.Error("failed to list team memberships", "error", err)
		return SendError(c, fiber.StatusInternalServerError, "Error listing team memberships")
	}
	return SendSuccess(c, fiber.StatusOK, memberships)
}

// loadHumanUser parses :userID and returns the user only if it's a human account.
// Service principals are managed via /admin/service-accounts/* and must not leak
// through the human-user CRUD path.
// On failure it writes the error response and returns false; the caller must then return nil.
func (s *Server) loadHumanUser(c fiber.Ctx) (*models.User, bool) {
	userIDStr := c.Params("userID")
	if userIDStr == "" {
		s.sendLoadFailure(c, fiber.StatusBadRequest, "User ID is required", models.GeneralErrorType)
		return nil, false
	}
	userID, err := core.ParseUserID(userIDStr)
	if err != nil {
		s.sendLoadFailure(c, fiber.StatusBadRequest, "Invalid user ID format", models.GeneralErrorType)
		return nil, false
	}
	user, err := core.GetUser(c.Context(), s.store, userID)
	if err != nil {
		if errors.Is(err, core.ErrUserNotFound) {
			s.sendLoadFailure(c, fiber.StatusNotFound, "User not found", models.GeneralErrorType)
			return nil, false
		}
		s.log.Error("failed to get user", "error", err, "user_id", userID)
		s.sendLoadFailure(c, fiber.StatusInternalServerError, "Error getting user", models.GeneralErrorType)
		return nil, false
	}
	if user.AccountType == models.UserAccountTypeService {
		s.sendLoadFailure(c, fiber.StatusNotFound, "User not found", models.GeneralErrorType)
		return nil, false
	}
	return user, true
}

// Audit failure messages that predate the shared one.
const (
	msgUserAuditFailed = "Audit log unavailable: no user was created"
	// #nosec G101 -- an error message, not a credential
	msgTokenAuditFailed = "Audit log unavailable: no token was created"
)

// handleCreateUser creates a new user in the system.
// URL: POST /api/v1/admin/users
// Requires: an admin browser session (requireSession + requireAdmin + requireBrowserOrigin).
func (s *Server) handleCreateUser(c fiber.Ctx) error {
	var req struct {
		Email    string `json:"email"`
		FullName string `json:"full_name"`
		Role     string `json:"role"`
		Status   string `json:"status"`
		// Password is optional and accepted only with local auth enabled.
		Password string `json:"password"`
	}

	// JSON only: a form-encoded or multipart body could come from a
	// cross-site form riding the admin's cookie.
	if !requireJSON(c) {
		return nil
	}
	if err := c.Bind().JSON(&req); err != nil {
		return SendError(c, fiber.StatusBadRequest, "Invalid request body")
	}

	principal := principalFromLocals(c)
	if req.Password != "" {
		return s.createUserWithPassword(c, principal, req.Email, req.FullName, models.UserRole(req.Role), models.UserStatus(req.Status), req.Password)
	}
	var user *models.User
	err := s.auditedTx(c, fiber.StatusCreated, func(tx store.StoreOps) error {
		var err error
		if user, err = core.CreateUser(c.Context(), tx, s.log, principal, req.Email, req.FullName, models.UserRole(req.Role), models.UserStatus(req.Status)); err != nil {
			return err
		}
		auditSet(c, audit.UserTarget(user), nil, audit.UserFields(user))
		return nil
	})
	if err != nil {
		if audit.IsError(err) {
			return sendAuditFailure(c, msgUserAuditFailed)
		}
		return s.sendCreateUserError(c, principal, req.Email, err)
	}
	return SendSuccess(c, fiber.StatusCreated, user)
}

// createUserWithPassword creates a user with a local password. Every cheap
// check runs before bcrypt, and the user, the hash and the user.create event
// are written in one transaction.
func (s *Server) createUserWithPassword(c fiber.Ctx, principal access.Principal, email, fullName string, role models.UserRole, status models.UserStatus, password string) error {
	if !s.config.Auth.Local.Enabled {
		return SendErrorWithType(c, fiber.StatusBadRequest, msgLocalAuthDisabled+", so a password cannot be set", models.ValidationErrorType)
	}
	if err := core.AuthorizePasswordWrite(principal); err != nil {
		_, handled := s.sendPasswordWriteError(c, principal, err)
		return handled
	}
	checked, err := core.CheckNewUser(c.Context(), s.store, s.log, principal, email, fullName, role, status)
	if err != nil {
		return s.sendCreateUserError(c, principal, email, err)
	}
	if err := s.guardConfigLocalAdmin(checked); err != nil {
		_, handled := s.sendPasswordWriteError(c, principal, err)
		return handled
	}
	if !validateNewLocalPassword(c, password) {
		return nil
	}
	hash, ok := s.hashLocalPassword(c, password)
	if !ok {
		return nil
	}

	w := s.beginAuditedWrite(c, fiber.StatusCreated)
	user, err := core.CreateUserWithPassword(c.Context(), s.store, s.log, principal, email, fullName, role, status, hash, s.guardConfigLocalAdmin,
		passwordEvent(w, func(created *models.User) {
			auditSet(c, audit.UserTarget(created), nil, audit.UserFields(created))
			auditDetail(c, "local_login", true)
		}))
	if err := w.done(err); err != nil {
		if audit.IsError(err) {
			return sendAuditFailure(c, msgUserAuditFailed)
		}
		if ok, handled := s.sendPasswordWriteError(c, principal, err); ok {
			return handled
		}
		return s.sendCreateUserError(c, principal, email, err)
	}
	return SendSuccess(c, fiber.StatusCreated, user)
}

// sendCreateUserError answers a failed user create.
func (s *Server) sendCreateUserError(c fiber.Ctx, principal access.Principal, email string, err error) error {
	if errors.Is(err, core.ErrAdminGrantForbidden) {
		metrics.RecordAuthorizationFailure(c.Route().Path, principal.User, "admin_grant_scope")
		s.log.Warn("admin grant denied", "user_id", principal.User.ID, "target_email", email, "auth_method", c.Locals("auth_method"))
		return SendErrorWithType(c, fiber.StatusForbidden, err.Error(), models.AuthorizationErrorType)
	}
	if errors.Is(err, core.ErrUserAlreadyExists) {
		return SendError(c, fiber.StatusConflict, err.Error())
	}
	if valErr, ok := errors.AsType[*core.ValidationError](err); ok {
		return SendError(c, fiber.StatusBadRequest, valErr.Error())
	}
	s.log.Error("failed to create user", "error", err)
	return SendError(c, fiber.StatusInternalServerError, "Error creating user")
}

// handleUpdateUser updates an existing user.
// URL: PUT /api/v1/admin/users/:userID
// Requires: Admin privileges (requireAdmin middleware)
func (s *Server) handleUpdateUser(c fiber.Ctx) error {
	existing, ok := s.loadHumanUser(c)
	if !ok {
		return nil
	}
	userID := existing.ID

	var req struct {
		FullName *string `json:"full_name"`
		Role     *string `json:"role"`
		Status   *string `json:"status"`
	}

	if err := c.Bind().Body(&req); err != nil {
		return SendError(c, fiber.StatusBadRequest, "Invalid request body")
	}

	// Construct update DTO
	updateData := models.User{}
	if req.FullName != nil {
		updateData.FullName = *req.FullName
	}
	if req.Role != nil {
		updateData.Role = models.UserRole(*req.Role)
	}
	if req.Status != nil {
		updateData.Status = models.UserStatus(*req.Status)
	}

	principal := principalFromLocals(c)
	w := s.beginAuditedWrite(c, fiber.StatusOK)
	_, _, err := core.UpdateUser(c.Context(), s.store, s.log, principal, userID, updateData, func(tx store.StoreOps, before, after *models.User) error {
		auditSet(c, audit.UserTarget(after), audit.UserFields(before), audit.UserFields(after))
		return w.record(tx)
	})
	if err := w.done(err); err != nil {
		// Handle specific error types from core
		if errors.Is(err, core.ErrAdminGrantForbidden) {
			metrics.RecordAuthorizationFailure(c.Route().Path, principal.User, "admin_grant_scope")
			s.log.Warn("admin grant denied", "user_id", principal.User.ID, "target_user_id", userID, "auth_method", c.Locals("auth_method"))
			return SendErrorWithType(c, fiber.StatusForbidden, err.Error(), models.AuthorizationErrorType)
		}
		if errors.Is(err, core.ErrUserNotFound) {
			return SendError(c, fiber.StatusNotFound, "User not found")
		}
		if errors.Is(err, core.ErrUserAlreadyExists) {
			return SendError(c, fiber.StatusConflict, err.Error())
		}
		if errors.Is(err, core.ErrCannotDeleteLastAdmin) {
			return SendError(c, fiber.StatusBadRequest, err.Error())
		}
		if valErr, ok := errors.AsType[*core.ValidationError](err); ok {
			return SendError(c, fiber.StatusBadRequest, valErr.Error())
		}

		s.log.Error("failed to update user", "error", err, "user_id", userID)
		return SendError(c, fiber.StatusInternalServerError, "Error updating user")
	}

	updatedUser, err := core.GetUser(c.Context(), s.store, userID)
	if err != nil {
		s.log.Error("failed to get updated user", "error", err, "user_id", userID)
		return SendSuccess(c, fiber.StatusOK, fiber.Map{"message": "User updated successfully, but failed to fetch result"})
	}
	return SendSuccess(c, fiber.StatusOK, updatedUser)
}

// handleDeleteUser deletes a user.
// URL: DELETE /api/v1/admin/users/:userID
// Requires: Admin privileges (requireAdmin middleware)
func (s *Server) handleDeleteUser(c fiber.Ctx) error {
	existing, ok := s.loadHumanUser(c)
	if !ok {
		return nil
	}
	userID := existing.ID

	w := s.beginAuditedWrite(c, fiber.StatusOK)
	_, err := core.DeleteUser(c.Context(), s.store, s.log, userID, func(tx store.StoreOps, deleted *models.User) error {
		auditSet(c, audit.UserTarget(deleted), audit.UserFields(deleted), nil)
		return w.record(tx)
	})
	if err := w.done(err); err != nil {
		if errors.Is(err, core.ErrUserNotFound) {
			return SendError(c, fiber.StatusNotFound, "User not found")
		}
		// Handle the specific error for deleting the last admin
		if errors.Is(err, core.ErrCannotDeleteLastAdmin) {
			return SendError(c, fiber.StatusBadRequest, core.ErrCannotDeleteLastAdmin.Error())
		}
		s.log.Error("failed to delete user", "error", err, "user_id", userID)
		return SendError(c, fiber.StatusInternalServerError, "Error deleting user")
	}
	return SendSuccess(c, fiber.StatusOK, fiber.Map{"message": "User deleted successfully"})
}

// --- Current User Team Handlers ---

// handleListCurrentUserTeams lists teams that the authenticated user belongs to,
// including their role in each team and the team's member count.
// URL: GET /api/v1/me/teams
// Requires: User authentication (requireAuth middleware)
func (s *Server) handleListCurrentUserTeams(c fiber.Ctx) error {
	// User should be in context from auth middleware
	user := currentUser(c)
	if user == nil {
		s.log.Error("user not found in context despite requireAuth middleware")
		return SendError(c, fiber.StatusInternalServerError, "Error retrieving user context")
	}

	// Get teams user belongs to, now with role and member count included
	userTeamDetails, err := core.ListTeamsForUser(c.Context(), s.store, user.ID)
	if err != nil {
		s.log.Error("failed to list teams for user with details", "error", err, "user_id", user.ID)
		return SendError(c, fiber.StatusInternalServerError, "Error listing user teams")
	}

	if userTeamDetails == nil {
		// Return empty list if user has no teams, to be consistent.
		return SendSuccess(c, fiber.StatusOK, []*models.UserTeamDetails{})
	}

	return SendSuccess(c, fiber.StatusOK, userTeamDetails)
}

// --- Current User Query History Handlers ---

// handleListQueryHistory returns the authenticated user's recent query history,
// newest first. Supports ?limit= (default models.QueryHistoryDefaultLimit,
// capped at models.QueryHistoryMaxLimit).
// URL: GET /api/v1/me/query-history
// Requires: User authentication (requireAuth middleware)
func (s *Server) handleListQueryHistory(c fiber.Ctx) error {
	user := currentUser(c)
	if user == nil {
		s.log.Error("user not found in context despite requireAuth middleware")
		return SendError(c, fiber.StatusInternalServerError, "Error retrieving user context")
	}
	if s.config != nil && s.config.Demo.ReadOnly {
		return SendSuccess(c, fiber.StatusOK, []*models.QueryHistory{})
	}

	limit := models.QueryHistoryDefaultLimit
	if raw := c.Query("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			return SendErrorWithType(c, fiber.StatusBadRequest, "Invalid limit", models.ValidationErrorType)
		}
		limit = parsed
	}
	if limit > models.QueryHistoryMaxLimit {
		limit = models.QueryHistoryMaxLimit
	}

	history, err := s.store.ListQueryHistory(c.Context(), user.ID, limit)
	if err != nil {
		s.log.Error("failed to list query history", "error", err, "user_id", user.ID)
		return SendError(c, fiber.StatusInternalServerError, "Error listing query history")
	}

	return SendSuccess(c, fiber.StatusOK, history)
}

// --- API Token Management Handlers ---

// handleListAPITokens lists all API tokens for the authenticated user.
// URL: GET /api/v1/me/tokens
// Requires: User authentication (requireAuth middleware)
func (s *Server) handleListAPITokens(c fiber.Ctx) error {
	// User should be in context from auth middleware
	user := currentUser(c)
	if user == nil {
		s.log.Error("user not found in context despite requireAuth middleware")
		return SendError(c, fiber.StatusInternalServerError, "Error retrieving user context")
	}

	tokens, err := core.ListAPITokensForUser(c.Context(), s.store, user.ID)
	if err != nil {
		s.log.Error("failed to list API tokens for user", "error", err, "user_id", user.ID)
		return SendError(c, fiber.StatusInternalServerError, "Error listing API tokens")
	}

	return SendSuccess(c, fiber.StatusOK, tokens)
}

// handleCreateAPIToken creates a new API token for the authenticated user.
// URL: POST /api/v1/me/tokens
// Requires: User authentication (requireAuth middleware)
func (s *Server) handleCreateAPIToken(c fiber.Ctx) error {
	// User should be in context from auth middleware
	user := currentUser(c)
	if user == nil {
		s.log.Error("user not found in context despite requireAuth middleware")
		return SendError(c, fiber.StatusInternalServerError, "Error retrieving user context")
	}

	var req models.CreateAPITokenRequest

	if err := c.Bind().Body(&req); err != nil {
		return SendError(c, fiber.StatusBadRequest, "Invalid request body")
	}

	if err := authorizeAPITokenCreation(c, req); err != nil {
		if valErr, ok := errors.AsType[*core.ValidationError](err); ok {
			return SendError(c, fiber.StatusBadRequest, valErr.Error())
		}
		return SendError(c, fiber.StatusForbidden, err.Error())
	}

	response, err := s.createAPITokenWithEvent(c, user.ID, req)
	if err != nil {
		// Handle specific error types from core
		if valErr, ok := errors.AsType[*core.ValidationError](err); ok {
			return SendError(c, fiber.StatusBadRequest, valErr.Error())
		}
		if audit.IsError(err) {
			return sendAuditFailure(c, msgTokenAuditFailed)
		}

		s.log.Error("failed to create API token", "error", err, "user_id", user.ID)
		return SendError(c, fiber.StatusInternalServerError, "Error creating API token")
	}
	return SendSuccess(c, fiber.StatusCreated, response)
}

// createAPITokenWithEvent creates a token for ownerID and its api_token.create
// event in one transaction: no token exists without a stored event (RFC 0009,
// "When an audit write fails"). The handler stages any detail before the call.
func (s *Server) createAPITokenWithEvent(c fiber.Ctx, ownerID models.UserID, req models.CreateAPITokenRequest) (*models.CreateAPITokenResponse, error) {
	var response *models.CreateAPITokenResponse
	err := s.auditedTx(c, fiber.StatusCreated, func(tx store.StoreOps) error {
		var err error
		response, err = core.CreateAPIToken(c.Context(), tx, s.log, &s.config.Auth, ownerID, req.Name, req.ExpiresAt, req.Scopes)
		if err != nil {
			return err
		}
		auditSet(c, audit.APITokenTarget(response.APIToken), nil, audit.APITokenFields(response.APIToken))
		return nil
	})
	return response, err
}

func authorizeAPITokenCreation(c fiber.Ctx, _ models.CreateAPITokenRequest) error {
	if principalFromLocals(c).Method == access.AuthSession {
		return nil
	}
	return errors.New("creating API tokens requires a browser session")
}

// handleDeleteAPIToken deletes an API token owned by the authenticated user.
// URL: DELETE /api/v1/me/tokens/:tokenID
// Requires: User authentication (requireAuth middleware)
func (s *Server) handleDeleteAPIToken(c fiber.Ctx) error {
	// User should be in context from auth middleware
	user := currentUser(c)
	if user == nil {
		s.log.Error("user not found in context despite requireAuth middleware")
		return SendError(c, fiber.StatusInternalServerError, "Error retrieving user context")
	}

	tokenIDStr := c.Params("tokenID")
	if tokenIDStr == "" {
		return SendError(c, fiber.StatusBadRequest, "Token ID is required")
	}

	tokenID, err := strconv.Atoi(tokenIDStr)
	if err != nil {
		return SendError(c, fiber.StatusBadRequest, "Invalid token ID format")
	}

	err = s.auditedTx(c, fiber.StatusOK, func(tx store.StoreOps) error {
		deleted, err := core.DeleteAPIToken(c.Context(), tx, s.log, user.ID, tokenID)
		if err != nil {
			return err
		}
		auditSet(c, audit.APITokenTarget(deleted), audit.APITokenFields(deleted), nil)
		return nil
	})
	if err != nil {
		if errors.Is(err, core.ErrAPITokenNotFound) {
			return SendError(c, fiber.StatusNotFound, "API token not found")
		}

		s.log.Error("failed to delete API token", "error", err, "token_id", tokenID, "user_id", user.ID)
		return SendError(c, fiber.StatusInternalServerError, "Error deleting API token")
	}
	return SendSuccess(c, fiber.StatusOK, fiber.Map{"message": "API token deleted successfully"})
}

// --- Current User Preferences Handlers ---

// --- Admin Service Account Handlers ---

func (s *Server) handleListServiceAccounts(c fiber.Ctx) error {
	accounts, err := core.ListServiceAccounts(c.Context(), s.store)
	if err != nil {
		s.log.Error("failed to list service accounts", "error", err)
		return SendError(c, fiber.StatusInternalServerError, "Error listing service accounts")
	}
	return SendSuccess(c, fiber.StatusOK, accounts)
}

func (s *Server) handleCreateServiceAccount(c fiber.Ctx) error {
	var req struct {
		Name string `json:"name"`
	}
	if err := c.Bind().Body(&req); err != nil {
		return SendError(c, fiber.StatusBadRequest, "Invalid request body")
	}

	var account *models.User
	err := s.auditedTx(c, fiber.StatusCreated, func(tx store.StoreOps) error {
		var err error
		if account, err = core.CreateServiceAccount(c.Context(), tx, s.log, req.Name); err != nil {
			return err
		}
		auditSet(c, audit.UserTarget(account), nil, audit.UserFields(account))
		return nil
	})
	if err != nil {
		if valErr, ok := errors.AsType[*core.ValidationError](err); ok {
			return SendError(c, fiber.StatusBadRequest, valErr.Error())
		}
		s.log.Error("failed to create service account", "error", err)
		return SendError(c, fiber.StatusInternalServerError, "Error creating service account")
	}
	return SendSuccess(c, fiber.StatusCreated, account)
}

func (s *Server) handleDeleteServiceAccount(c fiber.Ctx) error {
	userID, err := core.ParseUserID(c.Params("userID"))
	if err != nil {
		return SendError(c, fiber.StatusBadRequest, "Invalid service account ID format")
	}
	w := s.beginAuditedWrite(c, fiber.StatusOK)
	_, err = core.DeleteServiceAccount(c.Context(), s.store, s.log, userID, func(tx store.StoreOps, deleted *models.User) error {
		auditSet(c, audit.UserTarget(deleted), audit.UserFields(deleted), nil)
		return w.record(tx)
	})
	if err := w.done(err); err != nil {
		if errors.Is(err, core.ErrUserNotFound) {
			return SendError(c, fiber.StatusNotFound, "Service account not found")
		}
		s.log.Error("failed to delete service account", "error", err, "user_id", userID)
		return SendError(c, fiber.StatusInternalServerError, "Error deleting service account")
	}
	return SendSuccess(c, fiber.StatusOK, fiber.Map{"message": "Service account deleted successfully"})
}

// loadServiceAccount writes the error response and returns false on failure; the caller must then return nil.
func (s *Server) loadServiceAccount(c fiber.Ctx) (*models.User, bool) {
	userID, err := core.ParseUserID(c.Params("userID"))
	if err != nil {
		s.sendLoadFailure(c, fiber.StatusBadRequest, "Invalid service account ID format", models.GeneralErrorType)
		return nil, false
	}
	account, err := core.GetUser(c.Context(), s.store, userID)
	if err != nil && !errors.Is(err, core.ErrUserNotFound) {
		s.log.Error("failed to get service account", "error", err, "user_id", userID)
		s.sendLoadFailure(c, fiber.StatusInternalServerError, "Error getting service account", models.GeneralErrorType)
		return nil, false
	}
	if err != nil || account.AccountType != models.UserAccountTypeService {
		s.sendLoadFailure(c, fiber.StatusNotFound, "Service account not found", models.GeneralErrorType)
		return nil, false
	}
	return account, true
}

func (s *Server) handleListServiceAccountTokens(c fiber.Ctx) error {
	account, ok := s.loadServiceAccount(c)
	if !ok {
		return nil
	}
	tokens, err := core.ListAPITokensForUser(c.Context(), s.store, account.ID)
	if err != nil {
		s.log.Error("failed to list service account tokens", "error", err, "user_id", account.ID)
		return SendError(c, fiber.StatusInternalServerError, "Error listing service account tokens")
	}
	return SendSuccess(c, fiber.StatusOK, tokens)
}

func (s *Server) handleCreateServiceAccountToken(c fiber.Ctx) error {
	account, ok := s.loadServiceAccount(c)
	if !ok {
		return nil
	}

	var req models.CreateAPITokenRequest
	if err := c.Bind().Body(&req); err != nil {
		return SendError(c, fiber.StatusBadRequest, "Invalid request body")
	}
	if len(req.Scopes) == 0 {
		req.Scopes = core.ReadOnlyTokenScopes()
	}
	if err := authorizeAPITokenCreation(c, req); err != nil {
		if valErr, ok := errors.AsType[*core.ValidationError](err); ok {
			return SendError(c, fiber.StatusBadRequest, valErr.Error())
		}
		return SendError(c, fiber.StatusForbidden, err.Error())
	}

	auditDetail(c, "owner_id", account.ID)
	response, err := s.createAPITokenWithEvent(c, account.ID, req)
	if err != nil {
		if valErr, ok := errors.AsType[*core.ValidationError](err); ok {
			return SendError(c, fiber.StatusBadRequest, valErr.Error())
		}
		if audit.IsError(err) {
			return sendAuditFailure(c, msgTokenAuditFailed)
		}
		s.log.Error("failed to create service account token", "error", err, "user_id", account.ID)
		return SendError(c, fiber.StatusInternalServerError, "Error creating service account token")
	}
	return SendSuccess(c, fiber.StatusCreated, response)
}

func (s *Server) handleListServiceAccountTeams(c fiber.Ctx) error {
	account, ok := s.loadServiceAccount(c)
	if !ok {
		return nil
	}
	teams, err := core.ListTeamsForUser(c.Context(), s.store, account.ID)
	if err != nil {
		s.log.Error("failed to list service account teams", "error", err, "user_id", account.ID)
		return SendError(c, fiber.StatusInternalServerError, "Error listing service account teams")
	}
	return SendSuccess(c, fiber.StatusOK, teams)
}

func (s *Server) handleAddServiceAccountToTeam(c fiber.Ctx) error {
	account, ok := s.loadServiceAccount(c)
	if !ok {
		return nil
	}
	var req struct {
		TeamID models.TeamID   `json:"team_id"`
		Role   models.TeamRole `json:"role"`
	}
	if err := c.Bind().Body(&req); err != nil {
		return SendError(c, fiber.StatusBadRequest, "Invalid request body")
	}
	if req.Role == "" {
		req.Role = models.TeamRoleMember
	}
	w := s.beginAuditedWrite(c, fiber.StatusCreated)
	_, _, err := core.AddTeamMember(c.Context(), s.store, s.log, req.TeamID, account.ID, req.Role, auditTeamMemberAdd(c, w))
	if err := w.done(err); err != nil {
		if valErr, ok := errors.AsType[*core.ValidationError](err); ok {
			return SendError(c, fiber.StatusBadRequest, valErr.Error())
		}
		if errors.Is(err, core.ErrTeamNotFound) {
			return SendError(c, fiber.StatusNotFound, "Team not found")
		}
		s.log.Error("failed to add service account to team", "error", err, "user_id", account.ID, "team_id", req.TeamID)
		return SendError(c, fiber.StatusInternalServerError, "Error adding service account to team")
	}
	return SendSuccess(c, fiber.StatusCreated, fiber.Map{"message": "Service account added to team"})
}

func (s *Server) handleRemoveServiceAccountFromTeam(c fiber.Ctx) error {
	account, ok := s.loadServiceAccount(c)
	if !ok {
		return nil
	}
	teamID, err := core.ParseTeamID(c.Params("teamID"))
	if err != nil {
		return SendError(c, fiber.StatusBadRequest, "Invalid team ID format")
	}
	w := s.beginAuditedWrite(c, fiber.StatusOK)
	_, err = core.RemoveTeamMember(c.Context(), s.store, s.log, teamID, account.ID, auditTeamMemberRemove(c, w, teamID, account.ID))
	if err := w.done(err); err != nil {
		return SendError(c, fiber.StatusInternalServerError, "Error removing service account from team")
	}
	return SendSuccess(c, fiber.StatusOK, fiber.Map{"message": "Service account removed from team"})
}

func (s *Server) handleDeleteServiceAccountToken(c fiber.Ctx) error {
	account, ok := s.loadServiceAccount(c)
	if !ok {
		return nil
	}
	tokenID, err := strconv.Atoi(c.Params("tokenID"))
	if err != nil {
		return SendError(c, fiber.StatusBadRequest, "Invalid token ID format")
	}
	err = s.auditedTx(c, fiber.StatusOK, func(tx store.StoreOps) error {
		deleted, err := core.DeleteAPIToken(c.Context(), tx, s.log, account.ID, tokenID)
		if err != nil {
			return err
		}
		auditSet(c, audit.APITokenTarget(deleted), audit.APITokenFields(deleted), nil)
		return nil
	})
	if err != nil {
		if errors.Is(err, core.ErrAPITokenNotFound) {
			return SendError(c, fiber.StatusNotFound, "API token not found")
		}
		s.log.Error("failed to delete service account token", "error", err, "token_id", tokenID, "user_id", account.ID)
		return SendError(c, fiber.StatusInternalServerError, "Error deleting service account token")
	}
	return SendSuccess(c, fiber.StatusOK, fiber.Map{"message": "API token deleted successfully"})
}

// UserPreferencesResponse represents user preferences in API responses.
type UserPreferencesResponse struct {
	Preferences models.UserPreferences `json:"preferences"`
	IsDefault   bool                   `json:"is_default"`
}

// handleGetUserPreferences retrieves preferences for the authenticated user.
// URL: GET /api/v1/me/preferences
// Requires: User authentication (requireAuth middleware)
func (s *Server) handleGetUserPreferences(c fiber.Ctx) error {
	user := currentUser(c)
	if user == nil {
		s.log.Error("user not found in context despite requireAuth middleware")
		return SendError(c, fiber.StatusInternalServerError, "Error retrieving user context")
	}

	preferences, isDefault, err := core.GetUserPreferences(c.Context(), s.store, user.ID)
	if err != nil {
		s.log.Error("failed to get user preferences", "error", err, "user_id", user.ID)
		return SendError(c, fiber.StatusInternalServerError, "Error retrieving user preferences")
	}

	return SendSuccess(c, fiber.StatusOK, UserPreferencesResponse{
		Preferences: preferences,
		IsDefault:   isDefault,
	})
}

// handleUpdateUserPreferences updates preferences for the authenticated user.
// URL: PUT /api/v1/me/preferences
// Requires: User authentication (requireAuth middleware)
func (s *Server) handleUpdateUserPreferences(c fiber.Ctx) error {
	user := currentUser(c)
	if user == nil {
		s.log.Error("user not found in context despite requireAuth middleware")
		return SendError(c, fiber.StatusInternalServerError, "Error retrieving user context")
	}

	var req models.UpdateUserPreferencesRequest
	if err := c.Bind().Body(&req); err != nil {
		return SendError(c, fiber.StatusBadRequest, "Invalid request body")
	}

	preferences, err := core.UpdateUserPreferences(c.Context(), s.store, user.ID, req)
	if err != nil {
		if valErr, ok := errors.AsType[*core.ValidationError](err); ok {
			return SendError(c, fiber.StatusBadRequest, valErr.Error())
		}

		s.log.Error("failed to update user preferences", "error", err, "user_id", user.ID)
		return SendError(c, fiber.StatusInternalServerError, "Error updating user preferences")
	}

	return SendSuccess(c, fiber.StatusOK, UserPreferencesResponse{
		Preferences: preferences,
		IsDefault:   false,
	})
}
