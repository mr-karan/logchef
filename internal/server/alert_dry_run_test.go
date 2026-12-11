package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/core"
	"github.com/mr-karan/logchef/internal/core/access"
	"github.com/mr-karan/logchef/pkg/models"
)

func newDryRunEnv(t *testing.T) (*auditRouteEnv, models.SourceID, *models.Team) {
	t.Helper()
	backend := httptest.NewServer(&statsUpstream{})
	t.Cleanup(backend.Close)
	e := newAuditRouteEnv(t, withConfig(func(c *config.Config) {
		c.Alerts.Enabled = true
		c.Alerts.DefaultLookback = 5 * time.Minute
		c.Auth.APITokenSecret = reportTestSecret
	}))
	conn, err := json.Marshal(models.VictoriaLogsConnectionInfo{BaseURL: backend.URL})
	if err != nil {
		t.Fatal(err)
	}
	source := &models.Source{
		Name:             "vl-dry-run",
		SourceType:       models.SourceTypeVictoriaLogs,
		MetaTSField:      "_time",
		ConnectionConfig: conn,
	}
	if err := e.db.CreateSource(t.Context(), source); err != nil {
		t.Fatal(err)
	}
	team := &models.Team{Name: "ops"}
	if err := e.db.CreateTeam(t.Context(), team); err != nil {
		t.Fatal(err)
	}
	if err := e.db.AddTeamSource(t.Context(), team.ID, source.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.db.AddTeamMember(t.Context(), team.ID, e.admin.ID, models.TeamRoleMember); err != nil {
		t.Fatal(err)
	}
	return e, source.ID, team
}

func doWithBearer(t *testing.T, e *auditRouteEnv, method, path, body, token string) auditResp {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := doTest(e.s.app, req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return auditResp{status: resp.StatusCode, header: resp.Header, body: data}
}

func decodeDryRun(t *testing.T, resp auditResp) alertDryRunResponse {
	t.Helper()
	var env struct {
		Status string              `json:"status"`
		Data   alertDryRunResponse `json:"data"`
	}
	if err := json.Unmarshal(resp.body, &env); err != nil {
		t.Fatalf("decode dry run response: %v (body=%s)", err, resp.body)
	}
	if env.Status != "success" {
		t.Fatalf("status = %q, want success (body=%s)", env.Status, resp.body)
	}
	return env.Data
}

func TestAlertCreatePreviewNormalizesAndWritesNothing(t *testing.T) {
	t.Parallel()
	e, sourceID, _ := newDryRunEnv(t)

	d1 := mkDestination(t, e)
	d2, err := core.CreateDestination(t.Context(), e.db, access.SessionPrincipal(e.admin), &models.DestinationRequest{
		Name:   "hook-2",
		Type:   models.DestinationTypeWebhook,
		Scope:  models.DestinationScopePrivate,
		Secret: "https://hooks.example.com/services/second-secret",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.reset()

	body := conditionBody(t, sourceID, map[string]any{
		"name":             "  5xx by host  ",
		"condition_json":   "",
		"query":            `level="error" | count() by host`,
		"lookback_seconds": -1,
		"destination_ids":  []models.DestinationID{d2.ID, d1.ID, d2.ID},
		"is_active":        false,
	})
	resp := e.do(http.MethodPost, "/api/v1/alerts/preview", body, e.cookie)
	wantStatus(t, resp, http.StatusOK)

	got := decodeDryRun(t, resp)
	if !got.DryRun {
		t.Fatal("dry_run = false, want true")
	}
	if got.GroupByChanged {
		t.Fatal("group_by_changed = true on create, want false")
	}
	if got.Alert == nil {
		t.Fatal("alert = nil")
	}
	if got.Alert.Name != "5xx by host" {
		t.Errorf("name = %q, want %q", got.Alert.Name, "5xx by host")
	}
	if got.Alert.ConditionJSON != `level="error"` {
		t.Errorf("condition_json = %q, want %q", got.Alert.ConditionJSON, `level="error"`)
	}
	if !slices.Equal(got.Alert.GroupBy, []string{"host"}) {
		t.Errorf("group_by = %q, want [host]", got.Alert.GroupBy)
	}
	wantDests := []models.DestinationID{d1.ID, d2.ID}
	slices.Sort(wantDests)
	if !slices.Equal(got.Alert.DestinationIDs, wantDests) {
		t.Errorf("destination_ids = %v, want %v", got.Alert.DestinationIDs, wantDests)
	}
	if got.Alert.LookbackSeconds != 300 {
		t.Errorf("lookback_seconds = %d, want 300", got.Alert.LookbackSeconds)
	}
	if got.Alert.IsActive {
		t.Error("is_active = true, want false")
	}

	stored, err := e.db.ListAlertsBySource(t.Context(), sourceID)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != 0 {
		t.Fatalf("stored alerts = %d, want 0", len(stored))
	}
	if events := e.events(); len(events) != 0 {
		t.Fatalf("audit events = %d, want 0: %+v", len(events), events)
	}
}

func TestAlertUpdatePreviewNormalizesProjectsRegroupStateAndWritesNothing(t *testing.T) {
	t.Parallel()
	e, sourceID, _ := newDryRunEnv(t)

	d1 := mkDestination(t, e)
	d2, err := core.CreateDestination(t.Context(), e.db, access.SessionPrincipal(e.admin), &models.DestinationRequest{
		Name:   "hook-2",
		Type:   models.DestinationTypeWebhook,
		Scope:  models.DestinationScopePrivate,
		Secret: "https://hooks.example.com/services/second-secret",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	var createReq models.CreateAlertRequest
	if err := json.Unmarshal([]byte(conditionBody(t, sourceID, map[string]any{
		"name":            "5xx spike",
		"destination_ids": []models.DestinationID{d1.ID},
	})), &createReq); err != nil {
		t.Fatal(err)
	}
	alert, err := core.CreateAlert(t.Context(), e.db, e.s.datasources, e.s.log, sourceID, e.admin, &createReq, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	val := 42.0
	hist, err := e.db.InsertAlertHistory(t.Context(), alert.ID, "", nil, models.AlertStatusTriggered, &val, "firing", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.db.UpsertAlertInstance(t.Context(), &models.AlertInstance{
		AlertID:    alert.ID,
		GroupKey:   "",
		State:      models.AlertInstanceStateFiring,
		Value:      &val,
		StateSince: now,
		LastSeenAt: &now,
		HistoryID:  &hist.ID,
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.db.MarkAlertEvaluated(t.Context(), alert.ID, models.AlertStateFiring); err != nil {
		t.Fatal(err)
	}
	e.reset()

	// Regrouping a firing rule projects last_state = resolved without closing anything.
	patch := fmt.Sprintf(
		`{"name":"  5xx spike by host  ","query":"level=\"error\" | count() by host","condition_json":"","destination_ids":[%d,%d,%d]}`,
		d2.ID, d1.ID, d2.ID,
	)
	path := fmt.Sprintf("/api/v1/alerts/%d/preview", alert.ID)
	resp := e.do(http.MethodPut, path, patch, e.cookie)
	wantStatus(t, resp, http.StatusOK)

	got := decodeDryRun(t, resp)
	if !got.DryRun {
		t.Fatal("dry_run = false, want true")
	}
	if !got.GroupByChanged {
		t.Fatal("group_by_changed = false when adding `by host`, want true")
	}
	if got.Alert.Name != "5xx spike by host" {
		t.Errorf("name = %q, want %q", got.Alert.Name, "5xx spike by host")
	}
	if got.Alert.ConditionJSON != `level="error"` {
		t.Errorf("condition_json = %q, want %q", got.Alert.ConditionJSON, `level="error"`)
	}
	if !slices.Equal(got.Alert.GroupBy, []string{"host"}) {
		t.Errorf("group_by = %q, want [host]", got.Alert.GroupBy)
	}
	if got.Alert.LastState != models.AlertStateResolved {
		t.Errorf("last_state = %q, want %q when regrouping a firing rule", got.Alert.LastState, models.AlertStateResolved)
	}
	wantDests := []models.DestinationID{d1.ID, d2.ID}
	slices.Sort(wantDests)
	if !slices.Equal(got.Alert.DestinationIDs, wantDests) {
		t.Errorf("destination_ids = %v, want %v", got.Alert.DestinationIDs, wantDests)
	}

	// Metadata-only preview keeps group_by_changed=false and last_state=firing.
	resp2 := e.do(http.MethodPut, path, `{"name":"  5xx spike renamed  "}`, e.cookie)
	wantStatus(t, resp2, http.StatusOK)
	got2 := decodeDryRun(t, resp2)
	if got2.GroupByChanged {
		t.Error("group_by_changed = true on rename-only patch, want false")
	}
	if got2.Alert.LastState != models.AlertStateFiring {
		t.Errorf("last_state = %q on rename-only patch, want %q", got2.Alert.LastState, models.AlertStateFiring)
	}

	// DB row, destination links, open alert history/instances, and audit log must all be unchanged.
	after, err := e.db.GetAlert(t.Context(), alert.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Name != "5xx spike" || after.Query != `level="error" | count()` || len(after.GroupBy) != 0 || after.LastState != models.AlertStateFiring {
		t.Fatalf("stored alert mutated by preview: %+v", after)
	}
	if !slices.Equal(after.DestinationIDs, []models.DestinationID{d1.ID}) {
		t.Fatalf("stored destination_ids = %v, want [%d]", after.DestinationIDs, d1.ID)
	}
	instances, err := e.db.ListAlertInstances(t.Context(), alert.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(instances) != 1 || instances[0].State != models.AlertInstanceStateFiring {
		t.Fatalf("alert instances changed by preview: %+v", instances)
	}
	open, err := e.db.ListOpenAlertHistory(t.Context(), alert.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 1 {
		t.Fatalf("open alert history count = %d, want 1", len(open))
	}
	if events := e.events(); len(events) != 0 {
		t.Fatalf("audit events = %d, want 0: %+v", len(events), events)
	}
}

func TestAlertPreviewPermissionsAndScheduleValidation(t *testing.T) {
	t.Parallel()
	e, sourceID, team := newDryRunEnv(t)

	owner := mkTestUser(t, e.db, "owner@example.com", models.UserRoleMember)
	other := mkTestUser(t, e.db, "other@example.com", models.UserRoleMember)
	for _, u := range []*models.User{owner, other} {
		if err := e.db.AddTeamMember(t.Context(), team.ID, u.ID, models.TeamRoleMember); err != nil {
			t.Fatal(err)
		}
	}
	otherCookie := sessionCookie(t, e.db, other)

	var createReq models.CreateAlertRequest
	if err := json.Unmarshal([]byte(conditionBody(t, sourceID, map[string]any{"name": "owner-rule"})), &createReq); err != nil {
		t.Fatal(err)
	}
	alert, err := core.CreateAlert(t.Context(), e.db, e.s.datasources, e.s.log, sourceID, owner, &createReq, nil)
	if err != nil {
		t.Fatal(err)
	}
	readOnlyToken, err := core.CreateAPIToken(
		context.Background(),
		e.db,
		e.s.log,
		&e.s.config.Auth,
		owner.ID,
		"alerts-read-only",
		nil,
		[]models.TokenScope{models.TokenScopeAlertsRead},
	)
	if err != nil {
		t.Fatal(err)
	}
	e.reset()

	// Non-owner gets the same 403 on preview as on real PUT.
	updatePreviewPath := fmt.Sprintf("/api/v1/alerts/%d/preview", alert.ID)
	nonOwnerResp := e.do(http.MethodPut, updatePreviewPath, `{"name":"hijack"}`, otherCookie)
	wantStatus(t, nonOwnerResp, http.StatusForbidden)
	if !strings.Contains(string(nonOwnerResp.body), "Only the creator or a global admin") {
		t.Errorf("non-owner preview body = %s", nonOwnerResp.body)
	}

	// Token lacking alerts:write gets 403 on create and update previews.
	createScopeResp := doWithBearer(t, e, http.MethodPost, "/api/v1/alerts/preview", conditionBody(t, sourceID, nil), readOnlyToken.Token)
	wantStatus(t, createScopeResp, http.StatusForbidden)
	if !strings.Contains(string(createScopeResp.body), "alerts:write") {
		t.Errorf("read-only token create preview body = %s", createScopeResp.body)
	}

	updateScopeResp := doWithBearer(t, e, http.MethodPut, updatePreviewPath, `{"name":"renamed"}`, readOnlyToken.Token)
	wantStatus(t, updateScopeResp, http.StatusForbidden)
	if !strings.Contains(string(updateScopeResp.body), "alerts:write") {
		t.Errorf("read-only token update preview body = %s", updateScopeResp.body)
	}

	// Destination the caller cannot use gets 403 on preview.
	adminPrivateDest := mkDestination(t, e)
	ownerCookie := sessionCookie(t, e.db, owner)
	destDeniedResp := e.do(http.MethodPut, updatePreviewPath, fmt.Sprintf(`{"destination_ids":[%d]}`, adminPrivateDest.ID), ownerCookie)
	wantStatus(t, destDeniedResp, http.StatusForbidden)

	// Schedule above jobs.MaxInterval (3153600001s) is rejected with 400 on both preview and real create/update.
	tooLongBody := conditionBody(t, sourceID, map[string]any{"frequency_seconds": 3153600001})
	wantStatus(t, e.do(http.MethodPost, "/api/v1/alerts/preview", tooLongBody, e.cookie), http.StatusBadRequest)
	wantStatus(t, e.do(http.MethodPost, "/api/v1/alerts", tooLongBody, e.cookie), http.StatusBadRequest)
	wantStatus(t, e.do(http.MethodPut, updatePreviewPath, `{"frequency_seconds":3153600001}`, ownerCookie), http.StatusBadRequest)
	wantStatus(t, e.do(http.MethodPut, fmt.Sprintf("/api/v1/alerts/%d", alert.ID), `{"frequency_seconds":3153600001}`, ownerCookie), http.StatusBadRequest)

	// Nothing created, mutated, or audited.
	stored, err := e.db.ListAlertsBySource(t.Context(), sourceID)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != 1 || stored[0].Name != "owner-rule" {
		t.Fatalf("stored alerts mutated: %+v", stored)
	}
	if events := e.events(); len(events) != 0 {
		t.Fatalf("audit events = %d, want 0: %+v", len(events), events)
	}
}

// POST /api/v1/alerts ignores any dry_run query param and really creates;
// dry runs only ever use the dedicated /preview routes so mixed-version
// upgrades cannot silently commit a write.
func TestAlertCreateQueryParamDryRunIsIgnoredAndReallyCreates(t *testing.T) {
	t.Parallel()
	e, sourceID, _ := newDryRunEnv(t)
	e.reset()

	resp := e.do(http.MethodPost, "/api/v1/alerts?dry_run=true", conditionBody(t, sourceID, map[string]any{"name": "real-create"}), e.cookie)
	wantStatus(t, resp, http.StatusCreated)

	stored, err := e.db.ListAlertsBySource(t.Context(), sourceID)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != 1 || stored[0].Name != "real-create" {
		t.Fatalf("stored alerts = %+v, want 1 created alert", stored)
	}
	ev := e.only()
	if ev.Action != string(audit.AlertCreate) {
		t.Fatalf("audit action = %q, want %q", ev.Action, audit.AlertCreate)
	}
}
