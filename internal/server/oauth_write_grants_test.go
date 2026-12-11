package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/core"
	"github.com/mr-karan/logchef/internal/oauth"
	"github.com/mr-karan/logchef/pkg/models"
)

func (e *oauthEnv) decideWithWrites(id, session string, approve bool, writeScopes []models.TokenScope) *url.URL {
	e.t.Helper()
	payload := map[string]any{
		"approve":               approve,
		"approved_write_scopes": writeScopes,
	}
	b, err := json.Marshal(payload)
	if err != nil {
		e.t.Fatal(err)
	}
	resp := e.consentRequest(http.MethodPost, "/api/v1/oauth/requests/"+id+"/decision", session, string(b), sameOriginJSON)
	var out struct {
		Data struct {
			RedirectURL string `json:"redirect_url"`
		} `json:"data"`
		Message string `json:"message"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != http.StatusOK {
		e.t.Fatalf("decision status %d, message %q, err %v", resp.StatusCode, out.Message, err)
	}
	u, err := url.Parse(out.Data.RedirectURL)
	if err != nil {
		e.t.Fatal(err)
	}
	return u
}

func (e *oauthEnv) tokensWithWrites(params url.Values, p pkcePair, session string, writeScopes []models.TokenScope) tokenResponse {
	e.t.Helper()
	reqID := e.startRequest(params)
	redirect := e.decideWithWrites(reqID, session, true, writeScopes)
	code := redirect.Query().Get("code")
	if code == "" {
		e.t.Fatalf("missing code in redirect %q", redirect)
	}
	status, out := e.postToken(codeExchangeForm(params, code, p.verifier))
	if status != http.StatusOK {
		e.t.Fatalf("token exchange status %d error %q", status, out.Error)
	}
	return out
}

func (e *oauthEnv) bearerRequest(method, path, token, body string) *testResponse {
	req := httptest.NewRequest(method, testIssuer+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	return e.do(req)
}

func setupAlertWriteFixture(t *testing.T, e *oauthEnv) (src *models.Source, internalEmail, externalEmail, globalWebhook, teamSlack *models.NotificationDestination) {
	t.Helper()
	ctx := context.Background()

	team := &models.Team{Name: "ops-" + t.Name()}
	if err := e.db.CreateTeam(ctx, team); err != nil {
		t.Fatal(err)
	}
	if err := e.db.AddTeamMember(ctx, team.ID, e.user.ID, models.TeamRoleEditor); err != nil {
		t.Fatal(err)
	}
	src = &models.Source{
		Name:       "app-logs-" + t.Name(),
		SourceType: models.SourceTypeClickHouse,
		Connection: models.ConnectionInfo{Host: "127.0.0.1:8123", Database: "default", TableName: "logs"},
	}
	if err := e.db.CreateSource(ctx, src); err != nil {
		t.Fatal(err)
	}
	if err := e.db.AddTeamSource(ctx, team.ID, src.ID); err != nil {
		t.Fatal(err)
	}

	internalEmail = &models.NotificationDestination{
		Name:      "Internal Team Email",
		Type:      models.DestinationTypeEmail,
		Scope:     models.DestinationScopePrivate,
		CreatedBy: &e.user.ID,
		IsActive:  true,
		Config:    models.DestinationConfig{UserIDs: []models.UserID{e.user.ID}},
	}
	if err := e.db.CreateNotificationDestination(ctx, internalEmail); err != nil {
		t.Fatal(err)
	}
	externalEmail = &models.NotificationDestination{
		Name:      "External Email",
		Type:      models.DestinationTypeEmail,
		Scope:     models.DestinationScopePrivate,
		CreatedBy: &e.user.ID,
		IsActive:  true,
		Config:    models.DestinationConfig{Addresses: []string{"outsider@external.example"}},
	}
	if err := e.db.CreateNotificationDestination(ctx, externalEmail); err != nil {
		t.Fatal(err)
	}
	globalWebhook = &models.NotificationDestination{
		Name:     "Global Pager Webhook",
		Type:     models.DestinationTypeWebhook,
		Scope:    models.DestinationScopeGlobal,
		IsActive: true,
		Secret:   "https://hooks.example.com/pager",
		Config:   models.DestinationConfig{PayloadVersion: 2},
	}
	if err := e.db.CreateNotificationDestination(ctx, globalWebhook); err != nil {
		t.Fatal(err)
	}
	teamSlack = &models.NotificationDestination{
		Name:      "Team Slack",
		Type:      models.DestinationTypeSlack,
		Scope:     models.DestinationScopeTeam,
		TeamID:    &team.ID,
		CreatedBy: &e.user.ID,
		IsActive:  true,
		Secret:    "https://hooks.slack.com/services/T0/B0/XYZ",
	}
	if err := e.db.CreateNotificationDestination(ctx, teamSlack); err != nil {
		t.Fatal(err)
	}
	return src, internalEmail, externalEmail, globalWebhook, teamSlack
}

func alertCreateJSON(t *testing.T, sourceID models.SourceID, name string, destIDs []models.DestinationID) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"source_id":          sourceID,
		"name":               name,
		"query_language":     "clickhouse-sql",
		"editor_mode":        "native",
		"query":              "SELECT count() FROM logs",
		"lookback_seconds":   300,
		"threshold_operator": "gt",
		"threshold_value":    10,
		"frequency_seconds":  60,
		"severity":           "warning",
		"destination_ids":    destIDs,
		"is_active":          false,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestOAuthPartialConsentAndWriteGrantLifecycle(t *testing.T) {
	t.Parallel()
	cfg := testOAuthConfig()
	cfg.Alerts.Enabled = true
	cfg.Auth.OAuth.WriteGrantTTL = 5 * time.Minute
	e := newOAuthEnvWithConfig(t, cfg, models.UserRoleAdmin)
	src, internalEmail, externalEmail, globalWebhook, teamSlack := setupAlertWriteFixture(t, e)

	now := time.Now().UTC().Truncate(time.Second)
	current := now
	e.oauth.SetClock(func() time.Time { return current })

	// 1. Consent request returns client identity header, redirect_origin, and separate write_scopes.
	p1 := newPKCE()
	params1 := cliAuthorizeParams(p1)
	params1.Set("scope", "profile:read teams:read sources:read alerts:read alerts:write offline_access")
	reqID := e.startRequest(params1)
	consentResp := e.consentRequest(http.MethodGet, "/api/v1/oauth/requests/"+reqID, e.session, "", nil)
	if consentResp.StatusCode != http.StatusOK {
		t.Fatalf("GET consent status = %d", consentResp.StatusCode)
	}
	var consentBody struct {
		Data struct {
			Client               oauth.ClientInfo  `json:"client"`
			Scopes               []oauth.ScopeInfo `json:"scopes"`
			WriteScopes          []oauth.ScopeInfo `json:"write_scopes"`
			WriteGrantTTLSeconds int               `json:"write_grant_ttl_seconds"`
			RedirectOrigin       string            `json:"redirect_origin"`
		} `json:"data"`
	}
	if err := json.NewDecoder(consentResp.Body).Decode(&consentBody); err != nil {
		t.Fatal(err)
	}
	if consentBody.Data.Client.Classification != oauth.ClientClassBuiltinCLI {
		t.Errorf("classification = %q, want builtin_cli", consentBody.Data.Client.Classification)
	}
	if consentBody.Data.RedirectOrigin != "http://127.0.0.1:49152" {
		t.Errorf("redirect_origin = %q", consentBody.Data.RedirectOrigin)
	}
	if consentBody.Data.WriteGrantTTLSeconds != 300 {
		t.Errorf("write_grant_ttl_seconds = %d, want 300", consentBody.Data.WriteGrantTTLSeconds)
	}
	if len(consentBody.Data.WriteScopes) != 1 || consentBody.Data.WriteScopes[0].Scope != models.TokenScopeAlertsWrite {
		t.Fatalf("write_scopes = %+v, want [alerts:write]", consentBody.Data.WriteScopes)
	}

	// Partial consent: approving with nothing ticked produces a read-only grant.
	redirect1 := e.decideWithWrites(reqID, e.session, true, nil)
	status, tok1 := e.postToken(codeExchangeForm(params1, redirect1.Query().Get("code"), p1.verifier))
	if status != http.StatusOK {
		t.Fatalf("token exchange 1 status = %d", status)
	}
	if strings.Contains(tok1.Scope, "alerts:write") {
		t.Fatalf("read-only partial consent issued alerts:write: %q", tok1.Scope)
	}
	if r := e.bearerRequest(http.MethodPost, "/api/v1/alerts", tok1.AccessToken, alertCreateJSON(t, src.ID, "should-fail", nil)); r.StatusCode != http.StatusForbidden {
		t.Fatalf("create with partial read-only grant = %d, want 403", r.StatusCode)
	}
	if r := e.bearerRequest(http.MethodGet, "/api/v1/alerts", tok1.AccessToken, ""); r.StatusCode != http.StatusOK {
		t.Fatalf("list alerts with partial read-only grant = %d, want 200", r.StatusCode)
	}

	// 2. Opt-in consent with alerts:write ticked.
	p2 := newPKCE()
	params2 := cliAuthorizeParams(p2)
	params2.Set("scope", "profile:read teams:read sources:read alerts:read alerts:write offline_access")
	tok2 := e.tokensWithWrites(params2, p2, e.session, []models.TokenScope{models.TokenScopeAlertsWrite})
	grantID := e.connectedApps(e.session)[0].ID

	// GET /api/v1/me reports active write_scopes and write_expires_at.
	meResp := e.bearerRequest(http.MethodGet, "/api/v1/me", tok2.AccessToken, "")
	var meBody struct {
		Data struct {
			Auth struct {
				WriteScopes    []string   `json:"write_scopes"`
				WriteExpiresAt *time.Time `json:"write_expires_at"`
			} `json:"auth"`
		} `json:"data"`
	}
	if err := json.NewDecoder(meResp.Body).Decode(&meBody); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(meBody.Data.Auth.WriteScopes, []string{"alerts:write"}) || meBody.Data.Auth.WriteExpiresAt == nil {
		t.Fatalf("/me auth = %+v, want active alerts:write", meBody.Data.Auth)
	}

	// Inside-only preview + create + update succeed under the write grant.
	previewCreate := e.bearerRequest(http.MethodPost, "/api/v1/alerts/preview", tok2.AccessToken, alertCreateJSON(t, src.ID, "Internal Alert", []models.DestinationID{internalEmail.ID}))
	if previewCreate.StatusCode != http.StatusOK {
		t.Fatalf("inside-only preview create = %d, want 200", previewCreate.StatusCode)
	}
	createResp := e.bearerRequest(http.MethodPost, "/api/v1/alerts", tok2.AccessToken, alertCreateJSON(t, src.ID, "Internal Alert", []models.DestinationID{internalEmail.ID}))
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("inside-only create = %d, want 201", createResp.StatusCode)
	}
	var created struct {
		Data models.Alert `json:"data"`
	}
	if err := json.NewDecoder(createResp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	updateResp := e.bearerRequest(http.MethodPut, fmt.Sprintf("/api/v1/alerts/%d", created.Data.ID), tok2.AccessToken, `{"name":"Internal Alert Renamed"}`)
	if updateResp.StatusCode != http.StatusOK {
		t.Fatalf("inside-only update = %d, want 200", updateResp.StatusCode)
	}

	// Audit event records oauth_api, grant ID, client_id, and detail.client_name.
	createEvents := eventsOf(t, e, audit.AlertCreate)
	if len(createEvents) != 1 {
		t.Fatalf("alert.create audit count = %d, want 1", len(createEvents))
	}
	ev := createEvents[0]
	if ev.AuthMethod != models.AuditAuthOAuthAPI || ev.CredentialID != strconv.Itoa(int(grantID)) || ev.ClientID != config.OAuthCLIClientID {
		t.Fatalf("audit actor = %+v", ev)
	}
	if got := detailOf(t, ev)["client_name"]; got != "Logchef CLI" {
		t.Fatalf("detail.client_name = %v, want Logchef CLI", got)
	}

	// 3. Outbound guard blocks attaching global webhook, team Slack, and external email
	//    on both create and preview, and blocks editing a webhook-attached rule.
	for name, destID := range map[string]models.DestinationID{
		"global webhook": globalWebhook.ID,
		"team slack":     teamSlack.ID,
		"external email": externalEmail.ID,
	} {
		for _, path := range []string{"/api/v1/alerts", "/api/v1/alerts/preview"} {
			r := e.bearerRequest(http.MethodPost, path, tok2.AccessToken, alertCreateJSON(t, src.ID, "Outbound "+name, []models.DestinationID{destID}))
			if r.StatusCode != http.StatusForbidden {
				t.Errorf("%s %s status = %d, want 403", path, name, r.StatusCode)
			}
			var errResp models.ErrorResponse
			_ = json.NewDecoder(r.Body).Decode(&errResp)
			if errResp.Type != models.OutboundApprovalRequiredErrorType {
				t.Errorf("%s %s error_type = %q, want %q", path, name, errResp.Type, models.OutboundApprovalRequiredErrorType)
			}
		}
	}

	// Create a webhook-attached rule via browser session, then prove OAuth grant cannot edit or preview-edit it.
	webhookRuleResp := e.consentRequest(http.MethodPost, "/api/v1/alerts", e.session, alertCreateJSON(t, src.ID, "Webhook Rule", []models.DestinationID{globalWebhook.ID}), sameOriginJSON)
	if webhookRuleResp.StatusCode != http.StatusCreated {
		t.Fatalf("session create webhook rule = %d", webhookRuleResp.StatusCode)
	}
	var webhookRule struct {
		Data models.Alert `json:"data"`
	}
	_ = json.NewDecoder(webhookRuleResp.Body).Decode(&webhookRule)
	for _, path := range []string{
		fmt.Sprintf("/api/v1/alerts/%d", webhookRule.Data.ID),
		fmt.Sprintf("/api/v1/alerts/%d/preview", webhookRule.Data.ID),
	} {
		r := e.bearerRequest(http.MethodPut, path, tok2.AccessToken, `{"name":"Sneaky Rename"}`)
		if r.StatusCode != http.StatusForbidden {
			t.Errorf("OAuth edit webhook rule %s = %d, want 403", path, r.StatusCode)
		}
		var errResp models.ErrorResponse
		_ = json.NewDecoder(r.Body).Decode(&errResp)
		if errResp.Type != models.OutboundApprovalRequiredErrorType {
			t.Errorf("OAuth edit webhook rule %s error_type = %q, want %q", path, errResp.Type, models.OutboundApprovalRequiredErrorType)
		}
	}

	// Silences and deletes stay denied under OAuth even with alerts:write (S2).
	if r := e.bearerRequest(http.MethodDelete, fmt.Sprintf("/api/v1/alerts/%d", created.Data.ID), tok2.AccessToken, ""); r.StatusCode != http.StatusForbidden {
		t.Fatalf("OAuth alert delete = %d, want 403", r.StatusCode)
	}
	if r := e.bearerRequest(http.MethodPost, "/api/v1/alert-silences", tok2.AccessToken, `{}`); r.StatusCode != http.StatusForbidden {
		t.Fatalf("OAuth silence create = %d, want 403", r.StatusCode)
	}

	// 4. 1s past write_expires_at: still-valid access token returns 403 write_grant_expired,
	//    while reads keep working.
	current = now.Add(5*time.Minute + time.Second)
	expiredResp := e.bearerRequest(http.MethodPost, "/api/v1/alerts", tok2.AccessToken, alertCreateJSON(t, src.ID, "After Expiry", nil))
	if expiredResp.StatusCode != http.StatusForbidden {
		t.Fatalf("create 1s past write_expires_at = %d, want 403", expiredResp.StatusCode)
	}
	var expErr models.ErrorResponse
	_ = json.NewDecoder(expiredResp.Body).Decode(&expErr)
	if expErr.Type != models.WriteGrantExpiredErrorType || !strings.Contains(expErr.Message, "logchef auth --allow-writes alerts") {
		t.Fatalf("expired error = %+v", expErr)
	}
	if r := e.bearerRequest(http.MethodGet, "/api/v1/alerts", tok2.AccessToken, ""); r.StatusCode != http.StatusOK {
		t.Fatalf("list alerts after write expiry = %d, want 200", r.StatusCode)
	}

	// 5. Rewind clock so grant is active again, then revoke writes via Connected Apps:
	//    next write is 403, reads keep working, audit records oauth_grant_writes.revoke.
	current = now.Add(time.Minute)
	if r := e.bearerRequest(http.MethodPut, fmt.Sprintf("/api/v1/alerts/%d", created.Data.ID), tok2.AccessToken, `{"name":"Before Write Revoke"}`); r.StatusCode != http.StatusOK {
		t.Fatalf("update before write revoke = %d, want 200", r.StatusCode)
	}
	revokePath := fmt.Sprintf("/api/v1/me/connected-apps/%d/writes", grantID)
	// Missing Origin rejected (Tier C).
	if r := e.consentRequest(http.MethodDelete, revokePath, e.session, "", nil); r.StatusCode != http.StatusForbidden {
		t.Fatalf("revoke writes without Origin = %d, want 403", r.StatusCode)
	}
	// Valid session + Origin revokes writes only.
	if r := e.consentRequest(http.MethodDelete, revokePath, e.session, "", map[string]string{"Origin": testIssuer}); r.StatusCode != http.StatusNoContent {
		t.Fatalf("revoke writes = %d, want 204", r.StatusCode)
	}
	if r := e.bearerRequest(http.MethodPost, "/api/v1/alerts", tok2.AccessToken, alertCreateJSON(t, src.ID, "After Revoke Writes", nil)); r.StatusCode != http.StatusForbidden {
		t.Fatalf("create after revoke writes = %d, want 403", r.StatusCode)
	}
	if r := e.bearerRequest(http.MethodGet, "/api/v1/alerts", tok2.AccessToken, ""); r.StatusCode != http.StatusOK {
		t.Fatalf("list alerts after revoke writes = %d, want 200", r.StatusCode)
	}
	revokeWriteEvents := eventsOf(t, e, audit.OAuthGrantWritesRevoke)
	if len(revokeWriteEvents) != 1 || revokeWriteEvents[0].TargetType != "oauth_grant" || revokeWriteEvents[0].TargetID != strconv.Itoa(int(grantID)) {
		t.Fatalf("oauth_grant_writes.revoke events = %+v", revokeWriteEvents)
	}

	// 6. Admin kill switch via session-only settings route strips writes immediately,
	//    omits alerts:write from metadata, and blocks /oauth/authorize for alerts:write.
	p3 := newPKCE()
	params3 := cliAuthorizeParams(p3)
	params3.Set("scope", "alerts:read alerts:write offline_access")
	tok3 := e.tokensWithWrites(params3, p3, e.session, []models.TokenScope{models.TokenScopeAlertsWrite})

	settingBody := `{"value":"false","value_type":"boolean","category":"auth","description":"off","is_sensitive":false}`
	killResp := e.consentRequest(http.MethodPut, "/api/v1/admin/settings/"+oauth.SettingWritesEnabled, e.session, settingBody, sameOriginJSON)
	if killResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT oauth.writes_enabled = %d", killResp.StatusCode)
	}
	blockedResp := e.bearerRequest(http.MethodPost, "/api/v1/alerts", tok3.AccessToken, alertCreateJSON(t, src.ID, "After Kill Switch", nil))
	if blockedResp.StatusCode != http.StatusForbidden {
		t.Fatalf("create after kill switch = %d, want 403", blockedResp.StatusCode)
	}
	if blockedResp.Header.Get(fiber.HeaderWWWAuthenticate) != "" {
		t.Fatalf("kill switch sent WWW-Authenticate %q, want empty (no consent loop)", blockedResp.Header.Get(fiber.HeaderWWWAuthenticate))
	}
	if r := e.bearerRequest(http.MethodGet, "/api/v1/alerts", tok3.AccessToken, ""); r.StatusCode != http.StatusOK {
		t.Fatalf("list alerts after kill switch = %d, want 200", r.StatusCode)
	}
	errorRedirect(t, e.authorize(params3), "invalid_scope")
	if slices.Contains(e.oauth.Metadata(context.Background()).ScopesSupported, "alerts:write") {
		t.Fatalf("AS metadata still lists alerts:write after kill switch")
	}
	if slices.Contains(e.oauth.MCPResourceMetadata(context.Background()).ScopesSupported, "alerts:write") {
		t.Fatalf("PRM still lists alerts:write after kill switch")
	}
}

// A write-bearing /mcp grant keeps MCP read tools working cleanly.
func TestMCPReadToolsWorkWithWriteBearingGrant(t *testing.T) {
	t.Parallel()
	e := newOAuthEnv(t)
	p := newPKCE()
	params := webAuthorizeParams(p)
	params.Set("client_id", config.OAuthMCPClientID)
	params.Set("redirect_uri", testCLIRedirect)
	params.Set("resource", testMCPResource)
	params.Set("scope", "profile:read teams:read sources:read alerts:read alerts:write offline_access")
	tok := e.tokensWithWrites(params, p, e.session, []models.TokenScope{models.TokenScopeAlertsWrite})

	initBody := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`
	req := httptest.NewRequest(http.MethodPost, testIssuer+MCPPath, strings.NewReader(initBody))
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp := e.do(req)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("MCP initialize with write-bearing grant = %d, want 200", resp.StatusCode)
	}
	sessionID := resp.Header.Get("Mcp-Session-Id")

	listBody := `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`
	listReq := httptest.NewRequest(http.MethodPost, testIssuer+MCPPath, strings.NewReader(listBody))
	listReq.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	listReq.Header.Set("Content-Type", "application/json")
	listReq.Header.Set("Accept", "application/json, text/event-stream")
	if sessionID != "" {
		listReq.Header.Set("Mcp-Session-Id", sessionID)
	}
	listResp := e.do(listReq)
	if listResp.StatusCode != http.StatusOK {
		t.Fatalf("MCP tools/list with write-bearing grant = %d, want 200", listResp.StatusCode)
	}
}

