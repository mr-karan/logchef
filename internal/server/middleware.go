package server

import (
	"github.com/mr-karan/logchef/internal/core"
	"github.com/mr-karan/logchef/internal/core/access"
	"github.com/mr-karan/logchef/internal/metrics"
	"github.com/mr-karan/logchef/internal/oauth"
	"github.com/mr-karan/logchef/pkg/models"

	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/gofiber/fiber/v3"
)

// currentUser returns the user that requireAuth or requireSession stored on
// the request, or nil when the route has neither.
func currentUser(c fiber.Ctx) *models.User {
	user, _ := c.Locals("user").(*models.User)
	return user
}

// sendMissingUser answers a handler that found no user on the request.
func sendMissingUser(c fiber.Ctx) error {
	return SendErrorWithType(c, fiber.StatusUnauthorized, "User context not found", models.AuthenticationErrorType)
}

// getUserIDFromContext extracts the user ID from the context
func getUserIDFromContext(c fiber.Ctx) models.UserID {
	user := currentUser(c)
	if user == nil {
		return 0
	}
	return user.ID
}

// hasGlobalAdminBypass reports whether the caller may skip a team or
// ownership check as a global admin. Sessions and API tokens of admin users
// may; OAuth access tokens never may, so delegated access stays limited to
// the user's own memberships and objects.
func hasGlobalAdminBypass(c fiber.Ctx) bool {
	return principalFromLocals(c).RequireGlobalAdmin() == nil
}

// requireAuth is middleware that ensures the request includes valid authentication.
// It supports API tokens and, when OAuth is enabled, OAuth access tokens
// (Authorization: Bearer <token>), and session-based authentication (session
// cookie). A bearer value with the API token prefix always takes the API token
// path. It validates the authentication, retrieves the associated user, and
// stores the user information in the request context (c.Locals) for
// subsequent handlers.
func (s *Server) requireAuth(c fiber.Ctx) error {
	authHeader := c.Get("Authorization")
	if authHeader != "" && strings.HasPrefix(authHeader, "Bearer ") {
		bearer := strings.TrimPrefix(authHeader, "Bearer ")
		if (s.oauth != nil || s.authenticateOAuth != nil) && bearer != "" && !strings.HasPrefix(bearer, core.TokenPrefix) {
			return s.authenticateWithOAuth(c, bearer)
		}
		return s.authenticateWithToken(c, authHeader)
	}

	// Fall back to session-based authentication
	return s.authenticateWithSession(c)
}

// authenticateWithToken handles API token authentication
func (s *Server) authenticateWithToken(c fiber.Ctx, authHeader string) error {
	// Extract token from "Bearer <token>"
	token := strings.TrimPrefix(authHeader, "Bearer ")
	if token == authHeader || token == "" {
		metrics.RecordAuthAttempt("token", false, nil)
		return SendErrorWithType(c, fiber.StatusUnauthorized, "Invalid Authorization header format", models.AuthenticationErrorType)
	}

	// Authenticate token and get associated user
	user, apiToken, err := core.AuthenticateAPIToken(c.Context(), s.store, s.log, &s.config.Auth, token)
	if err != nil {
		metrics.RecordAuthAttempt("token", false, nil)

		// Handle specific token errors
		if errors.Is(err, core.ErrInvalidToken) || errors.Is(err, core.ErrTokenExpired) {
			return SendErrorWithType(c, fiber.StatusUnauthorized, "Invalid or expired token", models.AuthenticationErrorType)
		}

		s.log.Error("error authenticating API token", "error", err)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Error validating token", models.GeneralErrorType)
	}

	s.recordTokenLastUsed(apiToken.ID)

	// Record successful token authentication with user context
	metrics.RecordAuthAttempt("token", true, user)

	// Store user and token info in request context
	c.Locals("user", user)
	c.Locals("api_token", apiToken)
	c.Locals("auth_method", "token")

	return c.Next()
}

