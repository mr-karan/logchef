package oauth

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/internal/store/sqlite/sqlitetest"
	"github.com/mr-karan/logchef/pkg/models"
)

// failingSettingStore wraps store.Store and forces GetSetting to fail when
// failSettings is true, to prove AuthenticateAccessToken fails closed.
type failingSettingStore struct {
	store.Store
	failSettings atomic.Bool
}

func (f *failingSettingStore) GetSetting(ctx context.Context, key string) (string, error) {
	if f.failSettings.Load() {
		return "", errors.New("simulated settings store outage")
	}
	return f.Store.GetSetting(ctx, key)
}

func issueWriteToken(t *testing.T, s *Server, clientID models.OAuthClientID, resource string, readScopes, writeScopes []models.TokenScope, now time.Time, writeTTL time.Duration) (accessToken, refreshToken string, grant *models.OAuthGrant) {
	t.Helper()
	ctx := context.Background()
	user := &models.User{
		Email:       "w-" + randomID()[:8] + "@example.com",
		FullName:    "Writer",
		Role:        models.UserRoleMember,
		Status:      models.UserStatusActive,
		AccountType: models.UserAccountTypeHuman,
	}
	if err := s.db.CreateUser(ctx, user); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	all := combineScopes(readScopes, writeScopes)
	req := &models.OAuthAuthRequest{
		ID:            models.OAuthAuthRequestID(randomID()),
		ClientID:      clientID,
		RedirectURI:   "http://127.0.0.1:54321/callback",
		Resource:      resource,
		Scopes:        all,
		OfflineAccess: true,
		CodeChallenge: strings.Repeat("a", 43),
		State:         "s",
		ExpiresAt:     now.Add(10 * time.Minute),
		CreatedAt:     now,
	}
	if err := s.db.CreateOAuthAuthRequest(ctx, req); err != nil {
		t.Fatalf("CreateOAuthAuthRequest: %v", err)
	}
	var writeExp *time.Time
	if len(writeScopes) > 0 {
		exp := now.Add(writeTTL)
		writeExp = &exp
	}
	var err error
	grant, err = s.db.ApproveOAuthAuthRequest(ctx, req.ID, user.ID, models.OAuthGrantApproval{
		ReadScopes:     readScopes,
		WriteScopes:    writeScopes,
		WriteExpiresAt: writeExp,
	}, now)
	if err != nil {
		t.Fatalf("ApproveOAuthAuthRequest: %v", err)
	}
	st := &storage{server: s}
	tokenID, issue, refresh := st.newIssue(scopeStrings(all, true), now, true)
	if err := s.db.IssueOAuthTokens(ctx, grant.ID, issue, now); err != nil {
		t.Fatalf("IssueOAuthTokens: %v", err)
	}
	accessToken, err = s.crypto.Encrypt(tokenID + ":" + strconv.Itoa(int(user.ID)))
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	return accessToken, refresh, grant
}

// 1 second past write_expires_at, a still-valid access token loses writes
// immediately while keeping read scopes, and a refresh issues read-only tokens.
func TestWriteGrantExpiresPerRequestAndOnRefresh(t *testing.T) {
	t.Parallel()
	db := openDB(t, sqlitetest.Path(t))
	cfg := testConfig()
	cfg.Auth.OAuth.WriteGrantTTL = 5 * time.Minute // shorter than 10m access token TTL
	s := newTestServerWithConfig(t, cfg, db)

	now := time.Now().UTC().Truncate(time.Second)
	current := now
	s.SetClock(func() time.Time { return current })

	access, refresh, _ := issueWriteToken(
		t, s, config.OAuthCLIClientID, s.apiResource,
		[]models.TokenScope{models.TokenScopeAlertsRead},
		[]models.TokenScope{models.TokenScopeAlertsWrite},
		now, 5*time.Minute,
	)

	ctx := context.Background()
	// Before expiry: alerts:write is active.
	tok, err := s.AuthenticateAccessToken(ctx, access, ResourceAPI)
	if err != nil {
		t.Fatalf("AuthenticateAccessToken before expiry: %v", err)
	}
	if tok.Principal.Require(models.TokenScopeAlertsWrite) != nil || len(tok.WriteScopes) != 1 || tok.WriteExpiresAt == nil {
		t.Fatalf("expected active alerts:write before expiry, got scopes=%v writes=%v exp=%v", tok.Principal.Scopes(), tok.WriteScopes, tok.WriteExpiresAt)
	}

	// 1s past write_expires_at (access token still has ~5m left): writes stripped,
	// reads kept, ExpiredWriteScopes populated.
	current = now.Add(5*time.Minute + time.Second)
	tok, err = s.AuthenticateAccessToken(ctx, access, ResourceAPI)
	if err != nil {
		t.Fatalf("AuthenticateAccessToken 1s past write_expires_at: %v", err)
	}
	if tok.Principal.Require(models.TokenScopeAlertsRead) != nil {
		t.Fatalf("read scope lost after write expiry: %v", tok.Principal.Scopes())
	}
	if tok.Principal.Require(models.TokenScopeAlertsWrite) == nil {
		t.Fatalf("alerts:write still present 1s past write_expires_at")
	}
	if len(tok.WriteScopes) != 0 || tok.WriteExpiresAt != nil {
		t.Fatalf("expected empty active writes, got %v / %v", tok.WriteScopes, tok.WriteExpiresAt)
	}
	if !slices.Equal(tok.ExpiredWriteScopes, []models.TokenScope{models.TokenScopeAlertsWrite}) {
		t.Fatalf("ExpiredWriteScopes = %v, want [alerts:write]", tok.ExpiredWriteScopes)
	}

	// Refresh after write expiry issues a read-only token (no alerts:write).
	st := &storage{server: s}
	refReq, err := st.TokenRequestByRefreshToken(withResource(ctx, s.apiResource), refresh)
	if err != nil {
		t.Fatalf("TokenRequestByRefreshToken: %v", err)
	}
	if slices.Contains(refReq.GetScopes(), string(models.TokenScopeAlertsWrite)) {
		t.Fatalf("refresh after write_expires_at kept alerts:write: %v", refReq.GetScopes())
	}
	if !slices.Contains(refReq.GetScopes(), string(models.TokenScopeAlertsRead)) {
		t.Fatalf("refresh after write_expires_at lost alerts:read: %v", refReq.GetScopes())
	}
}

