package core

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/mr-karan/logchef/internal/core/access"
	"github.com/mr-karan/logchef/pkg/models"
)

// TestDelegatedAdminLacksGlobalBypass verifies RFC 0012 S1 across core domains:
// an OAuth principal minted for a global admin (even with write scopes) never
// inherits global-admin bypass on dashboards, silences, destinations, or
// reports, while the same admin's session retains it.
func TestDelegatedAdminLacksGlobalBypass(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := newTestDB(t)
	log := discardLogger()

	admin := newTestUser(t, db, "delegated-admin@test.dev", "Admin")
	admin.Role = models.UserRoleAdmin
	if err := db.UpdateUser(ctx, admin); err != nil {
		t.Fatalf("UpdateUser(admin): %v", err)
	}
	other := newTestUser(t, db, "delegated-other@test.dev", "Other")

	// teamA has both admin and other; teamB has only other.
	teamA, srcA := seedTeamWithSource(t, db, "delegated-a", admin, other)
	teamB, srcB := seedTeamWithSource(t, db, "delegated-b", other)

	allScopes := []models.TokenScope{
		models.TokenScopeAlertsRead, models.TokenScopeAlertsWrite,
		models.TokenScopeDashboardsRead, models.TokenScopeDashboardsWrite,
		models.TokenScopeSavedQueriesRead, models.TokenScopeSavedQueriesWrite,
		models.TokenScopeCollectionsRead, models.TokenScopeCollectionsWrite,
		models.TokenScopeDestinationsRead, models.TokenScopeDestinationsWrite,
		models.TokenScopeReportsRead, models.TokenScopeReportsWrite,
		models.TokenScopeLogsRead,
	}
	sessionAdmin := access.SessionPrincipal(admin)
	oauthAdmin := access.OAuthPrincipal(admin, 1, "logchef-cli", allScopes)
	sessionOther := access.SessionPrincipal(other)

	t.Run("dashboards", func(t *testing.T) {
		teamADash, err := CreateDashboard(ctx, db, log, sessionOther, &models.CreateDashboardRequest{
			Name:   "other-team-a",
			Panels: panelBlob(teamA.ID, srcA.ID),
		})
		if err != nil {
			t.Fatalf("CreateDashboard(teamA): %v", err)
		}
		teamBDash, err := CreateDashboard(ctx, db, log, sessionOther, &models.CreateDashboardRequest{
			Name:   "other-team-b",
			Panels: panelBlob(teamB.ID, srcB.ID),
		})
		if err != nil {
			t.Fatalf("CreateDashboard(teamB): %v", err)
		}

		// OAuth admin cannot create a dashboard targeting foreign teamB.
		if _, err := CreateDashboard(ctx, db, log, oauthAdmin, &models.CreateDashboardRequest{
			Name:   "oauth-team-b",
			Panels: panelBlob(teamB.ID, srcB.ID),
		}); !errors.Is(err, ErrDashboardForbidden) {
			t.Errorf("OAuth admin CreateDashboard(teamB) = %v, want ErrDashboardForbidden", err)
		}
		// Session admin can.
		if _, err := CreateDashboard(ctx, db, log, sessionAdmin, &models.CreateDashboardRequest{
			Name:   "session-team-b",
			Panels: panelBlob(teamB.ID, srcB.ID),
		}); err != nil {
			t.Errorf("Session admin CreateDashboard(teamB) = %v, want nil", err)
		}

		// OAuth admin cannot view foreign teamB's dashboard or edit other's teamA dashboard.
		if can, err := UserCanViewDashboard(ctx, db, oauthAdmin, teamBDash); err != nil || can {
			t.Errorf("OAuth admin UserCanViewDashboard(teamB) = %v, %v; want false", can, err)
		}
		if can, err := UserCanViewDashboard(ctx, db, sessionAdmin, teamBDash); err != nil || !can {
			t.Errorf("Session admin UserCanViewDashboard(teamB) = %v, %v; want true", can, err)
		}
		if DashboardCreatorOrAdmin(teamADash.CreatedBy, oauthAdmin) {
			t.Error("OAuth admin DashboardCreatorOrAdmin(other's dashboard) = true, want false")
		}
		if !DashboardCreatorOrAdmin(teamADash.CreatedBy, sessionAdmin) {
			t.Error("Session admin DashboardCreatorOrAdmin(other's dashboard) = false, want true")
		}
		if _, _, err := UpdateDashboard(ctx, db, log, teamADash.ID, oauthAdmin, schema2Client(t), &models.UpdateDashboardRequest{
			Name: "hijacked", Panels: panelBlob(teamA.ID, srcA.ID), Revision: &teamADash.Revision,
		}, nil); !errors.Is(err, ErrDashboardForbidden) {
			t.Errorf("OAuth admin UpdateDashboard(other) = %v, want ErrDashboardForbidden", err)
		}
		if _, _, err := UpdateDashboard(ctx, db, log, teamADash.ID, sessionAdmin, schema2Client(t), &models.UpdateDashboardRequest{
			Name: "admin-updated", Panels: panelBlob(teamA.ID, srcA.ID), Revision: &teamADash.Revision,
		}, nil); err != nil {
			t.Errorf("Session admin UpdateDashboard(other) = %v, want nil", err)
		}

		// Redaction: mixed teamA + teamB dashboard locks teamB panel for OAuth admin, not session admin.
		mixed := &models.Dashboard{Name: "mixed", PanelsJSON: twoPanelBlob(teamA.ID, srcA.ID, teamB.ID, srcB.ID), CreatedBy: &other.ID}
		if err := db.CreateDashboard(ctx, mixed); err != nil {
			t.Fatalf("CreateDashboard(mixed): %v", err)
		}
		oauthResp, err := BuildDashboardResponse(ctx, db, log, oauthAdmin, schema1Client(t), mixed)
		if err != nil {
			t.Fatalf("BuildDashboardResponse(oauth): %v", err)
		}
		if got := decodePanels(t, oauthResp.Panels); !got["p2"].Locked || got["p2"].Query != "" {
			t.Errorf("OAuth admin saw unredacted foreign panel p2: %+v", got["p2"])
		}
		sessResp, err := BuildDashboardResponse(ctx, db, log, sessionAdmin, schema1Client(t), mixed)
		if err != nil {
			t.Fatalf("BuildDashboardResponse(session): %v", err)
		}
		if got := decodePanels(t, sessResp.Panels); got["p2"].Locked || got["p2"].Query != "queryB" {
			t.Errorf("Session admin got redacted panel p2: %+v", got["p2"])
		}
	})

	t.Run("silences", func(t *testing.T) {
		now := time.Now().UTC()
		req := &models.AlertSilenceRequest{
			SourceID:     srcA.ID,
			Matchers:     map[string]string{"service": "api"},
			Comment:      "deploy",
			ScheduleKind: models.SilenceOnce,
			StartsAt:     new(now.Add(-time.Minute)),
			EndsAt:       new(now.Add(time.Hour)),
		}
		sil, err := CreateSilenceForPrincipal(ctx, db, log, sessionOther, req, now, nil)
		if err != nil {
			t.Fatalf("CreateSilenceForPrincipal: %v", err)
		}
		if _, _, err := UpdateSilenceForPrincipal(ctx, db, log, oauthAdmin, sil.ID, req, now, nil); !errors.Is(err, ErrSilenceForbidden) {
			t.Errorf("OAuth admin UpdateSilenceForPrincipal = %v, want ErrSilenceForbidden", err)
		}
		if _, err := DeleteSilenceForPrincipal(ctx, db, oauthAdmin, sil.ID, nil); !errors.Is(err, ErrSilenceForbidden) {
			t.Errorf("OAuth admin DeleteSilenceForPrincipal = %v, want ErrSilenceForbidden", err)
		}
		if _, _, err := UpdateSilenceForPrincipal(ctx, db, log, sessionAdmin, sil.ID, req, now, nil); err != nil {
			t.Errorf("Session admin UpdateSilenceForPrincipal = %v, want nil", err)
		}
		if _, err := DeleteSilenceForPrincipal(ctx, db, sessionAdmin, sil.ID, nil); err != nil {
			t.Errorf("Session admin DeleteSilenceForPrincipal = %v, want nil", err)
		}
	})

	t.Run("destinations", func(t *testing.T) {
		otherPriv, err := CreateDestination(ctx, db, sessionOther, &models.DestinationRequest{
			Name: "other-priv", Type: models.DestinationTypeWebhook, Scope: models.DestinationScopePrivate,
			Secret: "https://hooks.example.com/other",
		}, nil)
		if err != nil {
			t.Fatalf("CreateDestination(other-priv): %v", err)
		}
		teamBDest, err := CreateDestination(ctx, db, sessionAdmin, &models.DestinationRequest{
			Name: "team-b-dest", Type: models.DestinationTypeWebhook, Scope: models.DestinationScopeTeam,
			TeamID: &teamB.ID, Secret: "https://hooks.example.com/teamb",
		}, nil)
		if err != nil {
			t.Fatalf("CreateDestination(team-b): %v", err)
		}
		globalDest, err := CreateDestination(ctx, db, sessionAdmin, &models.DestinationRequest{
			Name: "global-dest", Type: models.DestinationTypeWebhook, Scope: models.DestinationScopeGlobal,
			Secret: "https://hooks.example.com/global",
		}, nil)
		if err != nil {
			t.Fatalf("CreateDestination(global): %v", err)
		}

		// OAuth admin cannot create global destinations or edit/delete/test other's private destination.
		if _, err := CreateDestination(ctx, db, oauthAdmin, &models.DestinationRequest{
			Name: "oauth-global", Type: models.DestinationTypeWebhook, Scope: models.DestinationScopeGlobal,
			Secret: "https://hooks.example.com/oauth-global",
		}, nil); !errors.Is(err, ErrDestinationForbidden) {
			t.Errorf("OAuth admin CreateDestination(global) = %v, want ErrDestinationForbidden", err)
		}
		if _, _, err := UpdateDestination(ctx, db, oauthAdmin, otherPriv.ID, &models.DestinationRequest{
			Name: "hijacked", Type: models.DestinationTypeWebhook, Scope: models.DestinationScopePrivate,
		}, nil); !errors.Is(err, ErrDestinationForbidden) {
			t.Errorf("OAuth admin UpdateDestination(other) = %v, want ErrDestinationForbidden", err)
		}
		if _, err := DestinationForTest(ctx, db, oauthAdmin, &models.TestDestinationRequest{ID: &otherPriv.ID}); !errors.Is(err, ErrDestinationForbidden) {
			t.Errorf("OAuth admin DestinationForTest(other) = %v, want ErrDestinationForbidden", err)
		}
		if _, err := DeleteDestination(ctx, db, oauthAdmin, otherPriv.ID, nil); !errors.Is(err, ErrDestinationForbidden) {
			t.Errorf("OAuth admin DeleteDestination(other) = %v, want ErrDestinationForbidden", err)
		}

		// ListDestinationsForUser strips admin bypass for OAuth admin: hides otherPriv and teamBDest.
		oauthList, err := ListDestinationsForUser(ctx, db, oauthAdmin)
		if err != nil {
			t.Fatalf("ListDestinationsForUser(oauth): %v", err)
		}
		oauthNames := make([]string, 0, len(oauthList))
		for _, d := range oauthList {
			oauthNames = append(oauthNames, d.Name)
		}
		if slices.Contains(oauthNames, otherPriv.Name) || slices.Contains(oauthNames, teamBDest.Name) {
			t.Errorf("OAuth admin ListDestinationsForUser leaked %v", oauthNames)
		}
		if !slices.Contains(oauthNames, globalDest.Name) {
			t.Errorf("OAuth admin ListDestinationsForUser missing usable global destination: %v", oauthNames)
		}

		// Session admin still sees and manages other's private destination.
		sessList, err := ListDestinationsForUser(ctx, db, sessionAdmin)
		if err != nil {
			t.Fatalf("ListDestinationsForUser(session): %v", err)
		}
		if len(sessList) < 3 {
			t.Errorf("Session admin ListDestinationsForUser = %d, want >= 3", len(sessList))
		}
		if _, err := DestinationForTest(ctx, db, sessionAdmin, &models.TestDestinationRequest{ID: &otherPriv.ID}); err != nil {
			t.Errorf("Session admin DestinationForTest(other) = %v, want nil", err)
		}
		if _, err := DeleteDestination(ctx, db, sessionAdmin, otherPriv.ID, nil); err != nil {
			t.Errorf("Session admin DeleteDestination(other) = %v, want nil", err)
		}
	})

	t.Run("reports", func(t *testing.T) {
		teamBDash, err := CreateDashboard(ctx, db, log, sessionOther, &models.CreateDashboardRequest{
			Name:   "report-team-b",
			Panels: panelBlobV2(teamB.ID, srcB.ID),
		})
		if err != nil {
			t.Fatalf("CreateDashboard(teamB): %v", err)
		}
		// Seed an orphaned report targeting teamB's dashboard.
		orphan := &models.Report{
			Name:        "orphan-team-b",
			SourceKind:  models.ReportSourceDashboard,
			DashboardID: &teamBDash.ID,
			Schedule:    models.ReportSchedule{Frequency: models.ReportDaily, Hour: new(9)},
			Timezone:    "UTC",
			RangeAnchor: models.ReportAnchorSendTime,
			MaxRows:     25,
		}
		if err := db.CreateReport(ctx, orphan); err != nil {
			t.Fatalf("CreateReport(orphan): %v", err)
		}
		if _, _, err := ClaimReport(ctx, db, oauthAdmin, orphan.ID, nil); !errors.Is(err, ErrReportNotFound) {
			t.Errorf("OAuth admin ClaimReport(foreign teamB) = %v, want ErrReportNotFound", err)
		}
		if _, _, err := ClaimReport(ctx, db, sessionAdmin, orphan.ID, nil); err != nil {
			t.Errorf("Session admin ClaimReport(foreign teamB) = %v, want nil", err)
		}

		// Creating a report on a foreign team's dashboard fails for an OAuth admin.
		if _, err := CreateReport(ctx, db, oauthAdmin, &ReportInput{
			Name:     "oauth-report-team-b",
			Source:   ReportSourceRef{Kind: models.ReportSourceDashboard, DashboardID: &teamBDash.ID},
			Schedule: json.RawMessage(`{"frequency":"daily","hour":9,"minute":0}`),
			Timezone: "UTC",
		}, nil); !errors.Is(err, ErrReportForbidden) {
			t.Errorf("OAuth admin CreateReport(foreign teamB dashboard) = %v, want ErrReportForbidden", err)
		}
	})
}