func (s *Server) authenticateOAuthToken(ctx context.Context, bearer string) (*oauth.AccessToken, error) {
	if s.authenticateOAuth != nil {
		return s.authenticateOAuth(ctx, bearer)
	}
	return s.oauth.AuthenticateAccessToken(ctx, bearer, oauth.ResourceAPI)
}

// authenticateWithOAuth accepts only access tokens issued for the API
// resource. A token issued for /mcp, an ID token or a refresh token is
// rejected with invalid_token.
func (s *Server) authenticateWithOAuth(c fiber.Ctx, bearer string) error {
	token, err := s.authenticateOAuthToken(c.Context(), bearer)
	if err != nil {
		metrics.RecordAuthAttempt("oauth", false, nil)
		if errors.Is(err, oauth.ErrInvalidAccessToken) {
			c.Set(fiber.HeaderWWWAuthenticate, `Bearer error="invalid_token"`)
			return SendErrorWithType(c, fiber.StatusUnauthorized, "Invalid or expired token", models.AuthenticationErrorType)
		}
		s.log.Error("error authenticating OAuth access token", "error", err)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Error validating token", models.GeneralErrorType)
	}
	metrics.RecordAuthAttempt("oauth", true, token.Principal.User)
	c.Locals("user", token.Principal.User)
	c.Locals("oauth_token", token)
	c.Locals("auth_method", "oauth")
	return c.Next()
}

// requireSession allows only browser-session authentication. Any
// Authorization header is refused, even an empty one, so neither an API token nor an OAuth
// access token can read or change OAuth consent.
func (s *Server) requireSession(c fiber.Ctx) error {
	if _, present := c.GetReqHeaders()[fiber.HeaderAuthorization]; present {
		return SendErrorWithType(c, fiber.StatusUnauthorized, "This endpoint requires a browser session", models.AuthenticationErrorType)
	}
	return s.authenticateWithSession(c)
}

// requireSameOrigin is the CSRF control for session-only routes that change
// state: the browser Origin must equal the origin of server.browser_url
// (server.public_url when unset), and a POST body must be JSON.
func (s *Server) requireSameOrigin(c fiber.Ctx) error {
	if c.Get(fiber.HeaderOrigin) != s.oauth.BrowserOrigin() {
		return SendErrorWithType(c, fiber.StatusForbidden, "Request origin is not allowed", models.AuthorizationErrorType)
	}
	if c.Method() == fiber.MethodPost {
		mediaType, _, _ := strings.Cut(c.Get(fiber.HeaderContentType), ";")
		if !strings.EqualFold(strings.TrimSpace(mediaType), fiber.MIMEApplicationJSON) {
			return SendErrorWithType(c, fiber.StatusUnsupportedMediaType, "Content-Type must be application/json", models.ValidationErrorType)
		}
	}
	return c.Next()
}

