package oauth

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mr-karan/logchef/internal/core/access"
	"github.com/mr-karan/logchef/pkg/models"
)

// ErrInvalidAccessToken means the bearer value is not a live Logchef OAuth
// access token for the requested resource. Resource servers answer 401
// invalid_token.
var ErrInvalidAccessToken = errors.New("invalid or expired access token")

// grantTouchInterval limits last_used_at writes to one per grant per minute.
const grantTouchInterval = time.Minute

// AccessToken is an authenticated OAuth access token.
type AccessToken struct {
	Principal access.Principal
	ExpiresAt time.Time
	// WriteScopes and WriteExpiresAt reflect currently active temporary write
	// scopes on this token (empty / nil once expired, revoked, or disabled).
	WriteScopes    []models.TokenScope
	WriteExpiresAt *time.Time
	// ExpiredWriteScopes lists write scopes the underlying grant previously
	// held that have now expired while OAuth writes remain enabled on this
	// server. Used to emit write_grant_expired errors and CLI status hints.
	ExpiredWriteScopes []models.TokenScope
	// WritesDisabled is true when the grant's write scopes were stripped by
	// oauth.writes_enabled=false, auth.oauth.allow_writes=false,
	// oauth.allow_dcr_writes=false, or a fail-closed settings read error.
	WritesDisabled bool
}

// AuthenticateAccessToken checks an opaque access token for resource and
// builds the caller's principal. Every call reads the database, so a revoked
// grant, a deactivated user, expired write_expires_at, or a kill-switch toggle
// takes effect immediately even while the access token itself has not expired.
// ID tokens, refresh tokens and tokens in the legacy AES-CFB format are
// rejected because they do not decrypt with AES-GCM.
func (s *Server) AuthenticateAccessToken(ctx context.Context, token string, resource Resource) (*AccessToken, error) {
	plain, err := s.crypto.Decrypt(token)
	if err != nil {
		return nil, ErrInvalidAccessToken
	}
	tokenID, subject, ok := strings.Cut(plain, ":")
	if !ok || strings.Contains(subject, ":") {
		return nil, ErrInvalidAccessToken
	}
	tokenScopes, expires, ok := parseAccessTokenID(tokenID)
	now := s.now()
	if !ok || !expires.After(now) {
		return nil, ErrInvalidAccessToken
	}
	grant, user, err := s.db.AuthenticateOAuthAccessToken(ctx, s.hash(tokenID), s.resourceURL(resource), now)
	if errors.Is(err, models.ErrNotFound) {
		return nil, ErrInvalidAccessToken
	}
	if err != nil {
		return nil, err
	}
	if subject != strconv.Itoa(int(user.ID)) {
		return nil, ErrInvalidAccessToken
	}

	activeGrantWrites, writeExp, expiredWrites, writesDisabled := s.effectiveGrantWriteScopes(ctx, grant, now)
	var effectiveScopes []models.TokenScope
	var activeTokenWrites []models.TokenScope
	for _, scope := range tokenScopes {
		// A write scope counts only through the grant's write columns, which
		// carry its expiry and policy checks.
		if !IsWriteScope(scope) && slices.Contains(grant.Scopes, scope) {
			effectiveScopes = append(effectiveScopes, scope)
			continue
		}
		if slices.Contains(activeGrantWrites, scope) {
			effectiveScopes = append(effectiveScopes, scope)
			activeTokenWrites = append(activeTokenWrites, scope)
		}
	}
	if len(activeTokenWrites) == 0 {
		writeExp = nil
	}

	if grant.LastUsedAt == nil || now.Sub(*grant.LastUsedAt) >= grantTouchInterval {
		if err := s.db.TouchOAuthGrant(ctx, grant.ID, now); err != nil {
			s.log.Warn("recording OAuth grant use", "error", err, "grant_id", grant.ID)
		}
	}
	return &AccessToken{
		Principal:          access.OAuthPrincipal(user, grant.ID, grant.ClientID, effectiveScopes),
		ExpiresAt:          expires,
		WriteScopes:        activeTokenWrites,
		WriteExpiresAt:     writeExp,
		ExpiredWriteScopes: expiredWrites,
		WritesDisabled:     writesDisabled,
	}, nil
}

// MCPResourceMetadataURL is the PRM location that /mcp names in its
// WWW-Authenticate challenges.
func (s *Server) MCPResourceMetadataURL() string {
	return s.issuer + ProtectedResourceMetadataPath
}

// MCPChallengeScopes is the scope list /mcp advertises in its challenges:
// every read scope.
func (s *Server) MCPChallengeScopes() string {
	return strings.Join(scopeStrings(ReadScopes, false), " ")
}
