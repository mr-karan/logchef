package server

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"testing"

	"github.com/gofiber/fiber/v3"

	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/oauth"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

// oauthTxAuditRoutes are the browser OAuth routes that
// TestOAuthConsentAndRevokeRollBackWithTheirAuditEvent covers.
var oauthTxAuditRoutes = []txAuditCase{
	{name: "consent decision", route: "POST /api/v1/oauth/requests/:requestID/decision"},
	{name: "connected app revoke", route: "DELETE /api/v1/me/connected-apps/:grantID"},
	{name: "connected app write revoke", route: "DELETE /api/v1/me/connected-apps/:grantID/writes"},
}

// newFaultyOAuthEnv is newOAuthEnv on db, with audit inserts that fail when
// armed.
func newFaultyOAuthEnv(t *testing.T, db store.Store) (*oauthEnv, *faultyAuditStore) {
	t.Helper()
	cfg := testOAuthConfig()
	faults := &faultyAuditStore{Store: db}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	rec := testAuditRecorder(t, faults)
	oauthServer, err := oauth.New(cfg, faults, rec, log)
	if err != nil {
		t.Fatalf("oauth.New: %v", err)
	}
	e := &oauthEnv{t: t, db: db, oauth: oauthServer, cfg: cfg,
		srv: startTestServer(t, ServerOptions{Config: cfg, SQLite: faults, Audit: rec, OAuth: oauthServer, Logger: log})}
	e.user, e.session = e.newSessionUserWithRole("user@example.com", models.UserRoleMember)
	return e, faults
}

// A consent decision or a Connected Apps revoke whose audit insert fails
// rolls back: the request stays pending with no grant and no code, the
// grant stays active, the answer is a 503 without Retry-After, and one
// failure event is stored.
func TestOAuthConsentAndRevokeRollBackWithTheirAuditEvent(t *testing.T) {
	t.Parallel()
	forEachBackend(t, func(t *testing.T, _ string, db store.Store, raw *sql.DB) {
		e, faults := newFaultyOAuthEnv(t, db)
		ctx := context.Background()
		count := func(query string, args ...any) int {
			t.Helper()
			var n int
			if err := raw.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
				t.Fatalf("%s: %v", query, err)
			}
			return n
		}
		decided := func(id string) int {
			return count(`SELECT count(*) FROM oauth_auth_requests WHERE id = $1 AND (decided_at IS NOT NULL OR code_hash IS NOT NULL OR grant_id IS NOT NULL)`, id)
		}
		failures := func(action audit.Action) int {
			return count(`SELECT count(*) FROM audit_events WHERE action = $1 AND outcome = 'failure' AND status = 503`, string(action))
		}
		want503 := func(resp *testResponse) {
			t.Helper()
			if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get(fiber.HeaderRetryAfter) != "" {
				t.Fatalf("status %d Retry-After %q, want 503 without Retry-After", resp.StatusCode, resp.Header.Get(fiber.HeaderRetryAfter))
			}
		}

		for _, approve := range []bool{true, false} {
			action, body := audit.OAuthConsentApprove, `{"approve":true}`
			if !approve {
				action, body = audit.OAuthConsentDeny, `{"approve":false}`
			}
			p := newPKCE()
			id := e.startRequest(cliAuthorizeParams(p))
			grants := count(`SELECT count(*) FROM oauth_grants`)
			faults.arm(auditFault{tx: true, action: string(action)})
			want503(e.consentRequest(http.MethodPost, "/api/v1/oauth/requests/"+id+"/decision", e.session, body, sameOriginJSON))
			faults.disarm()
			if decided(id) != 0 || count(`SELECT count(*) FROM oauth_grants`) != grants {
				t.Fatalf("%s: the rolled-back decision left a decision, code or grant", action)
			}
			if failures(action) != 1 {
				t.Fatalf("%s: %d failure events, want 1", action, failures(action))
			}
			redirect := e.decide(id, e.session, approve)
			if approve != (redirect.Query().Get("code") != "") {
				t.Fatalf("%s: retried decision redirect %q", action, redirect)
			}
		}

		p := newPKCE()
		params := cliAuthorizeParams(p)
		params.Set("scope", "alerts:read alerts:write offline_access")
		e.tokensWithWrites(params, p, e.session, []models.TokenScope{models.TokenScopeAlertsWrite})
		apps := e.connectedApps(e.session)
		path := "/api/v1/me/connected-apps/" + strconv.Itoa(int(apps[0].ID))
		writesPath := path + "/writes"

		// Write-only revoke rolls back cleanly when its audit insert fails.
		hasWrites := `SELECT count(*) FROM oauth_grants WHERE id = $1 AND write_expires_at IS NOT NULL`
		if count(hasWrites, int(apps[0].ID)) != 1 {
			t.Fatalf("expected active write grant before write revoke")
		}
		faults.arm(auditFault{tx: true, action: string(audit.OAuthGrantWritesRevoke)})
		want503(e.consentRequest(http.MethodDelete, writesPath, e.session, "", sameOriginJSON))
		faults.disarm()
		if count(hasWrites, int(apps[0].ID)) != 1 || failures(audit.OAuthGrantWritesRevoke) != 1 {
			t.Fatalf("rolled-back write revoke left writes=%d failures=%d", count(hasWrites, int(apps[0].ID)), failures(audit.OAuthGrantWritesRevoke))
		}
		if resp := e.consentRequest(http.MethodDelete, writesPath, e.session, "", sameOriginJSON); resp.StatusCode != http.StatusNoContent {
			t.Fatalf("retried write revoke status %d, want 204", resp.StatusCode)
		}
		if count(hasWrites, int(apps[0].ID)) != 0 {
			t.Fatalf("retried write revoke did not clear write_expires_at")
		}

		active := `SELECT count(*) FROM oauth_grants WHERE revoked_at IS NULL`
		before := count(active)
		faults.arm(auditFault{tx: true, action: string(audit.OAuthGrantRevoke)})
		want503(e.consentRequest(http.MethodDelete, path, e.session, "", sameOriginJSON))
		faults.disarm()
		if count(active) != before || failures(audit.OAuthGrantRevoke) != 1 {
			t.Fatalf("the rolled-back revoke left %d active grants (want %d) and %d failure events", count(active), before, failures(audit.OAuthGrantRevoke))
		}
		if resp := e.consentRequest(http.MethodDelete, path, e.session, "", sameOriginJSON); resp.StatusCode != http.StatusNoContent {
			t.Fatalf("retried revoke status %d, want 204", resp.StatusCode)
		}
	})
}
