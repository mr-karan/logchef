package oauth

import (
	"maps"
	"net/http"
	"strings"

	"github.com/mr-karan/logchef/internal/audit"
)

// ActionID names an HTTP route or tool action in the S2 OAuth grant policy.
// Audited routes use their audit.Action; unaudited mutating routes use their
// canonical <resource>.<verb> name (for example ActionReportRun for
// POST /api/v1/reports/:reportID/run).
type ActionID string

// Non-audited action IDs referenced by the S2 grant table.
const (
	ActionReportRun            ActionID = "report.run"
	ActionReportPreview        ActionID = "report.preview"
	ActionAlertTest            ActionID = "alert.test"
	ActionAlertBacktest        ActionID = "alert.backtest"
	ActionQueryCancel          ActionID = "query.cancel"
	ActionQueryHistogram       ActionID = "query.histogram"
	ActionQueryContext         ActionID = "query.context"
	ActionQueryGenerateSQL     ActionID = "query.generate_sql"
	ActionLogchefQLTranslate   ActionID = "logchefql.translate"
	ActionLogchefQLValidate    ActionID = "logchefql.validate"
	ActionPreferencesUpdate    ActionID = "preferences.update"
	ActionSourceValidate       ActionID = "source.validate"
	ActionSchemaAdvisorRefresh ActionID = "schema_advisor.refresh"
	ActionAskChefTurn          ActionID = "ask_chef.turn"
)

// GrantDisposition classifies whether an OAuth grant may invoke an action.
// The zero value is GrantDenied so an unset disposition fails closed.
type GrantDisposition uint8

const (
	// GrantDenied means the action is never reachable by an OAuth grant.
	GrantDenied GrantDisposition = iota
	// GrantDirect means an OAuth grant holding the route's required scope may
	// invoke the action directly (still subject to ownership and outbound checks).
	GrantDirect
	// GrantWithApproval means the action requires an explicit per-action human
	// approval (RFC 0012 S4). Until approvals exist, it fails closed with 403.
	GrantWithApproval
)

// String returns a stable label for logs and test failures.
func (d GrantDisposition) String() string {
	switch d {
	case GrantDenied:
		return "denied"
	case GrantDirect:
		return "direct"
	case GrantWithApproval:
		return "approval"
	default:
		return "unknown"
	}
}

// RouteKey identifies a normalized HTTP route as "METHOD /api/v1/path/:param".
type RouteKey string

// Action is one entry in the S2 per-action grant allowlist.
type Action struct {
	ID          ActionID
	Disposition GrantDisposition
}

const teamSourceRoutePrefix = "/api/v1/teams/:teamID/sources/:sourceID"