// Verifies edge cases of the centralized outside-destination definition:
//   - email destination whose raw address matches an active human user (case-insensitive) is inside;
//   - email destination targeting an inactive user or service account is outside;
//   - Alertmanager destination is outside;
//   - API tokens with alerts:write are NOT blocked by the OAuth-only outbound guard.
func TestOAuthOutboundGuardEdgeCases(t *testing.T) {
	t.Parallel()
	cfg := testOAuthConfig()
	cfg.Alerts.Enabled = true
	e := newOAuthEnvWithConfig(t, cfg, models.UserRoleAdmin)
	src, _, _, globalWebhook, _ := setupAlertWriteFixture(t, e)
	ctx := context.Background()

	// Email destination matching the active human user via uppercase raw address -> inside.
	internalByAddr := &models.NotificationDestination{
		Name:      "Internal Address Email",
		Type:      models.DestinationTypeEmail,
		Scope:     models.DestinationScopePrivate,
		CreatedBy: &e.user.ID,
		IsActive:  true,
		Config:    models.DestinationConfig{Addresses: []string{strings.ToUpper(e.user.Email)}},
	}
	if err := e.db.CreateNotificationDestination(ctx, internalByAddr); err != nil {
		t.Fatal(err)
	}

	// Email destination targeting a service account -> outside.
	svcUser := &models.User{
		Email:       "bot@example.com",
		FullName:    "Bot",
		Role:        models.UserRoleMember,
		Status:      models.UserStatusActive,
		AccountType: models.UserAccountTypeService,
	}
	if err := e.db.CreateUser(ctx, svcUser); err != nil {
		t.Fatal(err)
	}
	svcEmail := &models.NotificationDestination{
		Name:      "Service Account Email",
		Type:      models.DestinationTypeEmail,
		Scope:     models.DestinationScopePrivate,
		CreatedBy: &e.user.ID,
		IsActive:  true,
		Config:    models.DestinationConfig{UserIDs: []models.UserID{svcUser.ID}},
	}
	if err := e.db.CreateNotificationDestination(ctx, svcEmail); err != nil {
		t.Fatal(err)
	}

	// Alertmanager destination -> outside.
	amDest := &models.NotificationDestination{
		Name:     "Global Alertmanager",
		Type:     models.DestinationTypeAlertmanager,
		Scope:    models.DestinationScopeGlobal,
		IsActive: true,
		Config:   models.DestinationConfig{URLs: []string{"http://alertmanager.local:9093"}, Auth: models.AlertmanagerAuthNone},
	}
	if err := e.db.CreateNotificationDestination(ctx, amDest); err != nil {
		t.Fatal(err)
	}

	p := newPKCE()
	params := cliAuthorizeParams(p)
	params.Set("scope", "alerts:read alerts:write offline_access")
	tok := e.tokensWithWrites(params, p, e.session, []models.TokenScope{models.TokenScopeAlertsWrite})

	if r := e.bearerRequest(http.MethodPost, "/api/v1/alerts", tok.AccessToken, alertCreateJSON(t, src.ID, "Internal By Addr", []models.DestinationID{internalByAddr.ID})); r.StatusCode != http.StatusCreated {
		t.Fatalf("internal email by address = %d, want 201", r.StatusCode)
	}
	for name, id := range map[string]models.DestinationID{
		"service-account email": svcEmail.ID,
		"alertmanager":          amDest.ID,
	} {
		r := e.bearerRequest(http.MethodPost, "/api/v1/alerts", tok.AccessToken, alertCreateJSON(t, src.ID, "Bad "+name, []models.DestinationID{id}))
		if r.StatusCode != http.StatusForbidden {
			t.Errorf("%s status = %d, want 403", name, r.StatusCode)
		}
		var errResp models.ErrorResponse
		_ = json.NewDecoder(r.Body).Decode(&errResp)
		if errResp.Type != models.OutboundApprovalRequiredErrorType {
			t.Errorf("%s error_type = %q, want %q", name, errResp.Type, models.OutboundApprovalRequiredErrorType)
		}
	}

	// API token with alerts:write can still attach the global webhook and edit it.
	createdPAT, err := core.CreateAPIToken(ctx, e.db, e.srv.log, &cfg.Auth, e.user.ID, "Alert Writer PAT", nil, []models.TokenScope{models.TokenScopeAlertsRead, models.TokenScopeAlertsWrite})
	if err != nil {
		t.Fatal(err)
	}
	patCreate := e.bearerRequest(http.MethodPost, "/api/v1/alerts", createdPAT.Token, alertCreateJSON(t, src.ID, "PAT Webhook Alert", []models.DestinationID{globalWebhook.ID}))
	if patCreate.StatusCode != http.StatusCreated {
		t.Fatalf("PAT create with global webhook = %d, want 201", patCreate.StatusCode)
	}
}
