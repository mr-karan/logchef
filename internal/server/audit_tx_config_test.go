package server

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/core"
	"github.com/mr-karan/logchef/internal/core/access"
	"github.com/mr-karan/logchef/internal/store/postgres"
	"github.com/mr-karan/logchef/internal/store/postgres/postgrestest"
	"github.com/mr-karan/logchef/pkg/models"
)

// dbState dumps every table but the audit log, each row as text, sorted.
// A request that rolled back leaves it as it was. Sessions keep only their
// ID and user: a request refreshes its session's activity.
func dbState(t *testing.T, e *auditRouteEnv) string {
	t.Helper()
	list := `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`
	if e.backend == "postgres" {
		list = `SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema() AND table_type = 'BASE TABLE'`
	}
	tables := tableNames(t, e, list)
	slices.Sort(tables)
	var out strings.Builder
	for _, table := range tables {
		query := "SELECT * FROM " + table
		switch table {
		case "audit_events", "schema_migrations":
			continue
		case "sessions":
			query = "SELECT id, user_id FROM sessions"
		}
		lines := dumpRows(t, e, query)
		fmt.Fprintf(&out, "%s (%d)\n%s", table, len(lines), strings.Join(lines, ""))
	}
	return out.String()
}

func tableNames(t *testing.T, e *auditRouteEnv, query string) []string {
	t.Helper()
	rows, err := e.raw.QueryContext(context.Background(), query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return tables
}

func dumpRows(t *testing.T, e *auditRouteEnv, query string) []string {
	t.Helper()
	rows, err := e.raw.QueryContext(context.Background(), query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for rows.Next() {
		values := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range values {
			ptrs[i] = &values[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		for i, v := range values {
			if b, ok := v.([]byte); ok {
				values[i] = string(b)
			}
		}
		lines = append(lines, fmt.Sprintf("  %v\n", values))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(lines)
	return lines
}

// configFixture is the team, source, member and saved query most cases use.
type configFixture struct {
	team   *models.Team
	source *models.Source
	member *models.User
	query  *models.SavedQuery
}

func mkConfigFixture(t *testing.T, e *auditRouteEnv) configFixture {
	t.Helper()
	member := mkTestUser(t, e.db, "member@example.com", models.UserRoleMember)
	team, src := mkTestTeam(t, e.db, "config", e.admin, member)
	content := fmt.Sprintf(`{"version":1,"sourceId":%d,"timeRange":{"relative":"15m"},"limit":100,"content":"SELECT 1","variables":[]}`, src.ID)
	q, err := e.db.CreateSavedQuery(context.Background(), src.ID, &team.ID, "errors", "", models.QueryLanguageClickHouseSQL, models.SavedQueryEditorModeNative, content, &e.admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	return configFixture{team: team, source: src, member: member, query: q}
}

func mkCollection(t *testing.T, e *auditRouteEnv) *models.Collection {
	t.Helper()
	coll, err := core.CreateCollection(context.Background(), e.db, e.s.log, "shared", "", e.admin.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	return coll
}

func mkServiceAccount(t *testing.T, e *auditRouteEnv) *models.User {
	t.Helper()
	sa := &models.User{Email: "svc@example.com", FullName: "Service", Role: models.UserRoleMember, Status: models.UserStatusActive, AccountType: models.UserAccountTypeService}
	if err := e.db.CreateUser(context.Background(), sa); err != nil {
		t.Fatal(err)
	}
	return sa
}

func mkToken(t *testing.T, e *auditRouteEnv, owner models.UserID) int {
	t.Helper()
	created, err := core.CreateAPIToken(context.Background(), e.db, e.s.log, &e.s.config.Auth, owner, "fixture", nil, []models.TokenScope{models.TokenScopeProfileRead})
	if err != nil {
		t.Fatal(err)
	}
	return created.APIToken.ID
}

func mkSavedView(t *testing.T, e *auditRouteEnv, f configFixture) *models.SavedView {
	t.Helper()
	v := &models.SavedView{SourceID: f.source.ID, Scope: models.SavedViewScopeTeam, TeamID: &f.team.ID, Name: "errors", CreatedBy: &e.admin.ID, Definition: models.SavedViewDefinition{Version: 1}}
	if err := e.db.CreateSavedView(context.Background(), v); err != nil {
		t.Fatal(err)
	}
	return v
}

func viewsPath(f configFixture, rest string) string {
	return fmt.Sprintf("/api/v1/teams/%d/sources/%d/views%s", f.team.ID, f.source.ID, rest)
}

const emptyDashboard = `{"version":1,"layout":[],"panels":[]}`

func mkDashboard(t *testing.T, e *auditRouteEnv) *models.Dashboard {
	t.Helper()
	d := &models.Dashboard{Name: "Ops", PanelsJSON: []byte(emptyDashboard), CreatedBy: &e.admin.ID}
	if err := e.db.CreateDashboard(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	return d
}

func withShares() auditEnvOption {
	return withConfig(func(c *config.Config) {
		c.Shares = config.SharesConfig{DefaultTTL: time.Hour, MaxQueryTextBytes: 4096}
	})
}

// configCases covers teams, membership, source links, users, service
// accounts, token deletion, collections, saved queries, saved views, query
// shares and dashboards.
var configCases = []txAuditCase{
	{
		name: "team create", route: "POST /api/v1/admin/teams", action: string(audit.TeamCreate), status: http.StatusCreated, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			return txAuditRequest{http.MethodPost, adminPath("/teams"), `{"name":"new-team"}`, e.cookie}
		},
	},
	{
		name: "team update", route: "PUT /api/v1/teams/:teamID", action: string(audit.TeamUpdate), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			return txAuditRequest{http.MethodPut, fmt.Sprintf("/api/v1/teams/%d", f.team.ID), `{"name":"renamed","description":"d"}`, e.cookie}
		},
	},
	{
		name: "team delete", route: "DELETE /api/v1/admin/teams/:teamID", action: string(audit.TeamDelete), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			return txAuditRequest{http.MethodDelete, adminPath("/teams/%d", f.team.ID), "", e.cookie}
		},
	},
	{
		name: "team member add", route: "POST /api/v1/teams/:teamID/members/", action: string(audit.TeamMemberAdd), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			u := mkTestUser(t, e.db, "joiner@example.com", models.UserRoleMember)
			return txAuditRequest{http.MethodPost, fmt.Sprintf("/api/v1/teams/%d/members", f.team.ID), fmt.Sprintf(`{"user_id":%d,"role":"member"}`, u.ID), e.cookie}
		},
	},
	{
		name: "team member update", route: "PUT /api/v1/teams/:teamID/members/:userID", action: string(audit.TeamMemberUpdate), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			return txAuditRequest{http.MethodPut, fmt.Sprintf("/api/v1/teams/%d/members/%d", f.team.ID, f.member.ID), `{"role":"editor"}`, e.cookie}
		},
	},
	{
		name: "team member remove", route: "DELETE /api/v1/teams/:teamID/members/:userID", action: string(audit.TeamMemberRemove), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			return txAuditRequest{http.MethodDelete, fmt.Sprintf("/api/v1/teams/%d/members/%d", f.team.ID, f.member.ID), "", e.cookie}
		},
	},
	{
		name: "team source link", route: "POST /api/v1/teams/:teamID/sources/", action: string(audit.TeamSourceLink), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			_, other := mkTestTeam(t, e.db, "other")
			return txAuditRequest{http.MethodPost, fmt.Sprintf("/api/v1/teams/%d/sources", f.team.ID), fmt.Sprintf(`{"source_id":%d}`, other.ID), e.cookie}
		},
	},
	{
		name: "team source unlink", route: "DELETE /api/v1/teams/:teamID/sources/:sourceID", action: string(audit.TeamSourceUnlink), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			return txAuditRequest{http.MethodDelete, fmt.Sprintf("/api/v1/teams/%d/sources/%d", f.team.ID, f.source.ID), "", e.cookie}
		},
	},
	{
		name: "service account team add", route: "POST /api/v1/admin/service-accounts/:userID/teams", action: string(audit.TeamMemberAdd), status: http.StatusCreated, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			sa := mkServiceAccount(t, e)
			return txAuditRequest{http.MethodPost, adminPath("/service-accounts/%d/teams", sa.ID), fmt.Sprintf(`{"team_id":%d}`, f.team.ID), e.cookie}
		},
	},
	{
		name: "service account team remove", route: "DELETE /api/v1/admin/service-accounts/:userID/teams/:teamID", action: string(audit.TeamMemberRemove), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			sa := mkServiceAccount(t, e)
			if err := e.db.AddTeamMember(context.Background(), f.team.ID, sa.ID, models.TeamRoleMember); err != nil {
				t.Fatal(err)
			}
			return txAuditRequest{http.MethodDelete, adminPath("/service-accounts/%d/teams/%d", sa.ID, f.team.ID), "", e.cookie}
		},
	},
	{
		name: "user update", route: "PUT /api/v1/admin/users/:userID", action: string(audit.UserUpdate), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			return txAuditRequest{http.MethodPut, adminPath("/users/%d", f.member.ID), `{"status":"inactive"}`, e.cookie}
		},
	},
	{
		name: "user delete", route: "DELETE /api/v1/admin/users/:userID", action: string(audit.UserDelete), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			sessionCookie(t, e.db, f.member)
			return txAuditRequest{http.MethodDelete, adminPath("/users/%d", f.member.ID), "", e.cookie}
		},
	},
	{
		name: "service account create", route: "POST /api/v1/admin/service-accounts", action: string(audit.ServiceAccountCreate), status: http.StatusCreated, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			return txAuditRequest{http.MethodPost, adminPath("/service-accounts"), `{"name":"worker"}`, e.cookie}
		},
	},
	{
		name: "service account delete", route: "DELETE /api/v1/admin/service-accounts/:userID", action: string(audit.ServiceAccountDelete), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			sa := mkServiceAccount(t, e)
			mkToken(t, e, sa.ID)
			return txAuditRequest{http.MethodDelete, adminPath("/service-accounts/%d", sa.ID), "", e.cookie}
		},
	},
	{
		name: "token delete", route: "DELETE /api/v1/me/tokens/:tokenID", action: string(audit.APITokenDelete), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			id := mkToken(t, e, e.admin.ID)
			return txAuditRequest{http.MethodDelete, fmt.Sprintf("/api/v1/me/tokens/%d", id), "", e.cookie}
		},
	},
	{
		name: "service account token delete", route: "DELETE /api/v1/admin/service-accounts/:userID/tokens/:tokenID", action: string(audit.APITokenDelete), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			sa := mkServiceAccount(t, e)
			id := mkToken(t, e, sa.ID)
			return txAuditRequest{http.MethodDelete, adminPath("/service-accounts/%d/tokens/%d", sa.ID, id), "", e.cookie}
		},
	},
	{
		name: "collection create", route: "POST /api/v1/collections/", action: string(audit.CollectionCreate), status: http.StatusCreated, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			return txAuditRequest{http.MethodPost, "/api/v1/collections", `{"name":"new"}`, e.cookie}
		},
	},
	{
		name: "collection update", route: "PUT /api/v1/collections/:collectionID", action: string(audit.CollectionUpdate), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			coll := mkCollection(t, e)
			return txAuditRequest{http.MethodPut, fmt.Sprintf("/api/v1/collections/%d", coll.ID), `{"name":"renamed","description":"d"}`, e.cookie}
		},
	},
	{
		name: "collection delete", route: "DELETE /api/v1/collections/:collectionID", action: string(audit.CollectionDelete), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			coll := mkCollection(t, e)
			return txAuditRequest{http.MethodDelete, fmt.Sprintf("/api/v1/collections/%d", coll.ID), "", e.cookie}
		},
	},
	{
		name: "collection member add", route: "POST /api/v1/collections/:collectionID/members", action: string(audit.CollectionMemberAdd), status: http.StatusCreated, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			coll := mkCollection(t, e)
			return txAuditRequest{http.MethodPost, fmt.Sprintf("/api/v1/collections/%d/members", coll.ID), fmt.Sprintf(`{"user_id":%d,"role":"member"}`, f.member.ID), e.cookie}
		},
	},
	{
		name: "collection member update", route: "PUT /api/v1/collections/:collectionID/members/:userID", action: string(audit.CollectionMemberUpdate), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			coll := mkCollection(t, e)
			if _, err := core.AddCollectionMember(context.Background(), e.db, e.s.log, coll.ID, e.admin.ID, f.member.ID, models.CollectionRoleMember, nil); err != nil {
				t.Fatal(err)
			}
			return txAuditRequest{http.MethodPut, fmt.Sprintf("/api/v1/collections/%d/members/%d", coll.ID, f.member.ID), `{"role":"editor"}`, e.cookie}
		},
	},
	{
		name: "collection member remove", route: "DELETE /api/v1/collections/:collectionID/members/:userID", action: string(audit.CollectionMemberRemove), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			coll := mkCollection(t, e)
			if _, err := core.AddCollectionMember(context.Background(), e.db, e.s.log, coll.ID, e.admin.ID, f.member.ID, models.CollectionRoleMember, nil); err != nil {
				t.Fatal(err)
			}
			return txAuditRequest{http.MethodDelete, fmt.Sprintf("/api/v1/collections/%d/members/%d", coll.ID, f.member.ID), "", e.cookie}
		},
	},
	{
		name: "collection team add", route: "POST /api/v1/collections/:collectionID/teams", action: string(audit.CollectionTeamAdd), status: http.StatusCreated, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			coll := mkCollection(t, e)
			return txAuditRequest{http.MethodPost, fmt.Sprintf("/api/v1/collections/%d/teams", coll.ID), fmt.Sprintf(`{"team_id":%d}`, f.team.ID), e.cookie}
		},
	},
	{
		name: "collection team remove", route: "DELETE /api/v1/collections/:collectionID/teams/:teamID", action: string(audit.CollectionTeamRemove), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			coll := mkCollection(t, e)
			if _, err := core.AddCollectionTeam(context.Background(), e.db, e.s.log, coll.ID, access.SessionPrincipal(e.admin), f.team.ID, nil); err != nil {
				t.Fatal(err)
			}
			return txAuditRequest{http.MethodDelete, fmt.Sprintf("/api/v1/collections/%d/teams/%d", coll.ID, f.team.ID), "", e.cookie}
		},
	},
	{
		name: "collection item add", route: "POST /api/v1/collections/:collectionID/items", action: string(audit.CollectionItemAdd), status: http.StatusCreated, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			coll := mkCollection(t, e)
			return txAuditRequest{http.MethodPost, fmt.Sprintf("/api/v1/collections/%d/items", coll.ID), fmt.Sprintf(`{"saved_query_id":%d}`, f.query.ID), e.cookie}
		},
	},
	{
		name: "collection item update", route: "PUT /api/v1/collections/:collectionID/items/:queryID", action: string(audit.CollectionItemUpdate), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			coll := mkCollection(t, e)
			if _, _, err := core.AddCollectionItem(context.Background(), e.db, e.s.log, coll.ID, access.SessionPrincipal(e.admin), f.query.ID, 0, models.CollectionLinkPin, nil); err != nil {
				t.Fatal(err)
			}
			return txAuditRequest{http.MethodPut, fmt.Sprintf("/api/v1/collections/%d/items/%d", coll.ID, f.query.ID), `{"kind":"managed"}`, e.cookie}
		},
	},
	{
		name: "collection item remove", route: "DELETE /api/v1/collections/:collectionID/items/:queryID", action: string(audit.CollectionItemRemove), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			coll := mkCollection(t, e)
			if _, _, err := core.AddCollectionItem(context.Background(), e.db, e.s.log, coll.ID, access.SessionPrincipal(e.admin), f.query.ID, 0, models.CollectionLinkPin, nil); err != nil {
				t.Fatal(err)
			}
			return txAuditRequest{http.MethodDelete, fmt.Sprintf("/api/v1/collections/%d/items/%d", coll.ID, f.query.ID), "", e.cookie}
		},
	},
	{
		name: "saved query create", route: "POST /api/v1/saved-queries/", action: string(audit.SavedQueryCreate), status: http.StatusCreated, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			content := fmt.Sprintf(`{"version":1,"sourceId":%d,"timeRange":{"relative":"15m"},"limit":100,"content":"SELECT 1","variables":[]}`, f.source.ID)
			return txAuditRequest{http.MethodPost, "/api/v1/saved-queries", fmt.Sprintf(`{"name":"new","source_id":%d,"query_language":"clickhouse-sql","editor_mode":"native","query_content":%q}`, f.source.ID, content), e.cookie}
		},
	},
	{
		name: "saved query update", route: "PUT /api/v1/saved-queries/:queryID", action: string(audit.SavedQueryUpdate), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			return txAuditRequest{http.MethodPut, fmt.Sprintf("/api/v1/saved-queries/%d", f.query.ID), `{"name":"renamed"}`, e.cookie}
		},
	},
	{
		name: "saved query delete", route: "DELETE /api/v1/saved-queries/:queryID", action: string(audit.SavedQueryDelete), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			return txAuditRequest{http.MethodDelete, fmt.Sprintf("/api/v1/saved-queries/%d", f.query.ID), "", e.cookie}
		},
	},
	{
		name: "saved view create", route: "POST /api/v1/teams/:teamID/sources/:sourceID/views", action: string(audit.SavedViewCreate), status: http.StatusCreated, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			return txAuditRequest{http.MethodPost, viewsPath(f, ""), `{"name":"mine","scope":"personal","definition":{"version":1}}`, e.cookie}
		},
	},
	{
		name: "saved view update", route: "PUT /api/v1/teams/:teamID/sources/:sourceID/views/:viewID", action: string(audit.SavedViewUpdate), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			v := mkSavedView(t, e, f)
			return txAuditRequest{http.MethodPut, viewsPath(f, fmt.Sprintf("/%d", v.ID)), fmt.Sprintf(`{"name":"renamed","definition":{"version":1},"revision":%d}`, v.Revision), e.cookie}
		},
	},
	{
		name: "saved view delete", route: "DELETE /api/v1/teams/:teamID/sources/:sourceID/views/:viewID", action: string(audit.SavedViewDelete), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			v := mkSavedView(t, e, f)
			return txAuditRequest{http.MethodDelete, viewsPath(f, fmt.Sprintf("/%d", v.ID)), "", e.cookie}
		},
	},
	{
		name: "saved view set default", route: "PUT /api/v1/teams/:teamID/sources/:sourceID/views/:viewID/default", action: string(audit.SavedViewSetDefault), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			v := mkSavedView(t, e, f)
			return txAuditRequest{http.MethodPut, viewsPath(f, fmt.Sprintf("/%d/default", v.ID)), "", e.cookie}
		},
	},
	{
		name: "saved view clear default", route: "DELETE /api/v1/teams/:teamID/sources/:sourceID/views/:viewID/default", action: string(audit.SavedViewClearDefault), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			v := mkSavedView(t, e, f)
			if _, err := e.db.SetSavedViewDefault(context.Background(), v.ID); err != nil {
				t.Fatal(err)
			}
			return txAuditRequest{http.MethodDelete, viewsPath(f, fmt.Sprintf("/%d/default", v.ID)), "", e.cookie}
		},
	},
	{
		name: "query share create", route: "POST /api/v1/teams/:teamID/sources/:sourceID/query-shares", action: string(audit.QueryShareCreate), status: http.StatusCreated, state: dbState,
		options: []auditEnvOption{withShares()},
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			return txAuditRequest{http.MethodPost, fmt.Sprintf("/api/v1/teams/%d/sources/%d/query-shares", f.team.ID, f.source.ID),
				`{"payload":{"version":2,"mode":"logchefql","query":"level:error","limit":100,"time_range":{"relative":"15m"}}}`, e.cookie}
		},
	},
	{
		name: "query share delete", route: "DELETE /api/v1/query-shares/:token", action: string(audit.QueryShareDelete), status: http.StatusNoContent, state: dbState,
		options: []auditEnvOption{withShares()},
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			f := mkConfigFixture(t, e)
			now := time.Now().UTC()
			share := &models.QueryShare{Token: "fixture-share-token-0001", SourceID: f.source.ID, TeamID: &f.team.ID, CreatedBy: e.admin.ID,
				Payload: []byte(`{"version":2,"mode":"logchefql","query":"level:error","limit":100}`), ExpiresAt: now.Add(time.Hour), CreatedAt: now}
			if err := e.db.CreateQueryShare(context.Background(), share); err != nil {
				t.Fatal(err)
			}
			return txAuditRequest{http.MethodDelete, "/api/v1/query-shares/" + share.Token, "", e.cookie}
		},
	},
	{
		name: "dashboard create", route: "POST /api/v1/dashboards/", action: string(audit.DashboardCreate), status: http.StatusCreated, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			return txAuditRequest{http.MethodPost, "/api/v1/dashboards", `{"name":"Ops","description":"","panels":` + emptyDashboard + `}`, e.cookie}
		},
	},
	{
		name: "dashboard update", route: "PUT /api/v1/dashboards/:dashboardID", action: string(audit.DashboardUpdate), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			d := mkDashboard(t, e)
			return txAuditRequest{http.MethodPut, fmt.Sprintf("/api/v1/dashboards/%d", d.ID), fmt.Sprintf(`{"name":"Ops 2","description":"","revision":%d,"panels":%s}`, d.Revision, emptyDashboard), e.cookie}
		},
	},
	{
		name: "dashboard delete", route: "DELETE /api/v1/dashboards/:dashboardID", action: string(audit.DashboardDelete), status: http.StatusOK, state: dbState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			d := mkDashboard(t, e)
			return txAuditRequest{http.MethodDelete, fmt.Sprintf("/api/v1/dashboards/%d", d.ID), "", e.cookie}
		},
	},
}