// authenticateWithSession handles session-based authentication (existing logic)
func (s *Server) authenticateWithSession(c fiber.Ctx) error {
	// Retrieve session ID from cookie.
	sessionIDStr := c.Cookies(sessionCookieName)
	if sessionIDStr == "" {
		metrics.RecordSessionOperation("validate", false, nil)
		return SendErrorWithType(c, fiber.StatusUnauthorized, "Authentication required", models.AuthenticationErrorType)
	}
	sessionID := models.SessionID(sessionIDStr)

	// Validate the session exists and is not expired.
	session, err := core.ValidateSession(c.Context(), s.store, s.log, sessionID)
	if err != nil {
		metrics.RecordSessionOperation("validate", false, nil)

		// Handle specific session errors by returning 401 (not authenticated).
		if errors.Is(err, core.ErrSessionNotFound) || errors.Is(err, core.ErrSessionExpired) {
			return SendErrorWithType(c, fiber.StatusUnauthorized, err.Error(), models.AuthenticationErrorType)
		}
		// Log unexpected errors during validation.
		s.log.Error("error validating session via core function", "error", err, "session_id", sessionID)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Error validating session", models.GeneralErrorType)
	}

	// Retrieve associated user information.
	user, err := core.GetUser(c.Context(), s.store, session.UserID)
	if err != nil {
		// If user not found for a valid session, treat as an auth issue.
		if errors.Is(err, core.ErrUserNotFound) {
			return SendErrorWithType(c, fiber.StatusUnauthorized, "User associated with session not found", models.AuthenticationErrorType)
		}
		s.log.Error("error getting user for session via core function", "error", err, "user_id", session.UserID)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Error retrieving user data", models.GeneralErrorType)
	}

	// Re-validate the account's right to authenticate on every request, mirroring
	// the API-token path (core.AuthenticateAPIToken). A session cookie must never
	// outlive the account: deactivating a user (or a service account, which must
	// not hold a browser session) is rejected immediately here rather than
	// remaining valid until the session's natural expiry.
	if user.Status != models.UserStatusActive || user.AccountType == models.UserAccountTypeService {
		metrics.RecordSessionOperation("validate", false, nil)
		s.log.Warn("session rejected for inactive or non-interactive account", "user_id", user.ID, "status", user.Status, "account_type", user.AccountType)
		return SendErrorWithType(c, fiber.StatusUnauthorized, "User account is inactive", models.AuthenticationErrorType)
	}

	// Record successful session validation with user context
	metrics.RecordSessionOperation("validate", true, user)

	// Store user and session in request context for downstream handlers.
	c.Locals("user", user)
	c.Locals("session", session)
	c.Locals("auth_method", "session")

	return c.Next()
}

// requireAdmin is middleware that ensures the authenticated user has the global 'admin' role.
// It assumes requireAuth has already run and placed the user in the context.
// OAuth access tokens never pass, whatever the user's role: an OAuth client
// holds read scopes only and must not reach administrative routes.
func (s *Server) requireAdmin(c fiber.Ctx) error {
	user := currentUser(c)
	if user == nil {
		s.log.Error("user not found in context for admin check")
		return SendErrorWithType(c, fiber.StatusUnauthorized, "Authentication context missing", models.AuthenticationErrorType)
	}

	if c.Locals("auth_method") == "oauth" {
		metrics.RecordAuthorizationFailure(c.Route().Path, user, "oauth_admin_route")
		return SendErrorWithType(c, fiber.StatusForbidden, "Admin routes are not available to OAuth clients", models.AuthorizationErrorType)
	}

	if user.Role != models.UserRoleAdmin {

		// Record authorization failure
		metrics.RecordAuthorizationFailure(c.Route().Path, user, "insufficient_role")

		return SendErrorWithType(c, fiber.StatusForbidden, "Admin access required", models.AuthorizationErrorType)
	}

	return c.Next()
}

// principalFromLocals builds the access principal from what requireAuth stored.
// A request without a known auth method gets the zero Principal, which every
// scope check denies.
func principalFromLocals(c fiber.Ctx) access.Principal {
	user := currentUser(c)
	switch c.Locals("auth_method") {
	case "session":
		return access.SessionPrincipal(user)
	case "token":
		apiToken, _ := c.Locals("api_token").(*models.APIToken)
		return access.APITokenPrincipal(user, apiToken)
	case "oauth":
		if token, ok := c.Locals("oauth_token").(*oauth.AccessToken); ok && token != nil {
			return token.Principal
		}
	}
	return access.Principal{User: user}
}

func (s *Server) requireTokenScope(scope models.TokenScope) fiber.Handler {
	return func(c fiber.Ctx) error {
		p := principalFromLocals(c)
		if err := p.Require(scope); err != nil {
			return sendInsufficientScope(c, p.User, err)
		}
		return c.Next()
	}
}

