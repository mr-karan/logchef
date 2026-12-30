// Package access is the authorization boundary for team, source and log
// operations. Every entrypoint (HTTP today, MCP later) builds a Principal for
// the caller and authorizes through this package, so the entrypoints cannot
// apply different rules.
package access

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

// AuthMethod is how the caller authenticated. The zero value is not a valid
// method, so a Principal that nobody built on purpose is always denied.
type AuthMethod int

const (
	AuthSession AuthMethod = iota + 1
	AuthAPIToken
	AuthOAuth
	// AuthAssistant is Ask Chef acting for a signed-in user.
	AuthAssistant
	// AuthSystem is trusted configuration or provisioning work.
	AuthSystem
	// AuthReport is a scheduled report running as its owner.
	AuthReport
)

// assistantScopes are the read scopes the Ask Chef tools need.
var assistantScopes = []models.TokenScope{
	models.TokenScopeTeamsRead,
	models.TokenScopeSourcesRead,
	models.TokenScopeLogsRead,
	models.TokenScopeAlertsRead,
}

// reportScopes are the read scopes a report run needs.
var reportScopes = []models.TokenScope{
	models.TokenScopeLogsRead,
	models.TokenScopeDashboardsRead,
	models.TokenScopeSavedQueriesRead,
}

var (
	// ErrInsufficientScope means the credential does not grant the scope, or
	// the authentication method is unknown.
	ErrInsufficientScope = errors.New("credential does not grant the required scope")
	// ErrNotTeamMember means the user is not a member of the team and is not
	// a global admin.
	ErrNotTeamMember = errors.New("team membership required")
	// ErrSourceNotInTeam means the team is not linked to the source.
	ErrSourceNotInTeam = errors.New("team does not have access to this source")
	// ErrGlobalAdminRequired means the user is not a global admin.
	ErrGlobalAdminRequired = errors.New("global admin required")
)

// InsufficientScopeError names the scope a credential lacks. It matches
// ErrInsufficientScope, so callers that only test for the sentinel keep
// working, and an entrypoint can tell the caller which scope to obtain.
type InsufficientScopeError struct {
	Scope models.TokenScope
}

func (e *InsufficientScopeError) Error() string {
	return ErrInsufficientScope.Error() + " " + string(e.Scope)
}

// Is reports that the error is ErrInsufficientScope.
func (e *InsufficientScopeError) Is(target error) bool {
	return target == ErrInsufficientScope
}

// Principal identifies a request caller or trusted system work.
type Principal struct {
	User    *models.User
	Method  AuthMethod
	TokenID int // API token row ID, never the token itself.
	// scopes is nil for sessions, which carry the user's full rights.
	scopes []models.TokenScope
	// GrantID and ClientID are set only for AuthOAuth.
	GrantID  models.OAuthGrantID
	ClientID models.OAuthClientID
}

// SystemPrincipal builds the principal for trusted configuration and provisioning.
func SystemPrincipal() Principal {
	return Principal{Method: AuthSystem}
}

// SessionPrincipal builds the principal for a browser session.
func SessionPrincipal(user *models.User) Principal {
	return Principal{User: user, Method: AuthSession}
}

// APITokenPrincipal builds the principal for a personal or service API token.
func APITokenPrincipal(user *models.User, token *models.APIToken) Principal {
	p := Principal{User: user, Method: AuthAPIToken}
	if token != nil {
		p.TokenID = token.ID
		p.scopes = append([]models.TokenScope(nil), token.Scopes...)
	}
	return p
}

// OAuthPrincipal builds the principal for an OAuth access token. scopes are
// the scopes of that access token, which can be narrower than the grant's.
func OAuthPrincipal(user *models.User, grantID models.OAuthGrantID, clientID models.OAuthClientID, scopes []models.TokenScope) Principal {
	return Principal{
		User:     user,
		Method:   AuthOAuth,
		scopes:   slices.Clone(scopes),
		GrantID:  grantID,
		ClientID: clientID,
	}
}

// AssistantPrincipal builds the principal Ask Chef uses for user. It holds
// only read scopes and never passes RequireGlobalAdmin, so it reaches only
// the teams the user is a member of.
func AssistantPrincipal(user *models.User) Principal {
	return Principal{User: user, Method: AuthAssistant, scopes: slices.Clone(assistantScopes)}
}

