package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/core"
	"github.com/mr-karan/logchef/internal/core/access"
	"github.com/mr-karan/logchef/internal/oauth"
	"github.com/mr-karan/logchef/pkg/models"
)

var allOAuthWriteAndReadScopes = []models.TokenScope{
	models.TokenScopeProfileRead, models.TokenScopeProfileWrite,
	models.TokenScopeTokensRead, models.TokenScopeTokensWrite,
	models.TokenScopeUsersRead, models.TokenScopeUsersWrite,
	models.TokenScopeTeamsRead, models.TokenScopeTeamsWrite,
	models.TokenScopeSourcesRead, models.TokenScopeSourcesWrite,
	models.TokenScopeLogsRead,
	models.TokenScopeSavedQueriesRead, models.TokenScopeSavedQueriesWrite,
	models.TokenScopeCollectionsRead, models.TokenScopeCollectionsWrite,
	models.TokenScopeAlertsRead, models.TokenScopeAlertsWrite,
	models.TokenScopeDashboardsRead, models.TokenScopeDashboardsWrite,
	models.TokenScopeQuerySharesRead, models.TokenScopeQuerySharesWrite,
	models.TokenScopeSettingsRead, models.TokenScopeSettingsWrite,
	models.TokenScopeReportsRead, models.TokenScopeReportsWrite,
	models.TokenScopeSavedViewsRead, models.TokenScopeSavedViewsWrite,
	models.TokenScopeDestinationsRead, models.TokenScopeDestinationsWrite,
	models.TokenScopeAuditRead,
}

// newFullOAuthEnv starts a server with every conditional route registered,
// signed in as a global admin.
func newFullOAuthEnv(t *testing.T) *oauthEnv {
	t.Helper()
	cfg := testOAuthConfig()
	cfg.Alerts.Enabled = true
	cfg.Alerts.DefaultLookback = 5 * time.Minute
	cfg.Reports = config.ReportsConfig{Enabled: true, QueryBudget: 5 * time.Minute, MaxConcurrentRuns: 2}
	cfg.Auth.Local.Enabled = true
	return newOAuthEnvWithConfig(t, cfg, models.UserRoleAdmin)
}

// attachWriteScopedOAuth wires a test OAuth bearer token holding every read and
// write scope for user, so 403 responses in S1/S2 tests come from principal or
// action gating rather than missing token scopes.
func attachWriteScopedOAuth(e *oauthEnv, bearer string, user *models.User) {
	e.srv.authenticateOAuth = func(ctx context.Context, raw string) (*oauth.AccessToken, error) {
		if raw == bearer {
			return &oauth.AccessToken{
				Principal: access.OAuthPrincipal(user, 999, models.OAuthClientID(config.OAuthCLIClientID), allOAuthWriteAndReadScopes),
				ExpiresAt: time.Now().Add(10 * time.Minute),
			}, nil
		}
		return e.oauth.AuthenticateAccessToken(ctx, raw, oauth.ResourceAPI)
	}
}

func (e *oauthEnv) doRequest(method, path, body, bearer, sessionCookie string, headers map[string]string) (status int, hdr http.Header, raw []byte) {
	e.t.Helper()
	var reader io.Reader = http.NoBody
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, testIssuer+path, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if sessionCookie != "" {
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sessionCookie})
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp := e.do(req)
	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatalf("read %s %s body: %v", method, path, err)
	}
	return resp.StatusCode, resp.Header, bodyBytes
}