// sendInsufficientScope answers 403 for a credential that lacks a scope. err
// names the scope when it is an *access.InsufficientScopeError. An OAuth
// grant keeps the scopes it was approved with, so a sign-in made before a
// scope existed must sign in again; the message and the RFC 6750 challenge
// say which scope to request.
func sendInsufficientScope(c fiber.Ctx, user *models.User, err error) error {
	metrics.RecordAuthorizationFailure(c.Route().Path, user, "insufficient_token_scope")
	var scope models.TokenScope
	if scopeErr, ok := errors.AsType[*access.InsufficientScopeError](err); ok {
		scope = scopeErr.Scope
	}
	viaOAuth := c.Locals("auth_method") == "oauth"
	if viaOAuth {
		challenge := `Bearer error="insufficient_scope"`
		if scope != "" {
			challenge += fmt.Sprintf(`, scope=%q`, string(scope))
		}
		c.Set(fiber.HeaderWWWAuthenticate, challenge)
	}
	return SendErrorWithType(c, fiber.StatusForbidden, insufficientScopeMessage(viaOAuth, scope), models.AuthorizationErrorType)
}

func insufficientScopeMessage(viaOAuth bool, scope models.TokenScope) string {
	switch {
	case viaOAuth && scope != "" && !slices.Contains(oauth.ReadScopes, scope):
		return "A Logchef OAuth sign-in cannot hold the " + string(scope) + " scope. Use an API token that has it."
	case viaOAuth && scope != "":
		return "This sign-in does not grant the " + string(scope) + " scope. Sign in again to grant it."
	case viaOAuth:
		return "This sign-in lacks a scope this request needs. Sign in again to grant it."
	case scope != "":
		return "API token does not have the required scope " + string(scope)
	default:
		return "API token does not have the required scope"
	}
}

// requireSourceNotManaged rejects mutations on config-managed sources.
func (s *Server) requireSourceNotManaged(c fiber.Ctx) error {
	sourceIDStr := c.Params("sourceID")
	if sourceIDStr == "" {
		return c.Next()
	}
	sourceID, err := core.ParseSourceID(sourceIDStr)
	if err != nil {
		return c.Next() // let handler deal with bad ID
	}
	managed, err := s.store.IsSourceManaged(c.Context(), sourceID)
	if models.IsNotFound(err) {
		return c.Next()
	}
	if err != nil {
		s.log.Error("failed to check source provisioning status", "error", err, "source_id", sourceID)
		return SendErrorWithType(c, fiber.StatusInternalServerError,
			"Failed to verify source provisioning status", models.GeneralErrorType)
	}
	if managed {
		return SendErrorWithType(c, fiber.StatusForbidden,
			"This source is managed by provisioning config and cannot be modified via API",
			models.ManagedResourceErrorType)
	}
	return c.Next()
}

// requireTeamNotManaged rejects mutations on config-managed teams.
func (s *Server) requireTeamNotManaged(c fiber.Ctx) error {
	teamIDStr := c.Params("teamID")
	if teamIDStr == "" {
		return c.Next()
	}
	teamID, err := core.ParseTeamID(teamIDStr)
	if err != nil {
		return c.Next()
	}
	managed, err := s.store.IsTeamManaged(c.Context(), teamID)
	if models.IsNotFound(err) {
		return c.Next()
	}
	if err != nil {
		s.log.Error("failed to check team provisioning status", "error", err, "team_id", teamID)
		return SendErrorWithType(c, fiber.StatusInternalServerError,
			"Failed to verify team provisioning status", models.GeneralErrorType)
	}
	if managed {
		return SendErrorWithType(c, fiber.StatusForbidden,
			"This team is managed by provisioning config and cannot be modified via API",
			models.ManagedResourceErrorType)
	}
	return c.Next()
}

