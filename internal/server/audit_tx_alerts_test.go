package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/core"
	"github.com/mr-karan/logchef/internal/core/access"
	"github.com/mr-karan/logchef/pkg/models"
)

func withAlertsAndReports() auditEnvOption {
	return withConfig(func(c *config.Config) {
		c.Alerts.Enabled = true
		c.Reports = config.ReportsConfig{Enabled: true, QueryBudget: 5 * time.Minute, MaxConcurrentRuns: 2}
		c.Auth.APITokenSecret = reportTestSecret
	})
}

func alertBody(sourceID models.SourceID, name string) string {
	return fmt.Sprintf(`{"source_id":%d,"name":%q,"query_language":"clickhouse-sql","editor_mode":"native","query":"SELECT count() FROM logs","lookback_seconds":300,"threshold_operator":"gt","threshold_value":10,"frequency_seconds":60,"severity":"warning","is_active":true}`, sourceID, name)
}

func mkAlert(t *testing.T, e *auditRouteEnv, f configFixture) *models.Alert {
	t.Helper()
	var req models.CreateAlertRequest
	if err := json.Unmarshal([]byte(alertBody(f.source.ID, "5xx")), &req); err != nil {
		t.Fatal(err)
	}
	alert, err := core.CreateAlert(context.Background(), e.db, e.s.datasources, e.s.log, f.source.ID, e.admin, &req, nil)
	if err != nil {
		t.Fatal(err)
	}
	return alert
}

func silenceBody(sourceID models.SourceID) string {
	start := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	end := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	return fmt.Sprintf(`{"source_id":%d,"matchers":{"service":"checkout"},"comment":"deploy","schedule_kind":"once","starts_at":%q,"ends_at":%q}`, sourceID, start, end)
}

