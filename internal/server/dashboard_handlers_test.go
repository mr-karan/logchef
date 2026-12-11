package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"

	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/internal/store/sqlite"
	"github.com/mr-karan/logchef/internal/store/sqlite/sqlitetest"
	"github.com/mr-karan/logchef/pkg/models"
)

// newDashboardTestServer builds a Server backed by a fresh temp SQLite store.
func newDashboardTestServer(t *testing.T) *Server {
	t.Helper()
	return newDashboardTestServerAt(t, sqlitetest.Path(t))
}

// newDashboardTestServerAt is newDashboardTestServer on the database file at path.
func newDashboardTestServerAt(t *testing.T, path string) *Server {
	t.Helper()
	s, err := sqlite.New(context.Background(), sqlite.Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Config: config.SQLiteConfig{Path: path},
	})
	if err != nil {
		t.Fatalf("sqlite.New: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return &Server{store: s, baseCtx: t.Context(), log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

// withUser mounts a handler with the given user injected into c.Locals, standing
// in for the requireAuth middleware.
func withUser(app *fiber.App, method, path string, user *models.User, h fiber.Handler) {
	app.Add([]string{method}, path, func(c fiber.Ctx) error {
		c.Locals("user", user)
		c.Locals("auth_method", "session")
		return h(c)
	})
}

func mkTestUser(t *testing.T, s store.Store, email string, role models.UserRole) *models.User {
	t.Helper()
	u := &models.User{Email: email, FullName: email, Role: role, Status: models.UserStatusActive}
	if err := s.CreateUser(context.Background(), u); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	return u
}

// mkTestTeam creates a team, a source, links them, and adds each member. It
// returns the team and source so panel blobs can reference real ids (needed
// now that create/update verify team/source existence and membership).
func mkTestTeam(t *testing.T, s store.Store, name string, members ...*models.User) (*models.Team, *models.Source) {
	t.Helper()
	ctx := context.Background()
	team := &models.Team{Name: name}
	if err := s.CreateTeam(ctx, team); err != nil {
		t.Fatalf("CreateTeam(%s): %v", name, err)
	}
	src := &models.Source{Name: name + "-src", Connection: models.ConnectionInfo{
		Host: "ch:9000", Username: "default", Database: "default", TableName: name + "_src",
	}}
	if err := s.CreateSource(ctx, src); err != nil {
		t.Fatalf("CreateSource(%s): %v", name, err)
	}
	if err := s.AddTeamSource(ctx, team.ID, src.ID); err != nil {
		t.Fatalf("AddTeamSource: %v", err)
	}
	for _, m := range members {
		if err := s.AddTeamMember(ctx, team.ID, m.ID, models.TeamRoleMember); err != nil {
			t.Fatalf("AddTeamMember(%s): %v", m.Email, err)
		}
	}
	return team, src
}

const validDashboardBody = `{"name":"Ops","description":"","panels":{"version":1,"layout":[{"id":"p1","x":0,"y":0,"w":6,"h":2},{"id":"p2","x":6,"y":0,"w":6,"h":2}],"panels":[{"id":"p1","title":"a","type":"timeseries","team_id":1,"source_id":1,"query":"x","query_language":"logchefql"},{"id":"p2","title":"b","type":"stat","team_id":1,"source_id":1,"query":"y","query_language":"logchefql"}]}}`

func TestHandleCreateDashboardValidation(t *testing.T) {
	t.Parallel()
	s := newDashboardTestServer(t)
	user := mkTestUser(t, s.store, "creator@test.dev", models.UserRoleMember)
	// Seed team 1 + source 1 with the creator as a member so the valid body
	// (which references team_id:1/source_id:1) passes the B2/B4 checks.
	mkTestTeam(t, s.store, "team", user)

	app := fiber.New()
	withUser(app, http.MethodPost, "/dashboards", user, s.handleCreateDashboard)

	tests := []struct {
		name string
		body string
		want int
	}{
		{"valid", validDashboardBody, http.StatusCreated},
		{"missing name", `{"name":"","panels":{"version":1,"layout":[],"panels":[]}}`, http.StatusBadRequest},
		{"invalid json body", `{not json`, http.StatusBadRequest},
		{"too many panels", tooManyPanelsBody(), http.StatusBadRequest},
		{"bad panel type", `{"name":"x","panels":{"version":1,"layout":[],"panels":[{"id":"p1","type":"pie","team_id":1,"source_id":1,"query_language":"logchefql"}]}}`, http.StatusBadRequest},
		{"bad width", `{"name":"x","panels":{"version":1,"layout":[{"id":"p1","x":0,"y":0,"w":5,"h":2}],"panels":[]}}`, http.StatusBadRequest},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/dashboards", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			resp, err := doTest(app, req)
			if err != nil {
				t.Fatalf("app.Test: %v", err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != tc.want {
				body, _ := io.ReadAll(resp.Body)
				t.Fatalf("status = %d, want %d (body=%s)", resp.StatusCode, tc.want, body)
			}
		})
	}
}

func tooManyPanelsBody() string {
	panels := make([]string, 0, 25)
	for i := range 25 {
		panels = append(panels, `{"id":"p`+strconv.Itoa(i)+`","type":"stat","team_id":1,"source_id":1,"query_language":"logchefql"}`)
	}
	return `{"name":"x","panels":{"version":1,"layout":[],"panels":[` + strings.Join(panels, ",") + `]}}`
}

// TestHandleUpdateDashboardAuthz verifies edit/delete are gated to the creator
// or a global admin (403 otherwise). This is the path that cannot be curl-checked
// with the admin dev token alone.
func TestHandleUpdateDashboardAuthz(t *testing.T) {
	t.Parallel()
	s := newDashboardTestServer(t)
	creator := mkTestUser(t, s.store, "owner@test.dev", models.UserRoleMember)
	stranger := mkTestUser(t, s.store, "stranger@test.dev", models.UserRoleMember)
	admin := mkTestUser(t, s.store, "admin@test.dev", models.UserRoleAdmin)

	// Seed a dashboard owned by creator.
	dash := &models.Dashboard{
		Name:       "Ops",
		PanelsJSON: json.RawMessage(`{"version":1,"layout":[],"panels":[]}`),
		CreatedBy:  &creator.ID,
	}
	if err := s.store.CreateDashboard(context.Background(), dash); err != nil {
		t.Fatalf("CreateDashboard: %v", err)
	}

	newApp := func(user *models.User) *fiber.App {
		app := fiber.New()
		withUser(app, http.MethodPut, "/dashboards/:dashboardID", user, s.handleUpdateDashboard)
		withUser(app, http.MethodDelete, "/dashboards/:dashboardID", user, s.handleDeleteDashboard)
		return app
	}

	path := "/dashboards/" + strconv.Itoa(dash.ID)
	body := `{"name":"Ops v2","revision":1,"panels":{"version":1,"layout":[],"panels":[]}}`

	// Stranger (non-creator, non-admin) is forbidden from updating and deleting.
	for _, m := range []struct {
		method string
		reader io.Reader
	}{
		{http.MethodPut, strings.NewReader(body)},
		{http.MethodDelete, nil},
	} {
		req := httptest.NewRequest(m.method, path, m.reader)
		req.Header.Set("Content-Type", "application/json")
		resp, err := doTest(newApp(stranger), req)
		if err != nil {
			t.Fatalf("app.Test(%s): %v", m.method, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s by stranger: status = %d, want 403", m.method, resp.StatusCode)
		}
	}

	// Creator can update.
	req := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := doTest(newApp(creator), req)
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		rb, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("update by creator: status = %d, want 200 (body=%s)", resp.StatusCode, rb)
	}
	resp.Body.Close()

	// Global admin can delete even though they are not the creator.
	req = httptest.NewRequest(http.MethodDelete, path, http.NoBody)
	resp, err = doTest(newApp(admin), req)
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete by admin: status = %d, want 200", resp.StatusCode)
	}
}

// updateBody returns a valid update body whose single panel targets the
// given team/source.
func updateBody(t *testing.T, name string, revision *int, teamID models.TeamID, sourceID models.SourceID) string {
	t.Helper()
	body, err := json.Marshal(models.UpdateDashboardRequest{Name: name, Panels: panelBlobJSON(teamID, sourceID), Revision: revision})
	if err != nil {
		t.Fatalf("marshal update body: %v", err)
	}
	return string(body)
}

// TestHandleGetDashboardForbidden verifies the B1 visibility gate: a user who is
// neither the creator, a global admin, nor a member of a referenced team gets
// 403 (not the panel blob).
func TestHandleGetDashboardForbidden(t *testing.T) {
	t.Parallel()
	s := newDashboardTestServer(t)
	creator := mkTestUser(t, s.store, "owner@test.dev", models.UserRoleMember)
	stranger := mkTestUser(t, s.store, "stranger@test.dev", models.UserRoleMember)
	team, src := mkTestTeam(t, s.store, "team", creator)

	dash := &models.Dashboard{Name: "Ops", PanelsJSON: panelBlobJSON(team.ID, src.ID), CreatedBy: &creator.ID}
	if err := s.store.CreateDashboard(context.Background(), dash); err != nil {
		t.Fatalf("CreateDashboard: %v", err)
	}

	path := "/dashboards/" + strconv.Itoa(dash.ID)
	newApp := func(u *models.User) *fiber.App {
		app := fiber.New()
		withUser(app, http.MethodGet, "/dashboards/:dashboardID", u, s.handleGetDashboard)
		return app
	}

	// Stranger is forbidden.
	resp, err := doTest(newApp(stranger), httptest.NewRequest(http.MethodGet, path, http.NoBody))
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("stranger GET: status = %d, want 403", resp.StatusCode)
	}

	// Creator can read it.
	resp, err = doTest(newApp(creator), httptest.NewRequest(http.MethodGet, path, http.NoBody))
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("creator GET: status = %d, want 200", resp.StatusCode)
	}
}