// requireAnyTeamAdmin is middleware that ensures the authenticated user is an admin of at least one team,
// or is a global admin. This is used for endpoints that should be accessible to team admins
// without requiring a specific team context (e.g., listing users to add to teams).
// It assumes requireAuth has already run.
func (s *Server) requireAnyTeamAdmin(c fiber.Ctx) error {
	user := currentUser(c)
	if user == nil {
		s.log.Error("user not found in context for any team admin check")
		return SendErrorWithType(c, fiber.StatusUnauthorized, "Authentication context missing", models.AuthenticationErrorType)
	}

	// Global admins bypass specific team admin checks (not through OAuth).
	if hasGlobalAdminBypass(c) {
		return c.Next()
	}

	// Check if the user is an admin of any team.
	isAnyAdmin, err := core.IsAnyTeamAdmin(c.Context(), s.store, user.ID)
	if err != nil {
		s.log.Error("failed to check if user is any team admin", "error", err, "user_id", user.ID)
		return SendError(c, fiber.StatusInternalServerError, "Failed to verify team admin status")
	}

	if !isAnyAdmin {
		s.log.Warn("User is not an admin of any team", "user_id", user.ID)
		return SendErrorWithType(c, fiber.StatusForbidden, "Team admin privileges required", models.AuthorizationErrorType)
	}

	return c.Next()
}

// requireTeamMember is middleware that ensures the authenticated user is a member of the team
// specified by the ':teamID' path parameter, or is a global admin.
// It assumes requireAuth has already run.
func (s *Server) requireTeamMember(c fiber.Ctx) error {
	user := currentUser(c)
	if user == nil {
		s.log.Error("user not found in context for team member check")
		return SendErrorWithType(c, fiber.StatusUnauthorized, "Authentication context missing", models.AuthenticationErrorType)
	}
	teamIDStr := c.Params("teamID")

	// Global admins bypass specific team membership checks (not through OAuth).
	if hasGlobalAdminBypass(c) {
		return c.Next()
	}

	teamID, err := core.ParseTeamID(teamIDStr)
	if err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, "Invalid team ID format", models.ValidationErrorType)
	}

	// Check membership using core function.
	isMember, err := core.IsTeamMember(c.Context(), s.store, teamID, user.ID)
	if err != nil {
		s.log.Error("failed to verify team membership", "error", err, "team_id", teamID, "user_id", user.ID)
		return SendError(c, fiber.StatusInternalServerError, "Failed to verify team membership")
	}

	if !isMember {
		s.log.Warn("Team membership denied", "user_id", user.ID, "team_id", teamID)
		return SendErrorWithType(c, fiber.StatusForbidden, "Team membership required", models.AuthorizationErrorType)
	}

	return c.Next()
}

// requireTeamAdminOrGlobalAdmin checks if a user is either an admin of the requested team or a global admin
func (s *Server) requireTeamAdminOrGlobalAdmin(c fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == 0 {
		return SendError(c, fiber.StatusUnauthorized, "User not authenticated")
	}

	// Get the team ID from the request parameters
	teamIDStr := c.Params("teamID")
	teamID, err := core.ParseTeamID(teamIDStr)
	if err != nil {
		return SendError(c, fiber.StatusBadRequest, "Invalid team ID: "+err.Error())
	}

	// Global admins pass, except through OAuth.
	if hasGlobalAdminBypass(c) {
		return c.Next()
	}

	// Check if the user is a team admin
	isTeamAdmin, err := core.IsTeamAdmin(c.Context(), s.store, teamID, userID)
	if err != nil {
		s.log.Error("Error checking team admin status", "error", err, "team_id", teamID, "user_id", userID)
		return SendError(c, fiber.StatusInternalServerError, "Failed to verify team admin status")
	}

	if !isTeamAdmin {
		s.log.Warn("User is not a team admin", "team_id", teamID, "user_id", userID)
		return SendError(c, fiber.StatusForbidden, "Admin team privileges required")
	}

	// User is a team admin, continue with the request
	return c.Next()
}

const authorizedSourceKey = "authorized_source"