// ReportPrincipal builds the principal a scheduled report uses for its owner.
// It holds logs:read, dashboards:read and saved_queries:read, and it never
// passes RequireGlobalAdmin: an unattended job reaches only the teams the
// owner is a member of.
func ReportPrincipal(owner *models.User) Principal {
	return Principal{User: owner, Method: AuthReport, scopes: slices.Clone(reportScopes)}
}

// Scopes returns a copy of the credential's scopes. It is nil for sessions.
func (p Principal) Scopes() []models.TokenScope {
	return slices.Clone(p.scopes)
}

// Require returns an *InsufficientScopeError unless the principal holds scope.
// Sessions hold every scope. API tokens also honor the "*" scope. OAuth,
// assistant and report principals need an exact match. Any other method is
// denied.
func (p Principal) Require(scope models.TokenScope) error {
	switch p.Method {
	case AuthSession:
		return nil
	case AuthAPIToken:
		if slices.Contains(p.scopes, scope) || slices.Contains(p.scopes, models.TokenScopeAll) {
			return nil
		}
	case AuthSystem:
		return &InsufficientScopeError{Scope: scope}
	case AuthOAuth, AuthAssistant, AuthReport:
		if slices.Contains(p.scopes, scope) {
			return nil
		}
	}
	return &InsufficientScopeError{Scope: scope}
}

// RequireGlobalAdmin returns ErrGlobalAdminRequired unless the user is a
// global admin. It does not check scope. An OAuth, assistant or report
// principal is never a global admin, whatever the user's role.
func (p Principal) RequireGlobalAdmin() error {
	if p.Method == AuthOAuth || p.Method == AuthAssistant || p.Method == AuthReport || p.User == nil || p.User.Role != models.UserRoleAdmin {
		return ErrGlobalAdminRequired
	}
	return nil
}

// AuthorizedSource proves that a user passed AuthorizeTeamSource for one team
// and source. Only this package can build one, so a function that takes it
// cannot run for a caller that skipped authorization.
type AuthorizedSource struct {
	teamID   models.TeamID
	sourceID models.SourceID
	userID   models.UserID
}

func (a AuthorizedSource) TeamID() models.TeamID     { return a.teamID }
func (a AuthorizedSource) SourceID() models.SourceID { return a.sourceID }
func (a AuthorizedSource) UserID() models.UserID     { return a.userID }

// AuthorizeTeam checks team membership, then scope. Global admins pass the
// membership check, except through OAuth or the assistant. Every call reads
// the database; nothing is cached.
func AuthorizeTeam(ctx context.Context, db store.StoreOps, p Principal, teamID models.TeamID, scope models.TokenScope) error {
	if err := requireTeamMember(ctx, db, p, teamID); err != nil {
		return err
	}
	return p.Require(scope)
}

// AuthorizeTeamSource checks team membership, then the team-source link, then
// scope. This is the order the HTTP middleware has always applied, so the
// error a caller sees for a request with several faults does not change.
// Global admins pass the membership check, except through OAuth or the
// assistant, but still need the link.
func AuthorizeTeamSource(ctx context.Context, db store.StoreOps, p Principal, teamID models.TeamID, sourceID models.SourceID, scope models.TokenScope) (AuthorizedSource, error) {
	if err := requireTeamMember(ctx, db, p, teamID); err != nil {
		return AuthorizedSource{}, err
	}
	linked, err := db.TeamHasSource(ctx, teamID, sourceID)
	if err != nil {
		return AuthorizedSource{}, fmt.Errorf("checking team source link: %w", err)
	}
	if !linked {
		return AuthorizedSource{}, ErrSourceNotInTeam
	}
	if err := p.Require(scope); err != nil {
		return AuthorizedSource{}, err
	}
	return AuthorizedSource{teamID: teamID, sourceID: sourceID, userID: p.User.ID}, nil
}

func requireTeamMember(ctx context.Context, db store.StoreOps, p Principal, teamID models.TeamID) error {
	if p.User == nil {
		return ErrNotTeamMember
	}
	// Global admins skip membership, except through OAuth or the assistant:
	// delegated access is limited to the user's own memberships.
	if p.RequireGlobalAdmin() == nil {
		return nil
	}
	member, err := db.GetTeamMember(ctx, teamID, p.User.ID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, models.ErrNotFound) {
			return ErrNotTeamMember
		}
		return fmt.Errorf("checking team membership: %w", err)
	}
	if member == nil {
		return ErrNotTeamMember
	}
	return nil
}