// routeActions is the single checked-in S2 decision table for every mutating
// /api/v1 route (POST, PUT, PATCH, DELETE). Any unlisted mutating route fails
// closed with 403 for OAuth principals and fails the route-walk test.
var routeActions = map[RouteKey]Action{
	// Auth & browser session lifecycle (Tier C).
	"POST /api/v1/auth/local/login": {ID: ActionID(audit.SessionLogin), Disposition: GrantDenied},
	"POST /api/v1/auth/logout":      {ID: ActionID(audit.SessionLogout), Disposition: GrantDenied},

	// Profile, password, API tokens (Tier C / Tier D).
	"PUT /api/v1/me/preferences":        {ID: ActionPreferencesUpdate, Disposition: GrantDenied},
	"PUT /api/v1/me/password":           {ID: ActionID(audit.UserPasswordChange), Disposition: GrantDenied},
	"POST /api/v1/me/tokens":            {ID: ActionID(audit.APITokenCreate), Disposition: GrantDenied},
	"DELETE /api/v1/me/tokens/:tokenID": {ID: ActionID(audit.APITokenDelete), Disposition: GrantDenied},

	// OAuth consent & connected apps (Tier C).
	"POST /api/v1/oauth/requests/:requestID/decision":  {ID: ActionID(audit.OAuthConsentApprove), Disposition: GrantDenied},
	"DELETE /api/v1/me/connected-apps/:grantID":        {ID: ActionID(audit.OAuthGrantRevoke), Disposition: GrantDenied},
	"DELETE /api/v1/me/connected-apps/:grantID/writes": {ID: ActionID(audit.OAuthGrantWritesRevoke), Disposition: GrantDenied},

	// Query shares (Tier A).
	"DELETE /api/v1/query-shares/:token":              {ID: ActionID(audit.QueryShareDelete), Disposition: GrantDirect},
	"POST " + teamSourceRoutePrefix + "/query-shares": {ID: ActionID(audit.QueryShareCreate), Disposition: GrantDirect},

	// Admin: users & service accounts (Tier C).
	"POST /api/v1/admin/users":                                      {ID: ActionID(audit.UserCreate), Disposition: GrantDenied},
	"PUT /api/v1/admin/users/:userID":                               {ID: ActionID(audit.UserUpdate), Disposition: GrantDenied},
	"DELETE /api/v1/admin/users/:userID":                            {ID: ActionID(audit.UserDelete), Disposition: GrantDenied},
	"POST /api/v1/admin/users/:userID/password":                     {ID: ActionID(audit.UserPasswordSet), Disposition: GrantDenied},
	"POST /api/v1/admin/service-accounts":                           {ID: ActionID(audit.ServiceAccountCreate), Disposition: GrantDenied},
	"DELETE /api/v1/admin/service-accounts/:userID":                 {ID: ActionID(audit.ServiceAccountDelete), Disposition: GrantDenied},
	"POST /api/v1/admin/service-accounts/:userID/tokens":            {ID: ActionID(audit.APITokenCreate), Disposition: GrantDenied},
	"DELETE /api/v1/admin/service-accounts/:userID/tokens/:tokenID": {ID: ActionID(audit.APITokenDelete), Disposition: GrantDenied},
	"POST /api/v1/admin/service-accounts/:userID/teams":             {ID: ActionID(audit.TeamMemberAdd), Disposition: GrantDenied},
	"DELETE /api/v1/admin/service-accounts/:userID/teams/:teamID":   {ID: ActionID(audit.TeamMemberRemove), Disposition: GrantDenied},

	// Admin: teams, sources, schema advisor, settings (Tier B / Tier C).
	"POST /api/v1/admin/teams":                                                     {ID: ActionID(audit.TeamCreate), Disposition: GrantDenied},
	"DELETE /api/v1/admin/teams/:teamID":                                           {ID: ActionID(audit.TeamDelete), Disposition: GrantDenied},
	"POST /api/v1/admin/sources":                                                   {ID: ActionID(audit.SourceCreate), Disposition: GrantDenied},
	"POST /api/v1/admin/sources/validate":                                          {ID: ActionSourceValidate, Disposition: GrantDenied},
	"PUT /api/v1/admin/sources/:sourceID":                                          {ID: ActionID(audit.SourceUpdate), Disposition: GrantDenied},
	"DELETE /api/v1/admin/sources/:sourceID":                                       {ID: ActionID(audit.SourceDelete), Disposition: GrantDenied},
	"POST /api/v1/admin/sources/:sourceID/advisor/refresh":                         {ID: ActionSchemaAdvisorRefresh, Disposition: GrantDenied},
	"PUT /api/v1/admin/sources/:sourceID/advisor/schedule":                         {ID: ActionID(audit.SchemaAdvisorScheduleUpdate), Disposition: GrantDenied},
	"PUT /api/v1/admin/sources/:sourceID/advisor/findings/:findingID/dismissal":    {ID: ActionID(audit.SchemaAdvisorDismissalCreate), Disposition: GrantDenied},
	"DELETE /api/v1/admin/sources/:sourceID/advisor/findings/:findingID/dismissal": {ID: ActionID(audit.SchemaAdvisorDismissalDelete), Disposition: GrantDenied},
	"PUT /api/v1/admin/settings/:key":                                              {ID: ActionID(audit.SettingUpdate), Disposition: GrantDenied},
	"DELETE /api/v1/admin/settings/:key":                                           {ID: ActionID(audit.SettingDelete), Disposition: GrantDenied},
	"POST /api/v1/admin/settings/test-email":                                       {ID: ActionID(audit.SettingTest), Disposition: GrantDenied},

	// Teams, members, and source links (Tier B).
	"PUT /api/v1/teams/:teamID":                      {ID: ActionID(audit.TeamUpdate), Disposition: GrantDenied},
	"POST /api/v1/teams/:teamID/members":             {ID: ActionID(audit.TeamMemberAdd), Disposition: GrantDenied},
	"PUT /api/v1/teams/:teamID/members/:userID":      {ID: ActionID(audit.TeamMemberUpdate), Disposition: GrantDenied},
	"DELETE /api/v1/teams/:teamID/members/:userID":   {ID: ActionID(audit.TeamMemberRemove), Disposition: GrantDenied},
	"POST /api/v1/teams/:teamID/sources":             {ID: ActionID(audit.TeamSourceLink), Disposition: GrantDenied},
	"DELETE /api/v1/teams/:teamID/sources/:sourceID": {ID: ActionID(audit.TeamSourceUnlink), Disposition: GrantDenied},

	// Collections (Tier A curation, Tier B sharing).
	"POST /api/v1/collections":                                 {ID: ActionID(audit.CollectionCreate), Disposition: GrantDirect},
	"PUT /api/v1/collections/:collectionID":                    {ID: ActionID(audit.CollectionUpdate), Disposition: GrantDirect},
	"DELETE /api/v1/collections/:collectionID":                 {ID: ActionID(audit.CollectionDelete), Disposition: GrantWithApproval},
	"POST /api/v1/collections/:collectionID/members":           {ID: ActionID(audit.CollectionMemberAdd), Disposition: GrantDenied},
	"PUT /api/v1/collections/:collectionID/members/:userID":    {ID: ActionID(audit.CollectionMemberUpdate), Disposition: GrantDenied},
	"DELETE /api/v1/collections/:collectionID/members/:userID": {ID: ActionID(audit.CollectionMemberRemove), Disposition: GrantDenied},
	"POST /api/v1/collections/:collectionID/teams":             {ID: ActionID(audit.CollectionTeamAdd), Disposition: GrantDenied},
	"DELETE /api/v1/collections/:collectionID/teams/:teamID":   {ID: ActionID(audit.CollectionTeamRemove), Disposition: GrantDenied},
	// Approval for every kind until P13 can split by body: a managed link
	// hands edit authority over the query to the collection's editors.
	"POST /api/v1/collections/:collectionID/items":            {ID: ActionID(audit.CollectionItemAdd), Disposition: GrantWithApproval},
	"PUT /api/v1/collections/:collectionID/items/:queryID":    {ID: ActionID(audit.CollectionItemUpdate), Disposition: GrantWithApproval},
	"DELETE /api/v1/collections/:collectionID/items/:queryID": {ID: ActionID(audit.CollectionItemRemove), Disposition: GrantDirect},

	// Saved queries (Tier A).
	"POST /api/v1/saved-queries":            {ID: ActionID(audit.SavedQueryCreate), Disposition: GrantDirect},
	"PUT /api/v1/saved-queries/:queryID":    {ID: ActionID(audit.SavedQueryUpdate), Disposition: GrantDirect},
	"DELETE /api/v1/saved-queries/:queryID": {ID: ActionID(audit.SavedQueryDelete), Disposition: GrantWithApproval},

	// Explore queries, exports, and LogchefQL helpers (POST reads / CLI exports under logs:read).
	"POST " + teamSourceRoutePrefix + "/logs/query":                 {ID: ActionID(audit.QueryRun), Disposition: GrantDirect},
	"POST " + teamSourceRoutePrefix + "/logs/windowed":              {ID: ActionID(audit.QueryRun), Disposition: GrantDirect},
	"POST " + teamSourceRoutePrefix + "/logs/export":                {ID: ActionID(audit.LogExportCreate), Disposition: GrantDirect},
	"POST " + teamSourceRoutePrefix + "/logs/query/:queryID/cancel": {ID: ActionQueryCancel, Disposition: GrantDirect},
	"POST " + teamSourceRoutePrefix + "/exports":                    {ID: ActionID(audit.LogExportCreate), Disposition: GrantDirect},
	"POST " + teamSourceRoutePrefix + "/logs/histogram":             {ID: ActionQueryHistogram, Disposition: GrantDirect},
	"POST " + teamSourceRoutePrefix + "/logs/context":               {ID: ActionQueryContext, Disposition: GrantDirect},
	"POST " + teamSourceRoutePrefix + "/generate-sql":               {ID: ActionQueryGenerateSQL, Disposition: GrantDirect},
	"POST " + teamSourceRoutePrefix + "/logchefql/translate":        {ID: ActionLogchefQLTranslate, Disposition: GrantDirect},
	"POST " + teamSourceRoutePrefix + "/logchefql/validate":         {ID: ActionLogchefQLValidate, Disposition: GrantDirect},
	"POST " + teamSourceRoutePrefix + "/logchefql/query":            {ID: ActionID(audit.QueryRun), Disposition: GrantDirect},

	// Saved Explorer views (Tier A).
	"POST " + teamSourceRoutePrefix + "/views":                   {ID: ActionID(audit.SavedViewCreate), Disposition: GrantDirect},
	"PUT " + teamSourceRoutePrefix + "/views/:viewID":            {ID: ActionID(audit.SavedViewUpdate), Disposition: GrantDirect},
	"DELETE " + teamSourceRoutePrefix + "/views/:viewID":         {ID: ActionID(audit.SavedViewDelete), Disposition: GrantWithApproval},
	"PUT " + teamSourceRoutePrefix + "/views/:viewID/default":    {ID: ActionID(audit.SavedViewSetDefault), Disposition: GrantDirect},
	"DELETE " + teamSourceRoutePrefix + "/views/:viewID/default": {ID: ActionID(audit.SavedViewClearDefault), Disposition: GrantDirect},

	// Ask Chef (browser session only, Tier D).
	"POST /api/v1/ask-chef/turns": {ID: ActionAskChefTurn, Disposition: GrantDenied},

	// Alerts (Tier A writes/previews/read-POSTs; delete & resolve gated by S4).
	"POST /api/v1/alerts":                  {ID: ActionID(audit.AlertCreate), Disposition: GrantDirect},
	"POST /api/v1/alerts/preview":          {ID: ActionID(audit.AlertCreate), Disposition: GrantDirect},
	"POST /api/v1/alerts/test":             {ID: ActionAlertTest, Disposition: GrantDirect},
	"POST /api/v1/alerts/backtest":         {ID: ActionAlertBacktest, Disposition: GrantDirect},
	"PUT /api/v1/alerts/:alertID":          {ID: ActionID(audit.AlertUpdate), Disposition: GrantDirect},
	"PUT /api/v1/alerts/:alertID/preview":  {ID: ActionID(audit.AlertUpdate), Disposition: GrantDirect},
	"DELETE /api/v1/alerts/:alertID":       {ID: ActionID(audit.AlertDelete), Disposition: GrantWithApproval},
	"POST /api/v1/alerts/:alertID/resolve": {ID: ActionID(audit.AlertResolve), Disposition: GrantWithApproval},

	// Alert silences (Tier B in first cut).
	"POST /api/v1/alert-silences":              {ID: ActionID(audit.AlertSilenceCreate), Disposition: GrantDenied},
	"PUT /api/v1/alert-silences/:silenceID":    {ID: ActionID(audit.AlertSilenceUpdate), Disposition: GrantDenied},
	"DELETE /api/v1/alert-silences/:silenceID": {ID: ActionID(audit.AlertSilenceDelete), Disposition: GrantDenied},

	// Notification destinations (Tier B).
	"POST /api/v1/notification-destinations":                  {ID: ActionID(audit.NotificationDestinationCreate), Disposition: GrantDenied},
	"POST /api/v1/notification-destinations/test":             {ID: ActionID(audit.NotificationDestinationTest), Disposition: GrantDenied},
	"PUT /api/v1/notification-destinations/:destinationID":    {ID: ActionID(audit.NotificationDestinationUpdate), Disposition: GrantDenied},
	"DELETE /api/v1/notification-destinations/:destinationID": {ID: ActionID(audit.NotificationDestinationDelete), Disposition: GrantDenied},

	// Dashboards (Tier A).
	"POST /api/v1/dashboards":                {ID: ActionID(audit.DashboardCreate), Disposition: GrantDirect},
	"PUT /api/v1/dashboards/:dashboardID":    {ID: ActionID(audit.DashboardUpdate), Disposition: GrantDirect},
	"DELETE /api/v1/dashboards/:dashboardID": {ID: ActionID(audit.DashboardDelete), Disposition: GrantWithApproval},

	// Scheduled reports (create/delete/preview/leave are Tier B GrantDenied;
	// inside-only update/pause/resume/run are Tier A GrantDirect; claim is S4).
	"POST /api/v1/reports":                           {ID: ActionID(audit.ReportCreate), Disposition: GrantDenied},
	"PUT /api/v1/reports/:reportID":                  {ID: ActionID(audit.ReportUpdate), Disposition: GrantDirect},
	"DELETE /api/v1/reports/:reportID":               {ID: ActionID(audit.ReportDelete), Disposition: GrantDenied},
	"POST /api/v1/reports/:reportID/pause":           {ID: ActionID(audit.ReportPause), Disposition: GrantDirect},
	"POST /api/v1/reports/:reportID/resume":          {ID: ActionID(audit.ReportResume), Disposition: GrantDirect},
	"POST /api/v1/reports/:reportID/claim":           {ID: ActionID(audit.ReportClaim), Disposition: GrantWithApproval},
	"POST /api/v1/reports/:reportID/run":             {ID: ActionReportRun, Disposition: GrantDirect},
	"POST /api/v1/reports/:reportID/preview":         {ID: ActionReportPreview, Disposition: GrantDenied},
	"DELETE /api/v1/reports/:reportID/recipients/me": {ID: ActionID(audit.ReportRecipientRemove), Disposition: GrantDenied},
}