// requireTeamHasSource authorizes the caller for the team and source in the
// path and the route's scope, then stores the access.AuthorizedSource for the
// handler. It runs after requireTeamMember, which answers non-members first.
func (s *Server) requireTeamHasSource(scope models.TokenScope) fiber.Handler {
	return func(c fiber.Ctx) error {
		teamID, err := core.ParseTeamID(c.Params("teamID"))
		if err != nil {
			return SendError(c, fiber.StatusBadRequest, "Invalid team ID: "+err.Error())
		}
		sourceID, err := core.ParseSourceID(c.Params("sourceID"))
		if err != nil {
			return SendError(c, fiber.StatusBadRequest, "Invalid source ID: "+err.Error())
		}

		p := principalFromLocals(c)
		src, err := access.AuthorizeTeamSource(c.Context(), s.store, p, teamID, sourceID, scope)
		switch {
		case err == nil:
		case errors.Is(err, access.ErrNotTeamMember):
			return SendErrorWithType(c, fiber.StatusForbidden, "Team membership required", models.AuthorizationErrorType)
		case errors.Is(err, access.ErrSourceNotInTeam):
			s.log.Warn("Team does not have access to source", "team_id", teamID, "source_id", sourceID)
			return SendError(c, fiber.StatusForbidden, "Team does not have access to this source")
		case errors.Is(err, access.ErrInsufficientScope):
			return sendInsufficientScope(c, p.User, err)
		default:
			s.log.Error("Error checking team-source access", "error", err, "team_id", teamID, "source_id", sourceID)
			return SendError(c, fiber.StatusInternalServerError, "Failed to verify team source access")
		}

		c.Locals(authorizedSourceKey, src)
		return c.Next()
	}
}

// authorizedSource returns the source that requireTeamHasSource authorized.
// When it is missing, it writes a 500 and returns ok=false: the route is
// registered without the middleware, which is a server bug.
func (s *Server) authorizedSource(c fiber.Ctx) (src access.AuthorizedSource, ok bool) {
	src, ok = c.Locals(authorizedSourceKey).(access.AuthorizedSource)
	if !ok {
		s.log.Error("route reached handler without source authorization", "route", redactedRequestPath(c))
		_ = SendErrorWithType(c, fiber.StatusInternalServerError, "Authorization context missing", models.GeneralErrorType)
	}
	return src, ok
}

// notFoundHandler returns a standardized 404 Not Found error for API routes.
func (s *Server) notFoundHandler(c fiber.Ctx) error {
	return SendErrorWithType(c, fiber.StatusNotFound, "API route not found", models.NotFoundErrorType)
}

// requireOAuthAction enforces the S2 per-action allowlist on mutating /api/v1
// routes for OAuth principals. Sessions and API tokens short-circuit before any
// lookup or DB work. Unlisted routes, GrantDenied, and GrantWithApproval (until
// S4 approvals exist) all fail closed with 403.
func (s *Server) requireOAuthAction(c fiber.Ctx) error {
	if c.Locals("auth_method") != "oauth" {
		return c.Next()
	}
	if !oauth.IsMutatingMethod(c.Method()) {
		return c.Next()
	}
	var routePath string
	if route := c.Route(); route != nil {
		routePath = route.Path
	}
	action, ok := oauth.LookupRouteAction(c.Method(), routePath)
	reason := "oauth_action_unlisted"
	message := "This action is not allowed for OAuth clients"
	if ok {
		switch action.Disposition {
		case oauth.GrantDirect:
			return c.Next()
		case oauth.GrantDenied:
			reason = "oauth_action_denied"
		case oauth.GrantWithApproval:
			reason = "oauth_action_approval_required"
			message = "This action requires explicit approval and is not available to OAuth clients"
		}
	}
	metrics.RecordAuthorizationFailure(routePath, currentUser(c), reason)
	return SendErrorWithType(c, fiber.StatusForbidden, message, models.AuthorizationErrorType)
}

