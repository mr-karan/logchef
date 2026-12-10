package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v3"

	"github.com/mr-karan/logchef/internal/clickhouse"
	"github.com/mr-karan/logchef/internal/datasource"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

type sourceReadHook struct {
	store.Store
	call       int
	reads      int
	beforeRead func(context.Context, models.SourceID) error
}

func (db *sourceReadHook) GetSource(ctx context.Context, id models.SourceID) (*models.Source, error) {
	db.reads++
	if db.reads == db.call {
		if err := db.beforeRead(ctx, id); err != nil {
			return nil, err
		}
	}
	return db.Store.GetSource(ctx, id)
}

func TestTeamGetSourceAfterUnreachableRemoteEdit(t *testing.T) {
	s := newDashboardTestServer(t)
	s.clickhouse = clickhouse.NewManager(s.log)
	t.Cleanup(func() { _ = s.clickhouse.Close() })
	s.datasources = datasource.NewService(s.store, s.log)
	s.datasources.Register(datasource.NewClickHouseProvider(s.clickhouse, s.log))
	source := &models.Source{Name: "original", SourceType: models.SourceTypeClickHouse,
		Connection: models.ConnectionInfo{Host: "127.0.0.1:0", Database: "system", TableName: "one"}}
	if err := s.store.CreateSource(t.Context(), source); err != nil {
		t.Fatal(err)
	}
	if err := s.datasources.InitializeSource(t.Context(), source); err != nil {
		t.Fatal(err)
	}
	_, authorized := authorizeTestSource(t, s.store, source.ID)
	source.Name, source.Connection.Host = "edited remotely", "[::1]:0"
	if err := s.store.UpdateSource(t.Context(), source); err != nil {
		t.Fatal(err)
	}

	app := fiber.New()
	app.Get("/api/v1/teams/:teamID/sources/:sourceID", s.handleGetTeamSource)
	path := fmt.Sprintf("/api/v1/teams/%d/sources/%d", authorized.TeamID(), source.ID)
	get := func(t *testing.T, status int) []byte {
		t.Helper()
		resp, err := doTest(app, httptest.NewRequest(http.MethodGet, path, http.NoBody))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != status {
			t.Fatalf("team source status = %d, want %d: %s", resp.StatusCode, status, body)
		}
		return body
	}
	t.Run("unreachable", func(t *testing.T) {
		var result struct {
			Data models.SourceResponse `json:"data"`
		}
		if err := json.Unmarshal(get(t, http.StatusOK), &result); err != nil {
			t.Fatal(err)
		}
		var conn models.ConnectionInfo
		if err := json.Unmarshal(result.Data.Connection, &conn); err != nil {
			t.Fatal(err)
		}
		if result.Data.IsConnected || result.Data.Name != source.Name || conn.Host != source.Connection.Host {
			t.Fatalf("team source = %q at %q, connected=%v", result.Data.Name, conn.Host, result.Data.IsConnected)
		}
	})
	databaseFailure := func(context.Context, models.SourceID) error {
		return errors.New("metadata database unavailable")
	}
	// The metadata lookup and the connection refresh each read the source
	// before the failed probe sends the request to the fallback reload.
	const fallbackRead = 3
	for _, tc := range []struct {
		name       string
		call       int
		beforeRead func(context.Context, models.SourceID) error
		status     int
	}{
		{"not found", 1, func(context.Context, models.SourceID) error { return models.ErrNotFound }, http.StatusNotFound},
		{"database failure", 1, databaseFailure, http.StatusInternalServerError},
		{"fallback reload database failure", fallbackRead, databaseFailure, http.StatusInternalServerError},
		{"fallback reload after deletion", fallbackRead, s.store.DeleteSource, http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &sourceReadHook{Store: s.store, call: tc.call, beforeRead: tc.beforeRead}
			s.datasources = datasource.NewService(db, s.log)
			if tc.call == fallbackRead {
				s.datasources.Register(datasource.NewClickHouseProvider(s.clickhouse, s.log))
			}
			get(t, tc.status)
		})
	}
}

