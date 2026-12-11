package oauth

import (
	"context"
	"slices"
	"strconv"
	"time"

	"github.com/mr-karan/logchef/pkg/models"
)

// System setting keys that control OAuth step-up write grants (RFC 0012 P3).
const (
	SettingWritesEnabled  = "oauth.writes_enabled"
	SettingAllowDCRWrites = "oauth.allow_dcr_writes"

	// writePolicyCacheTTL bounds how long a replica caches the two boolean
	// settings in memory so multi-replica deployments on Postgres converge
	// within a few seconds without adding per-request DB round-trips.
	writePolicyCacheTTL = 3 * time.Second
)

type writePolicy struct {
	writesEnabled  bool
	allowDCRWrites bool
}

// InvalidateWritePolicyCache drops the cached policy immediately so an admin
// toggle on this replica takes effect on the very next request.
func (s *Server) InvalidateWritePolicyCache() {
	s.policyMu.Lock()
	s.policyCached = false
	s.policyMu.Unlock()
}

// readWritePolicy reads oauth.writes_enabled and oauth.allow_dcr_writes,
// respecting the static auth.oauth.allow_writes floor. Any settings read error
// or unparseable value fails closed without caching, stripping all writes.
func (s *Server) readWritePolicy(ctx context.Context) (writePolicy, error) {
	if !s.allowWrites {
		return writePolicy{writesEnabled: false, allowDCRWrites: false}, nil
	}

	now := s.now()
	s.policyMu.Lock()
	if s.policyCached && now.Sub(s.cachedPolicyAt) < writePolicyCacheTTL {
		p := s.cachedPolicy
		s.policyMu.Unlock()
		return p, nil
	}
	s.policyMu.Unlock()

	writesEnabled, err := s.readBoolSetting(ctx, SettingWritesEnabled, true)
	if err != nil {
		s.log.Warn("oauth write policy check failed; failing closed to read-only", "key", SettingWritesEnabled, "error", err)
		return writePolicy{}, err
	}
	allowDCRWrites, err := s.readBoolSetting(ctx, SettingAllowDCRWrites, false)
	if err != nil {
		s.log.Warn("oauth write policy check failed; failing closed to read-only", "key", SettingAllowDCRWrites, "error", err)
		return writePolicy{}, err
	}

	p := writePolicy{
		writesEnabled:  writesEnabled,
		allowDCRWrites: allowDCRWrites,
	}
	s.policyMu.Lock()
	s.cachedPolicy = p
	s.cachedPolicyAt = s.now()
	s.policyCached = true
	s.policyMu.Unlock()
	return p, nil
}

func (s *Server) readBoolSetting(ctx context.Context, key string, defaultVal bool) (bool, error) {
	raw, err := s.db.GetSetting(ctx, key)
	if models.IsNotFound(err) {
		return defaultVal, nil
	}
	if err != nil {
		return false, err
	}
	parsed, err := strconv.ParseBool(raw)
	if err != nil {
		return false, err
	}
	return parsed, nil
}

// WritesEnabled reports whether OAuth step-up write grants are enabled on this
// server (both the static config floor and oauth.writes_enabled are true).
// Any settings read error fails closed to false.
func (s *Server) WritesEnabled(ctx context.Context) bool {
	p, err := s.readWritePolicy(ctx)
	return err == nil && p.writesEnabled
}

// WriteAllowedForClient reports whether clientID is permitted to request or
// exercise OAuth write scopes under the current server policy.
func (s *Server) WriteAllowedForClient(ctx context.Context, clientID models.OAuthClientID) bool {
	p, err := s.readWritePolicy(ctx)
	if err != nil || !p.writesEnabled {
		return false
	}
	info := s.ClientInfo(clientID)
	switch info.Classification {
	case ClientClassBuiltinCLI, ClientClassBuiltinMCP, ClientClassAdminConfigured:
		return true
	case ClientClassDynamic:
		return p.allowDCRWrites
	default:
		// Unknown or removed clients fail closed.
		return false
	}
}

// effectiveGrantWriteScopes evaluates a grant's write scopes at now against
// write_expires_at and the current write policy.
//
// Returns:
//   - active: write scopes the grant may exercise right now;
//   - expiresAt: active write expiry (non-nil iff len(active) > 0);
//   - expired: write scopes the grant held that have expired while writes are
//     still allowed for this client (used to report write_grant_expired);
//   - writesDisabled: true when the grant has write scopes that were stripped
//     because writes are disabled (kill switch, config floor, DCR switch, or
//     settings read error).
//
// unexpiredGrantWriteScopes returns the grant's live write scopes while its
// write grant is unexpired, without consulting the write policy.
func unexpiredGrantWriteScopes(grant *models.OAuthGrant, now time.Time) []models.TokenScope {
	if grant.WriteExpiresAt == nil || !grant.WriteExpiresAt.After(now) {
		return nil
	}
	var live []models.TokenScope
	for _, scope := range LiveWriteScopes {
		if slices.Contains(grant.WriteScopes, scope) {
			live = append(live, scope)
		}
	}
	return live
}

func (s *Server) effectiveGrantWriteScopes(ctx context.Context, grant *models.OAuthGrant, now time.Time) (active []models.TokenScope, expiresAt *time.Time, expired []models.TokenScope, writesDisabled bool) {
	if grant == nil || len(grant.WriteScopes) == 0 {
		return nil, nil, nil, false
	}
	var live []models.TokenScope
	for _, scope := range LiveWriteScopes {
		if slices.Contains(grant.WriteScopes, scope) {
			live = append(live, scope)
		}
	}
	if len(live) == 0 {
		return nil, nil, nil, false
	}
	if !s.WriteAllowedForClient(ctx, grant.ClientID) {
		return nil, nil, nil, true
	}
	if grant.WriteExpiresAt == nil || !grant.WriteExpiresAt.After(now) {
		return nil, nil, live, false
	}
	exp := *grant.WriteExpiresAt
	return live, &exp, nil, false
}