// oauthActionRouter wraps /api/v1 and its subgroups so every mutating route
// runs requireOAuthAction after requireAuth and after Fiber has matched the
// concrete route pattern (c.Route().Path).
type oauthActionRouter struct {
	fiber.Router
	requireAuthPtr uintptr
	gate           fiber.Handler
}

func newOAuthActionRouter(base fiber.Router, requireAuth, gate fiber.Handler) fiber.Router {
	return &oauthActionRouter{
		Router:         base,
		requireAuthPtr: handlerPtr(requireAuth),
		gate:           gate,
	}
}

func handlerPtr(h any) uintptr {
	if h == nil {
		return 0
	}
	v := reflect.ValueOf(h)
	if v.Kind() != reflect.Func {
		return 0
	}
	return v.Pointer()
}

func (r *oauthActionRouter) wrap(sub fiber.Router) fiber.Router {
	return &oauthActionRouter{
		Router:         sub,
		requireAuthPtr: r.requireAuthPtr,
		gate:           r.gate,
	}
}

func (r *oauthActionRouter) insertGate(handler any, handlers []any) (first any, rest []any) {
	chain := make([]any, 0, len(handlers)+1)
	chain = append(chain, handler)
	chain = append(chain, handlers...)

	insertAt := 0
	if r.requireAuthPtr != 0 {
		for i, h := range chain {
			if handlerPtr(h) == r.requireAuthPtr {
				insertAt = i + 1
			}
		}
	}
	out := make([]any, 0, len(chain)+1)
	out = append(out, chain[:insertAt]...)
	out = append(out, r.gate)
	out = append(out, chain[insertAt:]...)
	return out[0], out[1:]
}

func (r *oauthActionRouter) Post(path string, handler any, handlers ...any) fiber.Router {
	first, rest := r.insertGate(handler, handlers)
	return r.wrap(r.Router.Post(path, first, rest...))
}

func (r *oauthActionRouter) Put(path string, handler any, handlers ...any) fiber.Router {
	first, rest := r.insertGate(handler, handlers)
	return r.wrap(r.Router.Put(path, first, rest...))
}

func (r *oauthActionRouter) Patch(path string, handler any, handlers ...any) fiber.Router {
	first, rest := r.insertGate(handler, handlers)
	return r.wrap(r.Router.Patch(path, first, rest...))
}

func (r *oauthActionRouter) Delete(path string, handler any, handlers ...any) fiber.Router {
	first, rest := r.insertGate(handler, handlers)
	return r.wrap(r.Router.Delete(path, first, rest...))
}

func (r *oauthActionRouter) All(path string, handler any, handlers ...any) fiber.Router {
	first, rest := r.insertGate(handler, handlers)
	return r.wrap(r.Router.All(path, first, rest...))
}

func (r *oauthActionRouter) Add(methods []string, path string, handler any, handlers ...any) fiber.Router {
	if slices.ContainsFunc(methods, oauth.IsMutatingMethod) {
		first, rest := r.insertGate(handler, handlers)
		return r.wrap(r.Router.Add(methods, path, first, rest...))
	}
	return r.wrap(r.Router.Add(methods, path, handler, handlers...))
}

func (r *oauthActionRouter) Group(prefix string, handlers ...any) fiber.Router {
	return r.wrap(r.Router.Group(prefix, handlers...))
}

func (r *oauthActionRouter) Domain(host string) fiber.Router {
	return r.wrap(r.Router.Domain(host))
}

func (r *oauthActionRouter) Route(prefix string, fn func(router fiber.Router), name ...string) fiber.Router {
	return r.wrap(r.Router.Route(prefix, func(sub fiber.Router) {
		fn(r.wrap(sub))
	}, name...))
}

func (r *oauthActionRouter) Name(name string) fiber.Router {
	return r.wrap(r.Router.Name(name))
}
