package oauth

import (
	"net/http"
	"testing"

	"github.com/mr-karan/logchef/internal/audit"
)

func TestNormalizeRoutePathAndKey(t *testing.T) {
	t.Parallel()
	cases := []struct {
		method, path string
		want         RouteKey
	}{
		{"post", "/api/v1/alerts/", "POST /api/v1/alerts"},
		{"POST", "/api/v1/alerts", "POST /api/v1/alerts"},
		{"delete", "/api/v1/reports/:reportID///", "DELETE /api/v1/reports/:reportID"},
		{"get", "/", "GET /"},
	}
	for _, tc := range cases {
		if got := NewRouteKey(tc.method, tc.path); got != tc.want {
			t.Errorf("NewRouteKey(%q, %q) = %q, want %q", tc.method, tc.path, got, tc.want)
		}
	}
}

func TestIsMutatingMethod(t *testing.T) {
	t.Parallel()
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, "post", "delete"} {
		if !IsMutatingMethod(m) {
			t.Errorf("IsMutatingMethod(%q) = false, want true", m)
		}
	}
	for _, m := range []string{http.MethodGet, http.MethodHead, http.MethodOptions, ""} {
		if IsMutatingMethod(m) {
			t.Errorf("IsMutatingMethod(%q) = true, want false", m)
		}
	}
}

func TestRouteActionTableInvariants(t *testing.T) {
	t.Parallel()

	var zero GrantDisposition
	if zero != GrantDenied {
		t.Fatalf("zero GrantDisposition = %v, want GrantDenied", zero)
	}

	if act, ok := LookupRouteAction(http.MethodPost, "/api/v1/unlisted"); ok || act.Disposition != GrantDenied {
		t.Fatalf("unlisted route lookup = (%+v, %v), want (GrantDenied, false)", act, ok)
	}
	if d, ok := LookupAction("unlisted.action"); ok || d != GrantDenied {
		t.Fatalf("unlisted action lookup = (%v, %v), want (GrantDenied, false)", d, ok)
	}

	table := RouteActions()
	counts := map[GrantDisposition]int{}
	for key, act := range table {
		counts[act.Disposition]++
		if d, ok := LookupAction(act.ID); !ok || d != act.Disposition {
			t.Errorf("LookupAction(%q) for %q = (%v, %v), want (%v, true)", act.ID, key, d, ok, act.Disposition)
		}
	}

	// Mutating the returned copy must not alter internal state.
	delete(table, "POST /api/v1/alerts")
	if act, ok := LookupRouteAction(http.MethodPost, "/api/v1/alerts/"); !ok || act.Disposition != GrantDirect {
		t.Fatalf("mutating RouteActions copy affected LookupRouteAction: (%+v, %v)", act, ok)
	}

	if got, want := len(RouteActions()), 98; got != want {
		t.Errorf("route table size = %d, want %d", got, want)
	}
	if counts[GrantDirect] != 34 || counts[GrantWithApproval] != 9 || counts[GrantDenied] != 55 {
		t.Errorf("disposition counts = direct:%d approval:%d denied:%d, want direct:34 approval:9 denied:55",
			counts[GrantDirect], counts[GrantWithApproval], counts[GrantDenied])
	}

	// RFC 0012 amendment (a): report create and report delete are Tier B GrantDenied.
	for _, tc := range []struct {
		method, path string
		id           ActionID
		want         GrantDisposition
	}{
		{http.MethodDelete, "/api/v1/me/connected-apps/:grantID/writes", ActionID(audit.OAuthGrantWritesRevoke), GrantDenied},
		{http.MethodPost, "/api/v1/reports/", ActionID(audit.ReportCreate), GrantDenied},
		{http.MethodDelete, "/api/v1/reports/:reportID", ActionID(audit.ReportDelete), GrantDenied},
		{http.MethodPost, "/api/v1/reports/:reportID/run", ActionReportRun, GrantDirect},
		{http.MethodPost, "/api/v1/reports/:reportID/claim", ActionID(audit.ReportClaim), GrantWithApproval},
		{http.MethodPost, "/api/v1/alert-silences/", ActionID(audit.AlertSilenceCreate), GrantDenied},
		{http.MethodPost, "/api/v1/notification-destinations/", ActionID(audit.NotificationDestinationCreate), GrantDenied},
		{http.MethodPost, "/api/v1/collections/:collectionID/members", ActionID(audit.CollectionMemberAdd), GrantDenied},
		{http.MethodPost, "/api/v1/collections/:collectionID/teams", ActionID(audit.CollectionTeamAdd), GrantDenied},
		{http.MethodDelete, "/api/v1/alerts/:alertID", ActionID(audit.AlertDelete), GrantWithApproval},
		{http.MethodPost, "/api/v1/alerts/:alertID/resolve", ActionID(audit.AlertResolve), GrantWithApproval},
		{http.MethodDelete, "/api/v1/saved-queries/:queryID", ActionID(audit.SavedQueryDelete), GrantWithApproval},
		{http.MethodDelete, "/api/v1/dashboards/:dashboardID", ActionID(audit.DashboardDelete), GrantWithApproval},
		{http.MethodDelete, "/api/v1/collections/:collectionID", ActionID(audit.CollectionDelete), GrantWithApproval},
		{http.MethodPut, "/api/v1/collections/:collectionID/items/:queryID", ActionID(audit.CollectionItemUpdate), GrantWithApproval},
		{http.MethodDelete, "/api/v1/teams/:teamID/sources/:sourceID/views/:viewID", ActionID(audit.SavedViewDelete), GrantWithApproval},
	} {
		act, ok := LookupRouteAction(tc.method, tc.path)
		if !ok || act.ID != tc.id || act.Disposition != tc.want {
			t.Errorf("LookupRouteAction(%s %s) = (%+v, %v), want ({ID:%q Disposition:%v}, true)",
				tc.method, tc.path, act, ok, tc.id, tc.want)
		}
	}
}