// Kill switch, static config floor, and settings read error all fail closed
// and strip writes while keeping read access working.
func TestWritePolicyKillSwitchAndFailClosedOnSettingsError(t *testing.T) {
	t.Parallel()
	baseDB := openDB(t, sqlitetest.Path(t))
	wrapped := &failingSettingStore{Store: baseDB}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	s, err := New(testConfig(), wrapped, audit.New(audit.Options{Store: baseDB, Logger: log}), log)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	current := now
	s.SetClock(func() time.Time { return current })

	access, refresh, _ := issueWriteToken(
		t, s, config.OAuthCLIClientID, s.apiResource,
		[]models.TokenScope{models.TokenScopeAlertsRead},
		[]models.TokenScope{models.TokenScopeAlertsWrite},
		now, 24*time.Hour,
	)
	ctx := context.Background()

	// Active initially.
	tok, err := s.AuthenticateAccessToken(ctx, access, ResourceAPI)
	if err != nil || tok.Principal.Require(models.TokenScopeAlertsWrite) != nil {
		t.Fatalf("initial auth: tok=%+v err=%v", tok, err)
	}

	// Settings read error after TTL cache expires -> fails closed, strips writes, keeps reads.
	wrapped.failSettings.Store(true)
	current = now.Add(writePolicyCacheTTL + time.Second)
	tok, err = s.AuthenticateAccessToken(ctx, access, ResourceAPI)
	if err != nil {
		t.Fatalf("AuthenticateAccessToken during settings error: %v", err)
	}
	if tok.Principal.Require(models.TokenScopeAlertsWrite) == nil || !tok.WritesDisabled {
		t.Fatalf("settings error did not fail closed: scopes=%v disabled=%v", tok.Principal.Scopes(), tok.WritesDisabled)
	}
	if tok.Principal.Require(models.TokenScopeAlertsRead) != nil {
		t.Fatalf("settings error broke read scopes: %v", tok.Principal.Scopes())
	}
	if slices.Contains(s.Metadata(ctx).ScopesSupported, string(models.TokenScopeAlertsWrite)) {
		t.Fatalf("metadata advertised alerts:write during settings read error")
	}

	// A refresh during the outage keeps the unexpired write scope in the new
	// token; the per-request check above is what strips it.
	refReq, err := (&storage{server: s}).TokenRequestByRefreshToken(withResource(ctx, s.apiResource), refresh)
	if err != nil {
		t.Fatalf("TokenRequestByRefreshToken during settings error: %v", err)
	}
	if !slices.Contains(refReq.GetScopes(), string(models.TokenScopeAlertsWrite)) {
		t.Fatalf("refresh during settings error dropped alerts:write: %v", refReq.GetScopes())
	}

	// Errors are never cached: once store recovers, writes work again.
	wrapped.failSettings.Store(false)
	tok, err = s.AuthenticateAccessToken(ctx, access, ResourceAPI)
	if err != nil || tok.Principal.Require(models.TokenScopeAlertsWrite) != nil {
		t.Fatalf("recovery after settings error failed: tok=%+v err=%v", tok, err)
	}

	// Kill switch oauth.writes_enabled=false strips writes after cache invalidation.
	if err := baseDB.UpsertSetting(ctx, SettingWritesEnabled, "false", "boolean", "auth", "kill switch", false); err != nil {
		t.Fatalf("UpsertSetting: %v", err)
	}
	s.InvalidateWritePolicyCache()
	tok, err = s.AuthenticateAccessToken(ctx, access, ResourceAPI)
	if err != nil || tok.Principal.Require(models.TokenScopeAlertsWrite) == nil || !tok.WritesDisabled {
		t.Fatalf("kill switch did not strip writes: tok=%+v err=%v", tok, err)
	}
	if slices.Contains(s.Metadata(ctx).ScopesSupported, string(models.TokenScopeAlertsWrite)) ||
		slices.Contains(s.MCPResourceMetadata(ctx).ScopesSupported, string(models.TokenScopeAlertsWrite)) {
		t.Fatalf("metadata advertised alerts:write when oauth.writes_enabled=false")
	}

	// Static config floor auth.oauth.allow_writes=false overrides DB setting true.
	if err := baseDB.UpsertSetting(ctx, SettingWritesEnabled, "true", "boolean", "auth", "on", false); err != nil {
		t.Fatalf("UpsertSetting: %v", err)
	}
	floorOff := false
	cfgOff := testConfig()
	cfgOff.Auth.OAuth.AllowWrites = &floorOff
	sOff := newTestServerWithConfig(t, cfgOff, baseDB)
	sOff.SetClock(func() time.Time { return current })
	tok, err = sOff.AuthenticateAccessToken(ctx, access, ResourceAPI)
	if err != nil || tok.Principal.Require(models.TokenScopeAlertsWrite) == nil || !tok.WritesDisabled {
		t.Fatalf("static allow_writes=false did not strip writes: tok=%+v err=%v", tok, err)
	}
}

