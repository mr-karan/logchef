package server

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"

	"github.com/mr-karan/logchef/internal/alerts"
	"github.com/mr-karan/logchef/internal/core"
	"github.com/mr-karan/logchef/internal/core/access"
	"github.com/mr-karan/logchef/internal/oauth"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

// Mount handlers after authentication. S2 already refuses resolve and claim,
// and most write scopes are not live yet. Neither should mask a missing S3 check.
func outboundHandlers(e *auditRouteEnv, method string) *fiber.App {
	app := fiber.New()
	app.Use(func(c fiber.Ctx) error {
		c.Locals("user", e.admin)
		c.Locals("auth_method", method)
		scopes := []models.TokenScope{models.TokenScopeAll}
		c.Locals("oauth_token", &oauth.AccessToken{Principal: access.OAuthPrincipal(e.admin, 1, "client", scopes)})
		c.Locals("api_token", &models.APIToken{Scopes: scopes})
		return c.Next()
	})
	s := e.s
	app.Post("/alerts", s.handleCreateAlert)
	app.Put("/alerts/:alertID", s.handleUpdateAlert)
	app.Delete("/alerts/:alertID", s.handleDeleteAlert)
	app.Delete("/saved-queries/:queryID", s.handleDeleteSavedQuery)
	app.Delete("/dashboards/:dashboardID", s.handleDeleteDashboard)
	app.Post("/alerts/:alertID/resolve", s.handleResolveAlert)
	app.Put("/saved-queries/:queryID", s.handleUpdateSavedQuery)
	app.Put("/dashboards/:dashboardID", s.handleUpdateDashboard)
	app.Put("/reports/:reportID", s.handleUpdateReport)
	app.Post("/reports/:reportID/pause", s.handlePauseReport)
	app.Post("/reports/:reportID/resume", s.handleResumeReport)
	app.Post("/reports/:reportID/claim", s.handleClaimReport)
	app.Post("/reports/:reportID/run", s.handleRunReport)
	return app
}

func TestOutboundWrites(t *testing.T) {
	for _, method := range []string{"oauth", "session", "token"} {
		t.Run(method, func(t *testing.T) {
			forEachBackend(t, func(t *testing.T, _ string, db store.Store, _ *sql.DB) {
				testOutboundWrites(t, db, method)
			})
		})
	}
}