// TestOAuthDelegatedAdminMutationMatrix verifies RFC 0012 S1 + S2 end-to-end:
// an OAuth principal minted for a global admin (holding every write scope) gets
// 403 when mutating another user's alert, saved query, dashboard, silence,
// collection item, destination, or report, while the same admin's browser
// session gets 2xx.
func TestOAuthDelegatedAdminMutationMatrix(t *testing.T) {
	t.Parallel()
	const oauthToken = "oauth-admin-all-writes"

	e := newFullOAuthEnv(t)
	attachWriteScopedOAuth(e, oauthToken, e.user)
	ctx := context.Background()

	other := mkTestUser(t, e.db, "other-owner@test.dev", models.UserRoleMember)
	// teamA has both admin and other (so source/team access passes and only S1/S2 gates writes).
	// teamB has only other.
	teamA, srcA := mkTestTeam(t, e.db, "matrix-team-a", e.user, other)
	teamB, srcB := mkTestTeam(t, e.db, "matrix-team-b", other)
	otherSession := access.SessionPrincipal(other)

	// 1. Alert owned by other on srcA (with an active firing history entry for resolve).
	var createAlertReq models.CreateAlertRequest
	if err := json.Unmarshal([]byte(alertBody(srcA.ID, "other-alert")), &createAlertReq); err != nil {
		t.Fatal(err)
	}
	otherAlert, err := core.CreateAlert(ctx, e.db, e.srv.datasources, e.srv.log, srcA.ID, other, &createAlertReq, nil)
	if err != nil {
		t.Fatalf("CreateAlert(other): %v", err)
	}
	if _, err := e.db.InsertAlertHistory(ctx, otherAlert.ID, "", nil, models.AlertStatusTriggered, nil, "firing", nil); err != nil {
		t.Fatalf("InsertAlertHistory: %v", err)
	}

	// 2. Saved queries owned by other on srcA.
	sqContent := fmt.Sprintf(`{"version":1,"sourceId":%d,"limit":50,"content":"SELECT 1","variables":[]}`, srcA.ID)
	otherQuery, err := e.db.CreateSavedQuery(ctx, srcA.ID, nil, "other-query", "", models.QueryLanguageClickHouseSQL, models.SavedQueryEditorModeNative, sqContent, &other.ID)
	if err != nil {
		t.Fatalf("CreateSavedQuery(other): %v", err)
	}
	otherQueryForAdd, err := e.db.CreateSavedQuery(ctx, srcA.ID, nil, "other-query-add", "", models.QueryLanguageClickHouseSQL, models.SavedQueryEditorModeNative, sqContent, &other.ID)
	if err != nil {
		t.Fatalf("CreateSavedQuery(other add): %v", err)
	}
	otherQueryForPin, err := e.db.CreateSavedQuery(ctx, srcA.ID, nil, "other-query-pin", "", models.QueryLanguageClickHouseSQL, models.SavedQueryEditorModeNative, sqContent, &other.ID)
	if err != nil {
		t.Fatalf("CreateSavedQuery(other pin): %v", err)
	}
	otherQueryForRemove, err := e.db.CreateSavedQuery(ctx, srcA.ID, nil, "other-query-remove", "", models.QueryLanguageClickHouseSQL, models.SavedQueryEditorModeNative, sqContent, &other.ID)
	if err != nil {
		t.Fatalf("CreateSavedQuery(other remove): %v", err)
	}
	otherQueryForReport, err := e.db.CreateSavedQuery(ctx, srcA.ID, nil, "other-query-report", "", models.QueryLanguageClickHouseSQL, models.SavedQueryEditorModeNative, sqContent, &other.ID)
	if err != nil {
		t.Fatalf("CreateSavedQuery(other report): %v", err)
	}

	// 3. Dashboard owned by other on teamA.
	dashPanelsA := fmt.Sprintf(`{"version":2,"tabs":[{"id":"main","title":"Main","layout":[{"id":"p","x":0,"y":0,"w":6,"h":2}]}],"panels":[{"id":"p","kind":"query","title":"Errors","team_id":%d,"source_id":%d,"query":{"mode":"count","language":"logchefql","text":"level=\"error\""},"viz":{"type":"stat"}}]}`, teamA.ID, srcA.ID)
	dashPanelsB := fmt.Sprintf(`{"version":2,"tabs":[{"id":"main","title":"Main","layout":[{"id":"p","x":0,"y":0,"w":6,"h":2}]}],"panels":[{"id":"p","kind":"query","title":"Errors","team_id":%d,"source_id":%d,"query":{"mode":"count","language":"logchefql","text":"level=\"error\""},"viz":{"type":"stat"}}]}`, teamB.ID, srcB.ID)
	otherDash, err := core.CreateDashboard(ctx, e.db, e.srv.log, otherSession, &models.CreateDashboardRequest{
		Name: "other-dash", Panels: json.RawMessage(dashPanelsA),
	})
	if err != nil {
		t.Fatalf("CreateDashboard(other): %v", err)
	}

	// 4. Silence owned by other on srcA.
	var silenceReq models.AlertSilenceRequest
	if err := json.Unmarshal([]byte(silenceBody(srcA.ID)), &silenceReq); err != nil {
		t.Fatal(err)
	}
	otherSilence, err := core.CreateSilenceForPrincipal(ctx, e.db, e.srv.log, otherSession, &silenceReq, time.Now(), nil)
	if err != nil {
		t.Fatalf("CreateSilenceForPrincipal(other): %v", err)
	}

	// 5. Collections:
	// - adminColl owned by admin, with a pin to otherQueryForPin (for pin->managed test)
	// - otherColl owned by other, with admin as plain member and a managed link to otherQueryForRemove
	adminColl, err := core.CreateCollection(ctx, e.db, e.srv.log, "Admin Coll", "", e.user.ID, nil)
	if err != nil {
		t.Fatalf("CreateCollection(admin): %v", err)
	}
	if _, _, err := core.AddCollectionItem(ctx, e.db, e.srv.log, adminColl.ID, access.SessionPrincipal(e.user), otherQueryForPin.ID, 0, models.CollectionLinkPin, nil); err != nil {
		t.Fatalf("AddCollectionItem(pin): %v", err)
	}
	otherColl, err := core.CreateCollection(ctx, e.db, e.srv.log, "Other Coll", "", other.ID, nil)
	if err != nil {
		t.Fatalf("CreateCollection(other): %v", err)
	}
	if _, err := core.AddCollectionMember(ctx, e.db, e.srv.log, otherColl.ID, other.ID, e.user.ID, models.CollectionRoleMember, nil); err != nil {
		t.Fatalf("AddCollectionMember(admin as member): %v", err)
	}
	if _, _, err := core.AddCollectionItem(ctx, e.db, e.srv.log, otherColl.ID, otherSession, otherQueryForRemove.ID, 0, models.CollectionLinkManaged, nil); err != nil {
		t.Fatalf("AddCollectionItem(other managed): %v", err)
	}

	// 6. Destination owned by other (private).
	otherDest, err := core.CreateDestination(ctx, e.db, otherSession, &models.DestinationRequest{
		Name: "other-priv-hook", Type: models.DestinationTypeWebhook, Scope: models.DestinationScopePrivate,
		Secret: "https://hooks.example.com/services/other-priv",
	}, nil)
	if err != nil {
		t.Fatalf("CreateDestination(other): %v", err)
	}

	// 7. Reports: one owned by other, and one orphaned report for claim.
	var repIn core.ReportInput
	if err := json.Unmarshal([]byte(reportBody("other-report", otherQueryForReport)), &repIn); err != nil {
		t.Fatal(err)
	}
	otherReport, err := core.CreateReport(ctx, e.db, otherSession, &repIn, nil)
	if err != nil {
		t.Fatalf("CreateReport(other): %v", err)
	}
	orphanReport := &models.Report{
		Name:         "orphan-report",
		SourceKind:   models.ReportSourceSavedQuery,
		SavedQueryID: &otherQueryForReport.ID,
		Schedule:     models.ReportSchedule{Frequency: models.ReportDaily, Hour: new(9)},
		Timezone:     "UTC",
		TimeRange:    "24h",
		RangeAnchor:  models.ReportAnchorSendTime,
		MaxRows:      25,
	}
	if err := e.db.CreateReport(ctx, orphanReport); err != nil {
		t.Fatalf("CreateReport(orphan): %v", err)
	}

	// Verify saved-query permission flags reflect principal (not raw user.Role).
	for _, tc := range []struct {
		name     string
		bearer   string
		cookie   string
		wantEdit bool
	}{
		{"oauth admin sees can_edit=false", oauthToken, "", false},
		{"session admin sees can_edit=true", "", e.session, true},
	} {
		status, _, raw := e.doRequest(http.MethodGet, fmt.Sprintf("/api/v1/saved-queries/%d", otherQuery.ID), "", tc.bearer, tc.cookie, nil)
		if status != http.StatusOK {
			t.Fatalf("%s: status %d body %s", tc.name, status, raw)
		}
		var env struct {
			Data struct {
				CanEdit   bool `json:"can_edit"`
				CanDelete bool `json:"can_delete"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatalf("%s: decode: %v", tc.name, err)
		}
		if env.Data.CanEdit != tc.wantEdit || env.Data.CanDelete != tc.wantEdit {
			t.Errorf("%s: can_edit=%v can_delete=%v, want %v", tc.name, env.Data.CanEdit, env.Data.CanDelete, tc.wantEdit)
		}
	}

	dashHeaders := map[string]string{models.DashboardSchemaHeader: "2"}
	updatedSilenceBody := silenceBody(srcA.ID)
	updatedSilenceBody = updatedSilenceBody[:len(updatedSilenceBody)-1] + `,"comment":"extended"}`

	cases := []struct {
		name            string
		method          string
		path            string
		body            string
		headers         map[string]string
		wantOAuthStatus int
	}{
		// Alerts: update + preview are GrantDirect (403 from S1); resolve + delete are GrantWithApproval (403 from S2 + S1).
		{
			name:            "alert update preview (other)",
			method:          http.MethodPut,
			path:            fmt.Sprintf("/api/v1/alerts/%d/preview", otherAlert.ID),
			body:            `{"name":"renamed preview","threshold_value":20}`,
			wantOAuthStatus: http.StatusForbidden,
		},
		{
			name:            "alert update (other)",
			method:          http.MethodPut,
			path:            fmt.Sprintf("/api/v1/alerts/%d", otherAlert.ID),
			body:            `{"name":"renamed","threshold_value":20}`,
			wantOAuthStatus: http.StatusForbidden,
		},
		{
			name:            "alert resolve (other)",
			method:          http.MethodPost,
			path:            fmt.Sprintf("/api/v1/alerts/%d/resolve", otherAlert.ID),
			body:            `{"message":"fixed"}`,
			wantOAuthStatus: http.StatusForbidden,
		},
		{
			name:            "alert delete (other)",
			method:          http.MethodDelete,
			path:            fmt.Sprintf("/api/v1/alerts/%d", otherAlert.ID),
			wantOAuthStatus: http.StatusForbidden,
		},
		// Saved queries: update is GrantDirect (403 from S1); delete is GrantWithApproval (403 from S2 + S1).
		{
			name:            "saved query update (other)",
			method:          http.MethodPut,
			path:            fmt.Sprintf("/api/v1/saved-queries/%d", otherQuery.ID),
			body:            `{"name":"renamed"}`,
			wantOAuthStatus: http.StatusForbidden,
		},
		{
			name:            "saved query delete (other)",
			method:          http.MethodDelete,
			path:            fmt.Sprintf("/api/v1/saved-queries/%d", otherQuery.ID),
			wantOAuthStatus: http.StatusForbidden,
		},
		// Dashboards: create foreign team + update other's dashboard are GrantDirect (403 from S1); delete is GrantWithApproval.
		{
			name:            "dashboard create targeting foreign team",
			method:          http.MethodPost,
			path:            "/api/v1/dashboards",
			body:            fmt.Sprintf(`{"name":"team-b-dash","panels":%s}`, dashPanelsB),
			headers:         dashHeaders,
			wantOAuthStatus: http.StatusForbidden,
		},
		{
			name:            "dashboard update (other)",
			method:          http.MethodPut,
			path:            fmt.Sprintf("/api/v1/dashboards/%d", otherDash.ID),
			body:            fmt.Sprintf(`{"name":"renamed-dash","revision":%d,"panels":%s}`, otherDash.Revision, dashPanelsA),
			headers:         dashHeaders,
			wantOAuthStatus: http.StatusForbidden,
		},
		{
			name:            "dashboard delete (other)",
			method:          http.MethodDelete,
			path:            fmt.Sprintf("/api/v1/dashboards/%d", otherDash.ID),
			wantOAuthStatus: http.StatusForbidden,
		},
		// Silences: GrantDenied (S2) + S1 editableSilence.
		{
			name:            "silence update (other)",
			method:          http.MethodPut,
			path:            fmt.Sprintf("/api/v1/alert-silences/%d", otherSilence.ID),
			body:            updatedSilenceBody,
			wantOAuthStatus: http.StatusForbidden,
		},
		{
			name:            "silence delete (other)",
			method:          http.MethodDelete,
			path:            fmt.Sprintf("/api/v1/alert-silences/%d", otherSilence.ID),
			wantOAuthStatus: http.StatusForbidden,
		},
		// Collection items: add managed & remove non-curator are GrantDirect (403 from S1); convert pin->managed is GrantWithApproval (S2 + S1).
		{
			name:            "collection item add managed (other's query)",
			method:          http.MethodPost,
			path:            fmt.Sprintf("/api/v1/collections/%d/items", adminColl.ID),
			body:            fmt.Sprintf(`{"saved_query_id":%d,"kind":"managed"}`, otherQueryForAdd.ID),
			wantOAuthStatus: http.StatusForbidden,
		},
		{
			name:            "collection item convert pin to managed (other's query)",
			method:          http.MethodPut,
			path:            fmt.Sprintf("/api/v1/collections/%d/items/%d", adminColl.ID, otherQueryForPin.ID),
			body:            `{"kind":"managed"}`,
			wantOAuthStatus: http.StatusForbidden,
		},
		{
			name:            "collection item remove managed (other's query as non-curator)",
			method:          http.MethodDelete,
			path:            fmt.Sprintf("/api/v1/collections/%d/items/%d", otherColl.ID, otherQueryForRemove.ID),
			wantOAuthStatus: http.StatusForbidden,
		},
		// Destinations: GrantDenied (S2) + S1 canEditDestination.
		{
			name:            "destination update (other)",
			method:          http.MethodPut,
			path:            fmt.Sprintf("/api/v1/notification-destinations/%d", otherDest.ID),
			body:            `{"name":"renamed-hook","type":"webhook","scope":"private"}`,
			wantOAuthStatus: http.StatusForbidden,
		},
		{
			name:            "destination delete (other)",
			method:          http.MethodDelete,
			path:            fmt.Sprintf("/api/v1/notification-destinations/%d", otherDest.ID),
			wantOAuthStatus: http.StatusForbidden,
		},
		// Reports: create/delete are Tier B GrantDenied (amendment a); claim is GrantWithApproval;
		// update on other's report is GrantDirect and masked as 404 by GetReportForEditor (S1).
		{
			name:            "report create (Tier B GrantDenied)",
			method:          http.MethodPost,
			path:            "/api/v1/reports",
			body:            reportBody("new-report", otherQueryForReport),
			wantOAuthStatus: http.StatusForbidden,
		},
		{
			name:            "report claim (GrantWithApproval)",
			method:          http.MethodPost,
			path:            fmt.Sprintf("/api/v1/reports/%d/claim", orphanReport.ID),
			wantOAuthStatus: http.StatusForbidden,
		},
		{
			name:            "report update (other)",
			method:          http.MethodPut,
			path:            fmt.Sprintf("/api/v1/reports/%d", otherReport.Report.ID),
			body:            reportBody("renamed-report", otherQueryForReport),
			wantOAuthStatus: http.StatusNotFound,
		},
		{
			name:            "report delete (other, Tier B GrantDenied)",
			method:          http.MethodDelete,
			path:            fmt.Sprintf("/api/v1/reports/%d", otherReport.Report.ID),
			wantOAuthStatus: http.StatusForbidden,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			oauthStatus, oauthHdr, oauthRaw := e.doRequest(tc.method, tc.path, tc.body, oauthToken, "", tc.headers)
			if oauthStatus != tc.wantOAuthStatus {
				t.Fatalf("OAuth admin %s %s: status = %d, want %d (body=%s)", tc.method, tc.path, oauthStatus, tc.wantOAuthStatus, oauthRaw)
			}
			if strings.Contains(oauthHdr.Get(fiber.HeaderWWWAuthenticate), "insufficient_scope") {
				t.Fatalf("OAuth admin %s %s failed with insufficient_scope (%q); want S1/S2 denial",
					tc.method, tc.path, oauthHdr.Get(fiber.HeaderWWWAuthenticate))
			}

			sessStatus, _, sessRaw := e.doRequest(tc.method, tc.path, tc.body, "", e.session, tc.headers)
			if sessStatus < 200 || sessStatus >= 300 {
				t.Fatalf("Session admin %s %s: status = %d, want 2xx (body=%s)", tc.method, tc.path, sessStatus, sessRaw)
			}
		})
	}
}

// TestOAuthAdminDestinationsListReturnsOnlyUsable verifies that GET
// /api/v1/notification-destinations under an admin's OAuth token strips global
// admin bypass and returns only destinations usable by the principal (own
// private, own team, and global) in summary form, while the admin's session
// continues to list every destination.
func TestOAuthAdminDestinationsListReturnsOnlyUsable(t *testing.T) {
	t.Parallel()
	e := newOAuthEnvWithConfig(t, testOAuthConfig(), models.UserRoleAdmin)
	ctx := context.Background()

	other := mkTestUser(t, e.db, "dest-other@test.dev", models.UserRoleMember)
	teamA, _ := mkTestTeam(t, e.db, "dest-team-a", e.user)
	teamB, _ := mkTestTeam(t, e.db, "dest-team-b", other)
	adminSess := access.SessionPrincipal(e.user)
	otherSess := access.SessionPrincipal(other)

	seed := []struct {
		principal access.Principal
		req       models.DestinationRequest
	}{
		{adminSess, models.DestinationRequest{Name: "admin-private", Type: models.DestinationTypeWebhook, Scope: models.DestinationScopePrivate, Secret: "https://hooks.example.com/1"}},
		{otherSess, models.DestinationRequest{Name: "other-private", Type: models.DestinationTypeWebhook, Scope: models.DestinationScopePrivate, Secret: "https://hooks.example.com/2"}},
		{adminSess, models.DestinationRequest{Name: "team-a-dest", Type: models.DestinationTypeWebhook, Scope: models.DestinationScopeTeam, TeamID: &teamA.ID, Secret: "https://hooks.example.com/3"}},
		{adminSess, models.DestinationRequest{Name: "team-b-dest", Type: models.DestinationTypeWebhook, Scope: models.DestinationScopeTeam, TeamID: &teamB.ID, Secret: "https://hooks.example.com/4"}},
		{adminSess, models.DestinationRequest{Name: "global-dest", Type: models.DestinationTypeWebhook, Scope: models.DestinationScopeGlobal, Secret: "https://hooks.example.com/5"}},
	}
	for _, s := range seed {
		if _, err := core.CreateDestination(ctx, e.db, s.principal, &s.req, nil); err != nil {
			t.Fatalf("CreateDestination(%s): %v", s.req.Name, err)
		}
	}

	// Real OAuth CLI token with destinations:read.
	oauthResp := e.apiGet("/api/v1/notification-destinations", e.cliSignIn("destinations:read"))
	if oauthResp.StatusCode != http.StatusOK {
		t.Fatalf("OAuth list destinations status %d, want 200", oauthResp.StatusCode)
	}
	var oauthBody struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.NewDecoder(oauthResp.Body).Decode(&oauthBody); err != nil {
		t.Fatalf("decode oauth list: %v", err)
	}
	var oauthNames []string
	for _, row := range oauthBody.Data {
		name, _ := row["name"].(string)
		scope, _ := row["scope"].(string)
		oauthNames = append(oauthNames, name)
		keys := slices.Sorted(maps.Keys(row))
		want := []string{"id", "is_active", "name", "scope", "type"}
		if scope == string(models.DestinationScopeTeam) {
			want = []string{"id", "is_active", "name", "scope", "team_id", "type"}
		}
		if !slices.Equal(keys, want) {
			t.Errorf("summary keys for %s = %v, want %v", name, keys, want)
		}
	}
	slices.Sort(oauthNames)
	if want := []string{"admin-private", "global-dest", "team-a-dest"}; !slices.Equal(oauthNames, want) {
		t.Fatalf("OAuth admin destinations = %v, want %v", oauthNames, want)
	}

	// Same admin's browser session still sees all 5 destinations.
	sessStatus, _, sessRaw := e.doRequest(http.MethodGet, "/api/v1/notification-destinations", "", "", e.session, nil)
	if sessStatus != http.StatusOK {
		t.Fatalf("session list destinations status %d: %s", sessStatus, sessRaw)
	}
	var sessBody struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(sessRaw, &sessBody); err != nil {
		t.Fatalf("decode session list: %v", err)
	}
	if len(sessBody.Data) != 5 {
		t.Fatalf("session admin destinations = %d, want 5", len(sessBody.Data))
	}
}

// oauthActionTableProblems checks that every mutating /api/v1 route in routes
// has an entry in table, every table entry matches a live route, and every
// audited route's ActionID matches its Fiber route name.
func oauthActionTableProblems(routes []fiber.Route, table map[oauth.RouteKey]oauth.Action) []string {
	var problems []string
	seen := make(map[oauth.RouteKey]bool, len(table))
	for i := range routes {
		r := &routes[i]
		if !strings.HasPrefix(r.Path, "/api/v1/") && r.Path != "/api/v1" {
			continue
		}
		if !oauth.IsMutatingMethod(r.Method) {
			continue
		}
		key := oauth.NewRouteKey(r.Method, r.Path)
		act, ok := table[key]
		if !ok {
			problems = append(problems, fmt.Sprintf("%s has no entry in internal/oauth/actions.go", key))
			continue
		}
		seen[key] = true
		if r.Name != "" && act.ID != oauth.ActionID(r.Name) {
			problems = append(problems, fmt.Sprintf("%s action ID = %q, want route audit name %q", key, act.ID, r.Name))
		}
	}
	for key := range table {
		if !seen[key] {
			problems = append(problems, fmt.Sprintf("stale entry %s in internal/oauth/actions.go matches no /api/v1 route", key))
		}
	}
	slices.Sort(problems)
	return problems
}

func fillRouteParams(routePath string, teamID models.TeamID, sourceID models.SourceID) string {
	parts := strings.Split(routePath, "/")
	for i, p := range parts {
		if !strings.HasPrefix(p, ":") {
			continue
		}
		switch p {
		case ":teamID":
			parts[i] = strconv.Itoa(int(teamID))
		case ":sourceID":
			parts[i] = strconv.Itoa(int(sourceID))
		default:
			parts[i] = "1"
		}
	}
	out := strings.Join(parts, "/")
	if len(out) > 1 {
		out = strings.TrimRight(out, "/")
	}
	return out
}

// TestEveryMutatingAPIRouteHasOAuthActionAndFailsClosed walks app.GetRoutes(true)
// to enforce two RFC 0012 S2 invariants:
//  1. Every mutating /api/v1 route has a matching entry in internal/oauth/actions.go
//     (and adding a route without one fails the check).
//  2. Under an OAuth principal holding every write scope, every non-GrantDirect
//     mutating /api/v1 route fails closed (403 on requireAuth routes; 401 on
//     session-only routes), while unlisted routes also return 403 for OAuth and
//     keep working for sessions and API tokens.
func TestEveryMutatingAPIRouteHasOAuthActionAndFailsClosed(t *testing.T) {
	t.Parallel()
	const oauthToken = "oauth-walk-all-writes"

	e := newFullOAuthEnv(t)
	attachWriteScopedOAuth(e, oauthToken, e.user)
	team, src := mkTestTeam(t, e.db, "walk-team", e.user)

	routes := e.srv.app.GetRoutes(true)
	table := oauth.RouteActions()
	for _, p := range oauthActionTableProblems(routes, table) {
		t.Error(p)
	}

	// Adding an unlisted mutating /api/v1 route must fail the completeness check.
	withUnlisted := append(slices.Clone(routes), fiber.Route{Method: fiber.MethodPost, Path: "/api/v1/unlisted-widget"})
	if got := oauthActionTableProblems(withUnlisted, table); len(got) != 1 || !strings.Contains(got[0], "POST /api/v1/unlisted-widget has no entry") {
		t.Errorf("unlisted route check = %q, want 1 missing-entry error", got)
	}
	// A stale entry in the table must fail too.
	withStale := maps.Clone(table)
	withStale["DELETE /api/v1/removed-widget"] = oauth.Action{ID: "widget.delete", Disposition: oauth.GrantDenied}
	if got := oauthActionTableProblems(routes, withStale); len(got) != 1 || !strings.Contains(got[0], "stale entry DELETE /api/v1/removed-widget") {
		t.Errorf("stale entry check = %q, want 1 stale-entry error", got)
	}

	// Browser-session-only mutating routes refuse any Authorization header with 401
	// session_required in requireSession before any OAuth token is parsed.
	sessionOnlyRoutes := map[oauth.RouteKey]bool{
		"PUT /api/v1/me/password":                                       true,
		"POST /api/v1/me/tokens":                                        true,
		"DELETE /api/v1/me/tokens/:tokenID":                             true,
		"POST /api/v1/admin/users":                                      true,
		"PUT /api/v1/admin/users/:userID":                               true,
		"DELETE /api/v1/admin/users/:userID":                            true,
		"POST /api/v1/admin/users/:userID/password":                     true,
		"POST /api/v1/admin/service-accounts":                           true,
		"DELETE /api/v1/admin/service-accounts/:userID":                 true,
		"POST /api/v1/admin/service-accounts/:userID/tokens":            true,
		"DELETE /api/v1/admin/service-accounts/:userID/tokens/:tokenID": true,
		"POST /api/v1/admin/service-accounts/:userID/teams":             true,
		"DELETE /api/v1/admin/service-accounts/:userID/teams/:teamID":   true,
		"PUT /api/v1/admin/settings/:key":                               true,
		"DELETE /api/v1/admin/settings/:key":                            true,
		"POST /api/v1/admin/settings/test-email":                        true,
		"POST /api/v1/ask-chef/turns":                                   true,
		"POST /api/v1/oauth/requests/:requestID/decision":               true,
		"DELETE /api/v1/me/connected-apps/:grantID":                     true,
		"DELETE /api/v1/me/connected-apps/:grantID/writes":              true,
	}
	// Public/cookie session lifecycle routes do not authenticate OAuth bearers.
	authLifecycleRoutes := map[oauth.RouteKey]bool{
		"POST /api/v1/auth/local/login": true,
		"POST /api/v1/auth/logout":      true,
	}

	checked403 := 0
	checked401 := 0
	for i := range routes {
		r := &routes[i]
		if !strings.HasPrefix(r.Path, "/api/v1/") && r.Path != "/api/v1" {
			continue
		}
		if !oauth.IsMutatingMethod(r.Method) {
			continue
		}
		key := oauth.NewRouteKey(r.Method, r.Path)
		act, ok := oauth.LookupRouteAction(r.Method, r.Path)
		if !ok {
			t.Fatalf("missing table entry for %s", key)
		}
		if act.Disposition == oauth.GrantDirect {
			continue
		}
		if authLifecycleRoutes[key] {
			continue
		}
		target := fillRouteParams(r.Path, team.ID, src.ID)
		status, hdr, raw := e.doRequest(r.Method, target, `{}`, oauthToken, "", nil)
		if sessionOnlyRoutes[key] {
			if status != http.StatusUnauthorized {
				t.Errorf("session-only %s (%s): status = %d, want 401 (body=%s)", key, target, status, raw)
			}
			if !strings.Contains(string(raw), string(models.SessionRequiredErrorType)) {
				t.Errorf("session-only %s (%s): body = %s, want error_type %q", key, target, raw, models.SessionRequiredErrorType)
			}
			checked401++
			continue
		}
		if status != http.StatusForbidden {
			t.Errorf("non-GrantDirect (%s) %s (%s): status = %d, want 403 (body=%s)", act.Disposition, key, target, status, raw)
		}
		if strings.Contains(hdr.Get(fiber.HeaderWWWAuthenticate), "insufficient_scope") {
			t.Errorf("%s failed with insufficient_scope (%q); want S2 action denial", key, hdr.Get(fiber.HeaderWWWAuthenticate))
		}
		checked403++
	}
	if checked403 != 42 || checked401 != 20 {
		t.Errorf("live route walk checked %d 403 routes and %d 401 routes, want 42 and 20", checked403, checked401)
	}

	// Read-only GrantDirect POST routes continue working for real OAuth tokens.
	validatePath := fmt.Sprintf("/api/v1/teams/%d/sources/%d/logchefql/validate", team.ID, src.ID)
	validateStatus, _, validateRaw := e.doRequest(http.MethodPost, validatePath, `{"query":"level=\"error\""}`, e.cliSignIn("logs:read"), "", nil)
	if validateStatus != http.StatusOK {
		t.Fatalf("OAuth logs:read POST %s: status = %d, want 200 (body=%s)", validatePath, validateStatus, validateRaw)
	}

	// Unlisted mutating routes (both per-route and group-level requireAuth) fail
	// closed (403) for OAuth while sessions and API tokens short-circuit untouched.
	unlistedApp := fiber.New()
	unlistedAPI := newOAuthActionRouter(unlistedApp.Group("/api/v1"), e.srv.requireAuth, e.srv.requireOAuthAction)
	unlistedAPI.Post("/test-unlisted-direct", e.srv.requireAuth, func(c fiber.Ctx) error {
		return SendSuccess(c, fiber.StatusOK, fiber.Map{"ok": true})
	})
	unlistedAPI.Group("/test-unlisted-group", e.srv.requireAuth).Post("/item", func(c fiber.Ctx) error {
		return SendSuccess(c, fiber.StatusOK, fiber.Map{"ok": true})
	})
	pat, err := core.CreateAPIToken(context.Background(), e.db, e.srv.log, &e.cfg.Auth, e.user.ID, "s2-pat", nil, []models.TokenScope{models.TokenScopeProfileRead})
	if err != nil {
		t.Fatalf("CreateAPIToken: %v", err)
	}
	doUnlisted := func(path, bearer, sessionCookie string) int {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, testIssuer+path, strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if sessionCookie != "" {
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sessionCookie})
		}
		resp, err := doTest(unlistedApp, req)
		if err != nil {
			t.Fatalf("doTest(%s): %v", path, err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}
	for _, path := range []string{"/api/v1/test-unlisted-direct", "/api/v1/test-unlisted-group/item"} {
		if status := doUnlisted(path, oauthToken, ""); status != http.StatusForbidden {
			t.Errorf("unlisted %s under OAuth: status = %d, want 403", path, status)
		}
		if status := doUnlisted(path, "", e.session); status != http.StatusOK {
			t.Errorf("unlisted %s under session: status = %d, want 200", path, status)
		}
		if status := doUnlisted(path, pat.Token, ""); status != http.StatusOK {
			t.Errorf("unlisted %s under API token: status = %d, want 200", path, status)
		}
	}
}
