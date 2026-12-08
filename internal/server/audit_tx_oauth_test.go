package server

import (
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"testing"

	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/oauth"
	"github.com/mr-karan/logchef/pkg/models"
)

// oauthTxAuditRoutes are the browser OAuth routes that
// TestOAuthConsentAndRevokeRollBackWithTheirAuditEvent covers.
var oauthTxAuditRoutes = []txAuditCase{
	{name: "consent decision", route: "POST /api/v1/oauth/requests/:requestID/decision"},
	{name: "connected app revoke", route: "DELETE /api/v1/me/connected-apps/:grantID"},
}

// newFaultyOAuthEnv is newOAuthEnv on a store whose audit inserts fail when
// armed.
func newFaultyOAuthEnv(t *testing.T) (*oauthEnv, *faultyAuditStore) {
	t.Helper()
	cfg := testOAuthConfig()
	db := newServerTestDB(t)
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
// rolls back: the request stays pending with no grant and no code, and the
// grant stays active.
func TestOAuthConsentAndRevokeRollBackWithTheirAuditEvent(t *testing.T) {
	t.Parallel()
	e, faults := newFaultyOAuthEnv(t)
	decisionPath := func(id string) string { return "/api/v1/oauth/requests/" + id + "/decision" }
	pending := func(id string) bool {
		resp := e.consentRequest(http.MethodGet, "/api/v1/oauth/requests/"+id, e.session, "", nil)
		return resp.StatusCode == http.StatusOK
	}

	for _, approve := range []bool{true, false} {
		action, body := audit.OAuthConsentApprove, `{"approve":true}`
		if !approve {
			action, body = audit.OAuthConsentDeny, `{"approve":false}`
		}
		t.Run(string(action), func(t *testing.T) {
			p := newPKCE()
			id := e.startRequest(cliAuthorizeParams(p))
			grants := len(e.connectedApps(e.session))
			faults.arm(auditFault{tx: true, action: string(action)})
			resp := e.consentRequest(http.MethodPost, decisionPath(id), e.session, body, sameOriginJSON)
			faults.disarm()
			if resp.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("decision with the audit insert failing: status %d, want 503", resp.StatusCode)
			}
			if !pending(id) {
				t.Fatal("the rolled-back decision decided the request")
			}
			if apps := e.connectedApps(e.session); len(apps) != grants {
				t.Fatalf("the rolled-back decision changed the grants to %+v", apps)
			}
			redirect := e.decide(id, e.session, approve)
			if approve != (redirect.Query().Get("code") != "") {
				t.Fatalf("retried decision redirect %q", redirect)
			}
		})
	}

	t.Run("revoke", func(t *testing.T) {
		p := newPKCE()
		e.tokens(cliAuthorizeParams(p), p)
		apps := e.connectedApps(e.session)
		if len(apps) == 0 {
			t.Fatal("no grant to revoke")
		}
		path := "/api/v1/me/connected-apps/" + strconv.Itoa(int(apps[0].ID))
		faults.arm(auditFault{tx: true, action: string(audit.OAuthGrantRevoke)})
		resp := e.consentRequest(http.MethodDelete, path, e.session, "", sameOriginJSON)
		faults.disarm()
		if resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("revoke with the audit insert failing: status %d, want 503", resp.StatusCode)
		}
		if after := e.connectedApps(e.session); len(after) != len(apps) {
			t.Fatalf("the rolled-back revoke left %d grants, want %d", len(after), len(apps))
		}
		if resp := e.consentRequest(http.MethodDelete, path, e.session, "", sameOriginJSON); resp.StatusCode != http.StatusNoContent {
			t.Fatalf("retried revoke status %d, want 204", resp.StatusCode)
		}
	})
}