// TestConfigRoutesRollBackWithTheirAuditEvent: an audit insert that fails
// rolls the change back.
func TestConfigRoutesRollBackWithTheirAuditEvent(t *testing.T) {
	t.Parallel()
	runTxAuditCases(t, configCases)
}

// A busy database under the audit insert answers the audit 503 without the
// Retry-After that collections send for a busy database.
func TestAuditBusyDropsRetryAfterOnCollections(t *testing.T) {
	t.Parallel()
	e, faults := newFaultyAuditEnv(t, newServerTestDB(t))
	faults.arm(auditFault{tx: true, err: fmt.Errorf("insert audit event: %w: database is locked", models.ErrDatabaseBusy)})
	resp := e.do(http.MethodPost, "/api/v1/collections", `{"name":"busy"}`, e.cookie)
	if resp.status != http.StatusServiceUnavailable || !strings.Contains(string(resp.body), msgAuditUnavailable) || resp.header.Get(fiber.HeaderRetryAfter) != "" {
		t.Errorf("collection create with a busy audit insert: %d %s Retry-After %q, want the audit 503 without Retry-After", resp.status, resp.body, resp.header.Get(fiber.HeaderRetryAfter))
	}
}

// Saved query create checks the query against the source's provider, which
// reads the source on its own connection, before its transaction takes one.
// With a pool of one connection, a check inside the transaction waits for
// itself.
func TestSavedQueryCreateDoesNotHoldAConnectionAcrossTheProviderCheck(t *testing.T) {
	t.Parallel()
	dsn := postgrestest.DSN(t)
	db, err := postgres.New(context.Background(), postgres.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Config: config.PostgresConfig{DSN: dsn, MaxOpenConns: 1}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	e := newAuditRouteEnvOn(t, db)
	f := mkConfigFixture(t, e)
	content := fmt.Sprintf(`{"version":1,"sourceId":%d,"timeRange":{"relative":"15m"},"limit":100,"content":"SELECT 1","variables":[]}`, f.source.ID)
	body := fmt.Sprintf(`{"name":"one-conn","source_id":%d,"query_language":"clickhouse-sql","editor_mode":"native","query_content":%q}`, f.source.ID, content)
	done := make(chan auditResp, 1)
	go func() { done <- e.do(http.MethodPost, "/api/v1/saved-queries", body, e.cookie) }()
	select {
	case resp := <-done:
		wantStatus(t, resp, http.StatusCreated)
	case <-time.After(15 * time.Second):
		t.Fatal("saved query create did not finish with one database connection")
	}
}