func mkSilence(t *testing.T, e *auditRouteEnv, f configFixture) *models.AlertSilence {
	t.Helper()
	var req models.AlertSilenceRequest
	if err := json.Unmarshal([]byte(silenceBody(f.source.ID)), &req); err != nil {
		t.Fatal(err)
	}
	s, err := core.CreateSilenceForPrincipal(context.Background(), e.db, e.s.log, access.SessionPrincipal(e.admin), &req, time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

const destinationBody = `{"name":"hook","type":"webhook","scope":"private","secret":"https://hooks.example.com/services/secret-token"}`

func mkDestination(t *testing.T, e *auditRouteEnv) *models.NotificationDestination {
	t.Helper()
	var req models.DestinationRequest
	if err := json.Unmarshal([]byte(destinationBody), &req); err != nil {
		t.Fatal(err)
	}
	d, err := core.CreateDestination(context.Background(), e.db, e.admin, &req, nil)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// reportQuery is a saved query that a report can run.
func reportQuery(t *testing.T, e *auditRouteEnv, f configFixture) *models.SavedQuery {
	t.Helper()
	content := fmt.Sprintf(`{"version":1,"sourceId":%d,"limit":50,"content":"SELECT 1","variables":[]}`, f.source.ID)
	sq, err := e.db.CreateSavedQuery(context.Background(), f.source.ID, nil, "report", "", models.QueryLanguageClickHouseSQL, models.SavedQueryEditorModeNative, content, &e.admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	return sq
}

func reportBody(name string, sq *models.SavedQuery) string {
	return fmt.Sprintf(`{"name":%q,"source":{"kind":"saved_query","saved_query_id":%d},"schedule":{"frequency":"daily","hour":9,"minute":0},"timezone":"UTC","time_range":"24h"}`, name, sq.ID)
}

func mkReport(t *testing.T, e *auditRouteEnv, f configFixture) *models.Report {
	t.Helper()
	var in core.ReportInput
	if err := json.Unmarshal([]byte(reportBody("daily", reportQuery(t, e, f))), &in); err != nil {
		t.Fatal(err)
	}
	saved, err := core.CreateReport(context.Background(), e.db, access.SessionPrincipal(e.admin), &in, nil)
	if err != nil {
		t.Fatal(err)
	}
	return saved.Report
}

func reportPath(r *models.Report, rest string) string {
	return fmt.Sprintf("/api/v1/reports/%d%s", r.ID, rest)
}

// vlBackend is a VictoriaLogs stand-in that answers every request.
func vlBackend(t *testing.T) string {
	t.Helper()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"values":[]}`)
	}))
	t.Cleanup(backend.Close)
	return backend.URL
}

func vlSourceBody(name, baseURL string) string {
	return fmt.Sprintf(`{"name":%q,"source_type":"victorialogs","meta_ts_field":"_time","connection":{"base_url":%q}}`, name, baseURL)
}

func mkVLSource(t *testing.T, e *auditRouteEnv) *models.Source {
	t.Helper()
	var req models.CreateSourceRequest
	if err := json.Unmarshal([]byte(vlSourceBody("vl", vlBackend(t))), &req); err != nil {
		t.Fatal(err)
	}
	src, err := core.CreateSourceFromRequest(context.Background(), e.s.datasources, &req, nil)
	if err != nil {
		t.Fatal(err)
	}
	return src
}

// alertAndSourceCases covers alerts, manual resolution, silences,
// notification destinations, reports and sources.
var alertAndSourceCases = []txAuditCase{
	{
		name: "alert create", route: "POST /api/v1/alerts/", action: string(audit.AlertCreate), status: http.StatusCreated, state: dbState,
		options: []auditEnvOption{withAlertsAndReports()},
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			return txAuditRequest{http.MethodPost, "/api/v1/alerts", alertBody(f.source.ID, "new"), e.cookie}
		},
	},
	{
		name: "alert update", route: "PUT /api/v1/alerts/:alertID", action: string(audit.AlertUpdate), status: http.StatusOK, state: dbState,
		options: []auditEnvOption{withAlertsAndReports()},
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			a := mkAlert(t, e, mkConfigFixture(t, e))
			return txAuditRequest{http.MethodPut, fmt.Sprintf("/api/v1/alerts/%d", a.ID), `{"name":"renamed","threshold_value":20}`, e.cookie}
		},
	},
	{
		name: "alert delete", route: "DELETE /api/v1/alerts/:alertID", action: string(audit.AlertDelete), status: http.StatusOK, state: dbState,
		options: []auditEnvOption{withAlertsAndReports()},
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			a := mkAlert(t, e, mkConfigFixture(t, e))
			return txAuditRequest{http.MethodDelete, fmt.Sprintf("/api/v1/alerts/%d", a.ID), "", e.cookie}
		},
	},
	{
		name: "alert resolve", route: "POST /api/v1/alerts/:alertID/resolve", action: string(audit.AlertResolve), status: http.StatusOK, state: dbState,
		options: []auditEnvOption{withAlertsAndReports()},
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			a := mkAlert(t, e, mkConfigFixture(t, e))
			if _, err := e.db.InsertAlertHistory(context.Background(), a.ID, "", nil, models.AlertStatusTriggered, nil, "firing", nil); err != nil {
				t.Fatal(err)
			}
			return txAuditRequest{http.MethodPost, fmt.Sprintf("/api/v1/alerts/%d/resolve", a.ID), `{"message":"fixed"}`, e.cookie}
		},
	},
	{
		name: "silence create", route: "POST /api/v1/alert-silences/", action: string(audit.AlertSilenceCreate), status: http.StatusCreated, state: dbState,
		options: []auditEnvOption{withAlertsAndReports()},
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			return txAuditRequest{http.MethodPost, "/api/v1/alert-silences", silenceBody(f.source.ID), e.cookie}
		},
	},
	{
		name: "silence update", route: "PUT /api/v1/alert-silences/:silenceID", action: string(audit.AlertSilenceUpdate), status: http.StatusOK, state: dbState,
		options: []auditEnvOption{withAlertsAndReports()},
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			s := mkSilence(t, e, f)
			body := silenceBody(f.source.ID)
			body = body[:len(body)-1] + `,"comment":"extended"}`
			return txAuditRequest{http.MethodPut, fmt.Sprintf("/api/v1/alert-silences/%d", s.ID), body, e.cookie}
		},
	},
	{
		name: "silence delete", route: "DELETE /api/v1/alert-silences/:silenceID", action: string(audit.AlertSilenceDelete), status: http.StatusOK, state: dbState,
		options: []auditEnvOption{withAlertsAndReports()},
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			s := mkSilence(t, e, mkConfigFixture(t, e))
			return txAuditRequest{http.MethodDelete, fmt.Sprintf("/api/v1/alert-silences/%d", s.ID), "", e.cookie}
		},
	},
	{
		name: "destination create", route: "POST /api/v1/notification-destinations/", action: string(audit.NotificationDestinationCreate), status: http.StatusCreated, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			return txAuditRequest{http.MethodPost, "/api/v1/notification-destinations", destinationBody, e.cookie}
		},
	},
	{
		name: "destination update", route: "PUT /api/v1/notification-destinations/:destinationID", action: string(audit.NotificationDestinationUpdate), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			d := mkDestination(t, e)
			return txAuditRequest{http.MethodPut, fmt.Sprintf("/api/v1/notification-destinations/%d", d.ID), `{"name":"hook 2","type":"webhook","scope":"private","secret":""}`, e.cookie}
		},
	},
	{
		name: "destination delete", route: "DELETE /api/v1/notification-destinations/:destinationID", action: string(audit.NotificationDestinationDelete), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			d := mkDestination(t, e)
			return txAuditRequest{http.MethodDelete, fmt.Sprintf("/api/v1/notification-destinations/%d", d.ID), "", e.cookie}
		},
	},
	{
		name: "report create", route: "POST /api/v1/reports/", action: string(audit.ReportCreate), status: http.StatusCreated, state: dbState,
		options: []auditEnvOption{withAlertsAndReports()},
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			sq := reportQuery(t, e, mkConfigFixture(t, e))
			return txAuditRequest{http.MethodPost, "/api/v1/reports", reportBody("new", sq), e.cookie}
		},
	},
	{
		name: "report update", route: "PUT /api/v1/reports/:reportID", action: string(audit.ReportUpdate), status: http.StatusOK, state: dbState,
		options: []auditEnvOption{withAlertsAndReports()},
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			r := mkReport(t, e, f)
			return txAuditRequest{http.MethodPut, reportPath(r, ""), reportBody("renamed", reportQuery(t, e, f)), e.cookie}
		},
	},
	{
		name: "report delete", route: "DELETE /api/v1/reports/:reportID", action: string(audit.ReportDelete), status: http.StatusNoContent, state: dbState,
		options: []auditEnvOption{withAlertsAndReports()},
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			r := mkReport(t, e, mkConfigFixture(t, e))
			return txAuditRequest{http.MethodDelete, reportPath(r, ""), "", e.cookie}
		},
	},
	{
		name: "report pause", route: "POST /api/v1/reports/:reportID/pause", action: string(audit.ReportPause), status: http.StatusOK, state: dbState,
		options: []auditEnvOption{withAlertsAndReports()},
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			r := mkReport(t, e, mkConfigFixture(t, e))
			return txAuditRequest{http.MethodPost, reportPath(r, "/pause"), "", e.cookie}
		},
	},
	{
		name: "report resume", route: "POST /api/v1/reports/:reportID/resume", action: string(audit.ReportResume), status: http.StatusOK, state: dbState,
		options: []auditEnvOption{withAlertsAndReports()},
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			r := mkReport(t, e, mkConfigFixture(t, e))
			if _, err := core.PauseReport(context.Background(), e.db, access.SessionPrincipal(e.admin), r.ID, nil); err != nil {
				t.Fatal(err)
			}
			return txAuditRequest{http.MethodPost, reportPath(r, "/resume"), "", e.cookie}
		},
	},
	{
		name: "report claim", route: "POST /api/v1/reports/:reportID/claim", action: string(audit.ReportClaim), status: http.StatusOK, state: dbState,
		options: []auditEnvOption{withAlertsAndReports()},
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			r := mkReport(t, e, mkConfigFixture(t, e))
			if _, err := e.raw.ExecContext(context.Background(), fmt.Sprintf(`UPDATE reports SET owner_id = NULL WHERE id = %d`, r.ID)); err != nil {
				t.Fatal(err)
			}
			return txAuditRequest{http.MethodPost, reportPath(r, "/claim"), "", e.cookie}
		},
	},
	{
		name: "report recipient remove", route: "DELETE /api/v1/reports/:reportID/recipients/me", action: string(audit.ReportRecipientRemove), status: http.StatusNoContent, state: dbState,
		options: []auditEnvOption{withAlertsAndReports()},
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			r := mkReport(t, e, f)
			if err := e.db.ReplaceReportRecipients(context.Background(), r.ID, []models.ReportRecipient{{Kind: models.ReportRecipientUser, UserID: &e.admin.ID, AddedBy: &e.admin.ID}}); err != nil {
				t.Fatal(err)
			}
			return txAuditRequest{http.MethodDelete, reportPath(r, "/recipients/me"), "", e.cookie}
		},
	},
	{
		name: "source create", route: "POST /api/v1/admin/sources", action: string(audit.SourceCreate), status: http.StatusCreated, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			return txAuditRequest{http.MethodPost, adminPath("/sources"), vlSourceBody("vl-new", vlBackend(t)), e.cookie}
		},
	},
	{
		name: "source update", route: "PUT /api/v1/admin/sources/:sourceID", action: string(audit.SourceUpdate), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			src := mkVLSource(t, e)
			return txAuditRequest{http.MethodPut, adminPath("/sources/%d", src.ID), `{"description":"changed"}`, e.cookie}
		},
	},
	{
		name: "source delete", route: "DELETE /api/v1/admin/sources/:sourceID", action: string(audit.SourceDelete), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			src := mkVLSource(t, e)
			return txAuditRequest{http.MethodDelete, adminPath("/sources/%d", src.ID), "", e.cookie}
		},
	},
}

// TestAlertAndSourceRoutesRollBackWithTheirAuditEvent: an audit insert that
// fails rolls the change back.
func TestAlertAndSourceRoutesRollBackWithTheirAuditEvent(t *testing.T) {
	t.Parallel()
	runTxAuditCases(t, alertAndSourceCases)
}

// A source delete that rolls back for its audit event keeps its provider
// entry, so the source still answers.
func TestRolledBackSourceDeleteKeepsProvider(t *testing.T) {
	t.Parallel()
	e, faults := newFaultyAuditEnv(t, newServerTestDB(t))
	src := mkVLSource(t, e)
	faults.arm(auditFault{tx: true, action: string(audit.SourceDelete)})
	wantStatus(t, e.do(http.MethodDelete, adminPath("/sources/%d", src.ID), "", e.cookie), http.StatusServiceUnavailable)
	if _, err := e.s.datasources.GetSourceSchema(context.Background(), src.ID); err != nil {
		t.Errorf("source after the rolled-back delete: %v", err)
	}
}