// oauth.allow_dcr_writes=false blocks dynamic-classified clients at authorize
// and strips writes on AuthenticateAccessToken, while leaving static clients
// unaffected.
func TestDynamicClientGatedByAllowDCRWrites(t *testing.T) {
	t.Parallel()
	db := openDB(t, sqlitetest.Path(t))
	s := newTestServer(t, db)
	s.registerDynamicClient("dcr-acme", "Acme Agent", ResourceMCP, []string{"https://acme.example/cb"})

	ctx := context.Background()
	// Default allow_dcr_writes is false -> /oauth/authorize rejects alerts:write with invalid_scope.
	params := url.Values{
		"response_type":         {"code"},
		"client_id":             {"dcr-acme"},
		"redirect_uri":          {"https://acme.example/cb"},
		"scope":                 {"alerts:read alerts:write"},
		"state":                 {"st-1"},
		"code_challenge":        {strings.Repeat("a", 43)},
		"code_challenge_method": {"S256"},
		"resource":              {s.mcpResource},
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, s.issuer+AuthorizePath+"?"+params.Encode(), http.NoBody))
	if rec.Code != http.StatusFound {
		t.Fatalf("authorize status = %d, want 302", rec.Code)
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || loc.Query().Get("error") != "invalid_scope" {
		t.Fatalf("dynamic client authorize redirect = %q, want error=invalid_scope", rec.Header().Get("Location"))
	}

	// Read-only authorize for dynamic client still succeeds when allow_dcr_writes=false.
	params.Set("scope", "alerts:read")
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, s.issuer+AuthorizePath+"?"+params.Encode(), http.NoBody))
	if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), s.browserURL+ConsentPath) {
		t.Fatalf("dynamic client read-only authorize = %d %q", rec.Code, rec.Header().Get("Location"))
	}

	// Even if a dynamic grant carries write scopes in the DB, AuthenticateAccessToken
	// strips writes while allow_dcr_writes=false.
	now := time.Now().UTC().Truncate(time.Second)
	dcrToken, _, _ := issueWriteToken(
		t, s, "dcr-acme", s.mcpResource,
		[]models.TokenScope{models.TokenScopeAlertsRead},
		[]models.TokenScope{models.TokenScopeAlertsWrite},
		now, 24*time.Hour,
	)
	tok, err := s.AuthenticateAccessToken(ctx, dcrToken, ResourceMCP)
	if err != nil || tok.Principal.Require(models.TokenScopeAlertsWrite) == nil || !tok.WritesDisabled {
		t.Fatalf("dynamic token was not stripped while allow_dcr_writes=false: tok=%+v err=%v", tok, err)
	}
	if tok.Principal.Require(models.TokenScopeAlertsRead) != nil {
		t.Fatalf("dynamic token lost read scope")
	}

	// Turning on oauth.allow_dcr_writes=true allows both authorize and token use.
	if err := db.UpsertSetting(ctx, SettingAllowDCRWrites, "true", "boolean", "auth", "allow dcr", false); err != nil {
		t.Fatalf("UpsertSetting: %v", err)
	}
	s.InvalidateWritePolicyCache()

	params.Set("scope", "alerts:read alerts:write")
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, s.issuer+AuthorizePath+"?"+params.Encode(), http.NoBody))
	if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), s.browserURL+ConsentPath) {
		t.Fatalf("dynamic client authorize with allow_dcr_writes=true = %d %q", rec.Code, rec.Header().Get("Location"))
	}
	tok, err = s.AuthenticateAccessToken(ctx, dcrToken, ResourceMCP)
	if err != nil || tok.Principal.Require(models.TokenScopeAlertsWrite) != nil {
		t.Fatalf("dynamic token rejected after allow_dcr_writes=true: tok=%+v err=%v", tok, err)
	}
}