func TestUpdateTeamMemberRoleHTTP(t *testing.T) {
	ctx := context.Background()
	s := newAuthzTestServer(t)
	admin := mkTestUser(t, s.store, "admin@example.com", models.UserRoleAdmin)
	teamAdmin := mkTestUser(t, s.store, "lead@example.com", models.UserRoleMember)
	member := mkTestUser(t, s.store, "member@example.com", models.UserRoleMember)
	outsider := mkTestUser(t, s.store, "outsider@example.com", models.UserRoleMember)

	team := &models.Team{Name: "Crux"}
	other := &models.Team{Name: "Nomad"}
	for _, tm := range []*models.Team{team, other} {
		if err := s.store.CreateTeam(ctx, tm); err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range []struct {
		team *models.Team
		user *models.User
		role models.TeamRole
	}{
		{team, teamAdmin, models.TeamRoleAdmin},
		{team, member, models.TeamRoleMember},
		{other, teamAdmin, models.TeamRoleMember},
		{other, member, models.TeamRoleMember},
	} {
		if err := s.store.AddTeamMember(ctx, m.team.ID, m.user.ID, m.role); err != nil {
			t.Fatal(err)
		}
	}
	path := func(tm *models.Team, u *models.User) string {
		return fmt.Sprintf("/api/v1/teams/%d/members/%d", tm.ID, u.ID)
	}
	roleOf := func(tm *models.Team, u *models.User) models.TeamRole {
		t.Helper()
		m, err := s.store.GetTeamMember(ctx, tm.ID, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		if m == nil {
			return ""
		}
		return m.Role
	}
	adminSession := withSession(sessionCookie(t, s.store, admin))
	teamAdminSession := withSession(sessionCookie(t, s.store, teamAdmin))

	t.Run("team admin changes a member's role", func(t *testing.T) {
		resp := doAuthzRequest(t, s, http.MethodPut, path(team, member), `{"role":"editor"}`, teamAdminSession)
		if resp.status != http.StatusOK {
			t.Fatalf("status = %d (%q), want 200", resp.status, resp.message)
		}
		if got := roleOf(team, member); got != models.TeamRoleEditor {
			t.Fatalf("role = %q, want editor", got)
		}
	})

	t.Run("does not re-add a user who is not a member", func(t *testing.T) {
		resp := doAuthzRequest(t, s, http.MethodPut, path(team, outsider), `{"role":"admin"}`, adminSession)
		if resp.status != http.StatusNotFound {
			t.Fatalf("status = %d (%q), want 404", resp.status, resp.message)
		}
		if got := roleOf(team, outsider); got != "" {
			t.Fatalf("outsider became a %q member", got)
		}
	})

	t.Run("rejects an unknown role", func(t *testing.T) {
		resp := doAuthzRequest(t, s, http.MethodPut, path(team, member), `{"role":"owner"}`, adminSession)
		if resp.status != http.StatusBadRequest {
			t.Fatalf("status = %d (%q), want 400", resp.status, resp.message)
		}
		if got := roleOf(team, member); got != models.TeamRoleEditor {
			t.Fatalf("role = %q, want editor unchanged", got)
		}
	})

	t.Run("rejects a missing team", func(t *testing.T) {
		resp := doAuthzRequest(t, s, http.MethodPut, fmt.Sprintf("/api/v1/teams/999999/members/%d", member.ID), `{"role":"member"}`, adminSession)
		if resp.status != http.StatusNotFound {
			t.Fatalf("status = %d (%q), want 404", resp.status, resp.message)
		}
	})

	t.Run("a plain member of the team cannot change roles", func(t *testing.T) {
		resp := doAuthzRequest(t, s, http.MethodPut, path(other, teamAdmin), `{"role":"admin"}`, teamAdminSession)
		if resp.status != http.StatusForbidden {
			t.Fatalf("status = %d (%q), want 403", resp.status, resp.message)
		}
		if got := roleOf(other, teamAdmin); got != models.TeamRoleMember {
			t.Fatalf("role = %q, want member unchanged", got)
		}
	})

	t.Run("token needs teams:write", func(t *testing.T) {
		readOnly := doAuthzRequest(t, s, http.MethodPut, path(team, member), `{"role":"member"}`, withBearer(apiToken(t, s, admin, models.TokenScopeTeamsRead)))
		if readOnly.status != http.StatusForbidden {
			t.Errorf("teams:read status = %d, want 403", readOnly.status)
		}
		writer := doAuthzRequest(t, s, http.MethodPut, path(team, member), `{"role":"member"}`, withBearer(apiToken(t, s, admin, models.TokenScopeTeamsWrite)))
		if writer.status != http.StatusOK {
			t.Errorf("teams:write status = %d (%q), want 200", writer.status, writer.message)
		}
	})
}