func testOutboundWrites(t *testing.T, db store.Store, method string) {
	ctx := t.Context()
	e := newAuditRouteEnvOn(t, db, withAlertsAndReports())
	e.s.alertsManager = alerts.NewManager(alerts.Options{DB: db, Logger: e.s.log})
	app := outboundHandlers(e, method)
	f := mkConfigFixture(t, e)
	hook := &models.NotificationDestination{Name: "hook", Type: models.DestinationTypeWebhook, Scope: models.DestinationScopeGlobal, IsActive: true, Secret: "https://example.com/hook"}
	if err := db.CreateNotificationDestination(ctx, hook); err != nil {
		t.Fatal(err)
	}
	unattached := mkAlert(t, e, f)
	a := mkAlert(t, e, f)
	if err := db.SetAlertDestinations(ctx, a.ID, []models.DestinationID{hook.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.InsertAlertHistory(ctx, a.ID, "group", nil, models.AlertStatusTriggered, nil, "firing", nil); err != nil {
		t.Fatal(err)
	}
	alert := fmt.Sprintf("/alerts/%d", a.ID)
	d := mkDashboard(t, e)
	q := reportQuery(t, e, f)
	for key, value := range map[string]string{core.SettingReportsExternalRecipients: "true", core.SettingReportsAllowedEmailDomains: "*"} {
		if err := db.UpsertSetting(ctx, key, value, "string", "reports", "", false); err != nil {
			t.Fatal(err)
		}
	}
	external := models.ReportRecipient{Kind: models.ReportRecipientEmail, Email: "outside@example.org"}
	internal := models.ReportRecipient{Kind: models.ReportRecipientEmail, Email: strings.ToUpper(e.admin.Email)}
	report := func(name string, owner *models.UserID, dashboard bool, recipients ...models.ReportRecipient) string {
		t.Helper()
		r := &models.Report{Name: name, OwnerID: owner, SourceKind: models.ReportSourceSavedQuery, SavedQueryID: &q.ID,
			Schedule: models.ReportSchedule{Frequency: models.ReportDaily, Hour: new(9)}, Timezone: "UTC", TimeRange: "24h", RangeAnchor: models.ReportAnchorSendTime, MaxRows: 25}
		if dashboard {
			r.SourceKind, r.DashboardID, r.SavedQueryID = models.ReportSourceDashboard, &d.ID, nil
		}
		if err := db.CreateReport(ctx, r); err != nil {
			t.Fatal(err)
		}
		if err := db.ReplaceReportRecipients(ctx, r.ID, recipients); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("/reports/%d", r.ID)
	}
	inside := report("internal", &e.admin.ID, false, internal)
	outside := report("outside", &e.admin.ID, false, internal, external)
	orphan := report("orphan", nil, false, external)
	report("dashboard", &e.admin.ID, true, external)
	update := reportBody("edited", q)
	addEmail := strings.TrimSuffix(update, "}") + `,"recipients":[{"kind":"email","email":"outside@example.org"}]}`
	for _, tc := range []struct {
		name, verb, path, body string
		status                 int
		outbound               bool
	}{
		{"attach global webhook", "POST", "/alerts", alertCreateJSON(t, f.source.ID, "new", []models.DestinationID{hook.ID}), 201, true},
		{"edit attached alert", "PUT", alert, `{"description":"new"}`, 200, true},
		{"resolve attached alert", "POST", alert + "/resolve", `{"group_key":"group","message":"resolved"}`, 200, true},
		{"detach webhook", "PUT", alert, `{"destination_ids":[]}`, 200, true},
		{"attach on edit", "PUT", fmt.Sprintf("/alerts/%d", unattached.ID), fmt.Sprintf(`{"destination_ids":[%d]}`, hook.ID), 200, true},
		{"pause internal", "POST", inside + "/pause", "", 200, false},
		{"resume internal", "POST", inside + "/resume", "", 200, false},
		{"edit query", "PUT", fmt.Sprintf("/saved-queries/%d", q.ID), `{"name":"edited"}`, 200, true},
		{"edit dashboard", "PUT", fmt.Sprintf("/dashboards/%d", d.ID), fmt.Sprintf(`{"name":"edited","revision":%d,"panels":%s}`, d.Revision, emptyDashboard), 200, true},
		{"pause external", "POST", outside + "/pause", "", 200, true},
		{"resume external", "POST", outside + "/resume", "", 200, true},
		{"claim external", "POST", orphan + "/claim", "", 200, true},
		{"add external", "PUT", inside, addEmail, 200, true},
		{"run external", "POST", outside + "/run", `{"recipients":"all"}`, 202, true},
		{"remove external", "PUT", outside, update, 200, true},
		{"delete alert", "DELETE", alert, "", 200, true},
		{"delete dashboard", "DELETE", fmt.Sprintf("/dashboards/%d", d.ID), "", 200, true},
		{"delete query", "DELETE", fmt.Sprintf("/saved-queries/%d", q.ID), "", 200, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.verb, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			resp, err := doTest(app, req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if method == "oauth" && tc.outbound {
				var failure models.ErrorResponse
				if resp.StatusCode != http.StatusForbidden || json.Unmarshal(body, &failure) != nil || failure.Type != models.OutboundApprovalRequiredErrorType {
					t.Fatalf("got %d %s, want 403 outbound_approval_required", resp.StatusCode, body)
				}
			} else if resp.StatusCode != tc.status {
				t.Fatalf("got %d %s, want %d", resp.StatusCode, body, tc.status)
			}
		})
	}
	if method == "oauth" {
		if open, err := db.ListOpenAlertHistory(ctx, a.ID); err != nil || len(open) != 1 {
			t.Fatalf("refused resolve changed the open episode: %v, %v", open, err)
		}
		if stored, err := db.GetDashboard(ctx, d.ID); err != nil || stored.Revision != d.Revision {
			t.Fatalf("refused edit changed dashboard revision: %v, %v", stored, err)
		}
		if stored, err := db.GetSavedQuery(ctx, q.ID); err != nil || stored.Name != q.Name {
			t.Fatalf("refused edit changed saved query: %v, %v", stored, err)
		}
	}
}