// TestHandleGetDashboardRedaction verifies the B1 per-panel redaction delta at
// the handler level: an any-team viewer (member of team-a, not team-b) receives
// the team-b panel blanked + locked while the team-a panel stays intact; the
// creator gets everything; and the stored blob is untouched by the GET.
func TestHandleGetDashboardRedaction(t *testing.T) {
	t.Parallel()
	s := newDashboardTestServer(t)
	ctx := context.Background()
	creator := mkTestUser(t, s.store, "owner@test.dev", models.UserRoleMember)
	partial := mkTestUser(t, s.store, "partial@test.dev", models.UserRoleMember)

	// partial is a member of team-a only; team-b's source is out of reach.
	teamA, srcA := mkTestTeam(t, s.store, "team-a", creator, partial)
	teamB, srcB := mkTestTeam(t, s.store, "team-b", creator)

	blob := json.RawMessage(fmt.Sprintf(
		`{"version":1,"layout":[{"id":"p1","x":0,"y":0,"w":6,"h":2},{"id":"p2","x":6,"y":0,"w":6,"h":2}],`+
			`"panels":[`+
			`{"id":"p1","title":"A","type":"stat","team_id":%d,"source_id":%d,"query":"queryA","query_language":"logchefql"},`+
			`{"id":"p2","title":"B","type":"stat","team_id":%d,"source_id":%d,"query":"queryB","query_language":"logchefql"}`+
			`]}`,
		int(teamA.ID), int(srcA.ID), int(teamB.ID), int(srcB.ID),
	))
	dash := &models.Dashboard{Name: "shared", PanelsJSON: append(json.RawMessage(nil), blob...), CreatedBy: &creator.ID}
	if err := s.store.CreateDashboard(ctx, dash); err != nil {
		t.Fatalf("CreateDashboard: %v", err)
	}

	path := "/dashboards/" + strconv.Itoa(dash.ID)
	get := func(u *models.User) map[string]struct {
		Query         string `json:"query"`
		QueryLanguage string `json:"query_language"`
		Locked        bool   `json:"locked"`
		Type          string `json:"type"`
		TeamID        int    `json:"team_id"`
	} {
		app := fiber.New()
		withUser(app, http.MethodGet, "/dashboards/:dashboardID", u, s.handleGetDashboard)
		resp, err := doTest(app, httptest.NewRequest(http.MethodGet, path, http.NoBody))
		if err != nil {
			t.Fatalf("app.Test: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s GET: status = %d, want 200", u.Email, resp.StatusCode)
		}
		var env struct {
			Data struct {
				Panels struct {
					Panels []struct {
						ID            string `json:"id"`
						Query         string `json:"query"`
						QueryLanguage string `json:"query_language"`
						Locked        bool   `json:"locked"`
						Type          string `json:"type"`
						TeamID        int    `json:"team_id"`
					} `json:"panels"`
				} `json:"panels"`
			} `json:"data"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
			t.Fatalf("decode: %v", err)
		}
		out := map[string]struct {
			Query         string `json:"query"`
			QueryLanguage string `json:"query_language"`
			Locked        bool   `json:"locked"`
			Type          string `json:"type"`
			TeamID        int    `json:"team_id"`
		}{}
		for _, p := range env.Data.Panels.Panels {
			out[p.ID] = struct {
				Query         string `json:"query"`
				QueryLanguage string `json:"query_language"`
				Locked        bool   `json:"locked"`
				Type          string `json:"type"`
				TeamID        int    `json:"team_id"`
			}{p.Query, p.QueryLanguage, p.Locked, p.Type, p.TeamID}
		}
		return out
	}

	// Partial viewer: p2 blanked + locked, p1 intact, placeholder fields kept.
	pv := get(partial)
	if pv["p1"].Query != "queryA" || pv["p1"].Locked {
		t.Errorf("partial p1 altered: %+v", pv["p1"])
	}
	if !pv["p2"].Locked || pv["p2"].Query != "" || pv["p2"].QueryLanguage != "" {
		t.Errorf("partial p2 not redacted: %+v", pv["p2"])
	}
	if pv["p2"].Type != "stat" || pv["p2"].TeamID != int(teamB.ID) {
		t.Errorf("partial p2 lost placeholder metadata: %+v", pv["p2"])
	}

	// Creator sees both queries unredacted.
	cv := get(creator)
	if cv["p1"].Query != "queryA" || cv["p2"].Query != "queryB" || cv["p1"].Locked || cv["p2"].Locked {
		t.Errorf("creator got a redacted panel: %+v", cv)
	}

	// The stored blob is untouched by the GET.
	reloaded, err := s.store.GetDashboard(ctx, dash.ID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if !strings.Contains(string(reloaded.PanelsJSON), "queryB") {
		t.Errorf("stored blob mutated: %s", reloaded.PanelsJSON)
	}
}

// TestHandleUpdateDashboardRevision verifies the save contract over HTTP: no
// revision is 428 with the reload message, the loaded revision saves once and
// the response carries the new one, and a second save from the same revision
// is 409 with the conflict error type. A refused save leaves the row as it was.
func TestHandleUpdateDashboardRevision(t *testing.T) {
	t.Parallel()
	s := newDashboardTestServer(t)
	creator := mkTestUser(t, s.store, "owner@test.dev", models.UserRoleMember)
	team, src := mkTestTeam(t, s.store, "team", creator)

	dash := &models.Dashboard{Name: "Ops", PanelsJSON: panelBlobJSON(team.ID, src.ID), CreatedBy: &creator.ID}
	if err := s.store.CreateDashboard(context.Background(), dash); err != nil {
		t.Fatalf("CreateDashboard: %v", err)
	}

	app := fiber.New()
	withUser(app, http.MethodPut, "/dashboards/:dashboardID", creator, s.handleUpdateDashboard)
	path := "/dashboards/" + strconv.Itoa(dash.ID)
	put := func(body string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := doTest(app, req)
		if err != nil {
			t.Fatalf("app.Test: %v", err)
		}
		defer resp.Body.Close()
		var decoded map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&decoded); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		return resp.StatusCode, decoded
	}
	stored := func() *models.Dashboard {
		t.Helper()
		d, err := s.store.GetDashboard(context.Background(), dash.ID)
		if err != nil {
			t.Fatalf("GetDashboard: %v", err)
		}
		return d
	}

	for _, name := range []string{"stale body one", "stale body two"} {
		status, resp := put(updateBody(t, name, nil, team.ID, src.ID))
		if status != http.StatusPreconditionRequired || !strings.Contains(fmt.Sprint(resp["message"]), "Reload the page") {
			t.Fatalf("update without a revision: status %d body %v", status, resp)
		}
	}
	status, resp := put(updateBody(t, "Ops v2", nil, team.ID, src.ID))
	if status != http.StatusPreconditionRequired || !strings.Contains(fmt.Sprint(resp["message"]), "Reload the page") {
		t.Fatalf("update without a revision: status %d body %v, want 428 and the reload message", status, resp)
	}
	if d := stored(); d.Name != "Ops" || d.Revision != 1 {
		t.Fatalf("row changed after a 428: name %q revision %d", d.Name, d.Revision)
	}

	loaded := 1
	body := updateBody(t, "Ops v2", &loaded, team.ID, src.ID)
	body = body[:len(body)-1] + `,"updated_at":"2000-01-01T00:00:00Z"}`
	status, resp = put(body)
	if status != http.StatusOK {
		t.Fatalf("update from the loaded revision: status %d body %v, want 200", status, resp)
	}
	if data, _ := resp["data"].(map[string]any); data["revision"] != float64(2) {
		t.Fatalf("response revision = %v, want 2", data["revision"])
	}

	status, resp = put(updateBody(t, "Ops v3", &loaded, team.ID, src.ID))
	if status != http.StatusConflict || resp["error_type"] != string(models.ConflictErrorType) {
		t.Fatalf("second update from the same revision: status %d body %v, want 409 ConflictError", status, resp)
	}
	if d := stored(); d.Name != "Ops v2" || d.Revision != 2 {
		t.Fatalf("row after a 409: name %q revision %d, want Ops v2 at revision 2", d.Name, d.Revision)
	}
}

// panelBlobJSON is the raw panel blob for a single stat panel on team/source.
func panelBlobJSON(teamID models.TeamID, sourceID models.SourceID) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(
		`{"version":1,"layout":[{"id":"p1","x":0,"y":0,"w":6,"h":2}],"panels":[{"id":"p1","title":"a","type":"stat","team_id":%d,"source_id":%d,"query":"x","query_language":"logchefql"}]}`,
		int(teamID), int(sourceID),
	))
}

// TestHandleGetDashboardNotFound verifies a missing id yields 404, not a 500 or
// a mis-handled Send* nil return.
func TestHandleGetDashboardNotFound(t *testing.T) {
	t.Parallel()
	s := newDashboardTestServer(t)
	user := mkTestUser(t, s.store, "viewer@test.dev", models.UserRoleMember)

	app := fiber.New()
	withUser(app, http.MethodGet, "/dashboards/:dashboardID", user, s.handleGetDashboard)

	resp, err := doTest(app, httptest.NewRequest(http.MethodGet, "/dashboards/99999", http.NoBody))
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
}