var actionDispositions = buildActionDispositions()

func buildActionDispositions() map[ActionID]GrantDisposition {
	out := make(map[ActionID]GrantDisposition, len(routeActions))
	for key, act := range routeActions {
		method, path, ok := strings.Cut(string(key), " ")
		if !ok || NewRouteKey(method, path) != key {
			panic("oauth: unnormalized route key " + string(key))
		}
		if act.ID == "" {
			panic("oauth: empty action ID for " + string(key))
		}
		if prev, exists := out[act.ID]; exists && prev != act.Disposition {
			panic("oauth: conflicting dispositions for action " + string(act.ID))
		}
		out[act.ID] = act.Disposition
	}
	return out
}

// NormalizeRoutePath trims trailing slashes from non-root route patterns so
// Fiber group roots (e.g. "/api/v1/alerts/") match "/api/v1/alerts".
func NormalizeRoutePath(path string) string {
	if len(path) > 1 {
		return strings.TrimRight(path, "/")
	}
	return path
}

// NewRouteKey returns the normalized lookup key "METHOD /path" for a route.
func NewRouteKey(method, path string) RouteKey {
	return RouteKey(strings.ToUpper(method) + " " + NormalizeRoutePath(path))
}

// IsMutatingMethod reports whether method is gated by the S2 action allowlist.
func IsMutatingMethod(method string) bool {
	switch strings.ToUpper(method) {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

// LookupRouteAction returns the S2 grant action for an HTTP method and Fiber
// route pattern. Unlisted routes return (Action{}, false) and fail closed.
func LookupRouteAction(method, routePath string) (Action, bool) {
	act, ok := routeActions[NewRouteKey(method, routePath)]
	return act, ok
}

// LookupAction returns the S2 grant disposition for an ActionID, for reuse by
// non-HTTP entrypoints such as the MCP server. Unknown actions fail closed.
func LookupAction(id ActionID) (GrantDisposition, bool) {
	d, ok := actionDispositions[id]
	return d, ok
}

// RouteActions returns a copy of the checked-in S2 route action table.
func RouteActions() map[RouteKey]Action {
	return maps.Clone(routeActions)
}
