package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gofiber/fiber/v3"

	"github.com/mr-karan/logchef/internal/core"
	"github.com/mr-karan/logchef/internal/core/access"
	"github.com/mr-karan/logchef/internal/oauth"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

func TestCreateTokenSessionOnlyHTTP(t *testing.T) {
	for _, serviceAccount := range []bool{false, true} {
		for _, tc := range []struct {
			name        string
			request     models.CreateAPITokenRequest
			session     bool
			serviceOnly bool
			want        int
			wantType    models.ErrorType
		}{
			{"bearer wildcard refused", models.CreateAPITokenRequest{Scopes: []models.TokenScope{models.TokenScopeLogsRead}}, false, false, fiber.StatusUnauthorized, models.SessionRequiredErrorType},
			{"bearer child wildcard refused", models.CreateAPITokenRequest{Scopes: []models.TokenScope{models.TokenScopeAll}}, false, false, fiber.StatusUnauthorized, models.SessionRequiredErrorType},
			{"session unrestricted", models.CreateAPITokenRequest{Scopes: []models.TokenScope{models.TokenScopeAll}}, true, false, fiber.StatusCreated, ""},
			{"session scoped", models.CreateAPITokenRequest{Scopes: []models.TokenScope{models.TokenScopeLogsRead, models.TokenScopeTokensRead}}, true, false, fiber.StatusCreated, ""},
			{"default session scopes", models.CreateAPITokenRequest{}, true, true, fiber.StatusCreated, ""},
			{"unknown scope", models.CreateAPITokenRequest{Scopes: []models.TokenScope{"unknown"}}, true, false, fiber.StatusBadRequest, ""},
			{"unknown after wildcard", models.CreateAPITokenRequest{Scopes: []models.TokenScope{models.TokenScopeAll, "unknown"}}, true, false, fiber.StatusBadRequest, ""},
			{"retired tokens:write", models.CreateAPITokenRequest{Scopes: []models.TokenScope{models.TokenScopeTokensWrite}}, true, false, fiber.StatusBadRequest, ""},
			{"retired users:write", models.CreateAPITokenRequest{Scopes: []models.TokenScope{models.TokenScopeUsersWrite}}, true, false, fiber.StatusBadRequest, ""},
			{"retired settings:write", models.CreateAPITokenRequest{Scopes: []models.TokenScope{models.TokenScopeSettingsWrite}}, true, false, fiber.StatusBadRequest, ""},
		} {
			if tc.serviceOnly && !serviceAccount {
				continue
			}
			t.Run(fmt.Sprintf("service=%t/%s", serviceAccount, tc.name), func(t *testing.T) {
				s := newAuthzTestServer(t)
				user := mkTestUser(t, s.store, "admin@example.com", models.UserRoleAdmin)
				path := "/api/v1/me/tokens"
				target := user
				if serviceAccount {
					account, err := core.CreateServiceAccount(context.Background(), s.store, s.log, "Test bot")
					if err != nil {
						t.Fatal(err)
					}
					target = account
					path = fmt.Sprintf("/api/v1/admin/service-accounts/%d/tokens", account.ID)
				}
				var auth func(*http.Request)
				if tc.session {
					auth = withSession(sessionCookie(t, s.store, user))
				} else {
					parent, err := core.CreateAPIToken(context.Background(), s.store, s.log, &s.config.Auth, user.ID, "parent", nil, []models.TokenScope{models.TokenScopeAll})
					if err != nil {
						t.Fatal(err)
					}
					auth = withBearer(parent.Token)
				}
				before, err := core.ListAPITokensForUser(context.Background(), s.store, target.ID)
				if err != nil {
					t.Fatal(err)
				}
				tc.request.Name = "child"
				body, err := json.Marshal(tc.request)
				if err != nil {
					t.Fatal(err)
				}
				resp := doAuthzRequest(t, s, http.MethodPost, path, string(body), auth)
				if resp.status != tc.want {
					t.Fatalf("status = %d (%q), want %d", resp.status, resp.message, tc.want)
				}
				if tc.wantType != "" && resp.errorType != string(tc.wantType) {
					t.Fatalf("error_type = %q, want %q", resp.errorType, tc.wantType)
				}
				after, err := core.ListAPITokensForUser(context.Background(), s.store, target.ID)
				if err != nil {
					t.Fatal(err)
				}
				if tc.want != fiber.StatusCreated {
					if len(after) != len(before) {
						t.Fatalf("denied request created a token: before=%d after=%d", len(before), len(after))
					}
					return
				}
				if len(after) != len(before)+1 {
					t.Fatalf("token count = %d, want %d", len(after), len(before)+1)
				}
				var child *models.APIToken
				for _, token := range after {
					if token.Name == "child" {
						child = token
					}
				}
				if child == nil {
					t.Fatal("created child token not stored")
				}
				wantScopes := tc.request.Scopes
				if serviceAccount && len(wantScopes) == 0 {
					wantScopes = core.ReadOnlyTokenScopes()
				}
				if !slices.Equal(child.Scopes, wantScopes) {
					t.Errorf("stored scopes = %v, want %v", child.Scopes, wantScopes)
				}
			})
		}
	}
}

func TestUpdateLastAdminHTTP(t *testing.T) {
	for _, body := range []string{`{"role":"member"}`, `{"status":"inactive"}`, `{"role":"member","status":"inactive"}`} {
		t.Run(body, func(t *testing.T) {
			s := newAuthzTestServer(t)
			admin := mkTestUser(t, s.store, "admin@example.com", models.UserRoleAdmin)
			resp := doAuthzRequest(t, s, http.MethodPut, fmt.Sprintf("/api/v1/admin/users/%d", admin.ID), body, withSession(sessionCookie(t, s.store, admin)))
			if resp.status != fiber.StatusBadRequest {
				t.Fatalf("status = %d (%q), want 400", resp.status, resp.message)
			}
			if resp.message != core.ErrCannotDeleteLastAdmin.Error() {
				t.Fatalf("message = %q, want %q", resp.message, core.ErrCannotDeleteLastAdmin.Error())
			}
		})
	}
}

func TestCreateTokenRejectsOtherAuthMethods(t *testing.T) {
	for _, serviceAccount := range []bool{false, true} {
		for _, method := range []string{"oauth", "unknown", "token"} {
			t.Run(fmt.Sprintf("service=%t/%s", serviceAccount, method), func(t *testing.T) {
				s := newAuthzTestServer(t)
				user := mkTestUser(t, s.store, "admin@example.com", models.UserRoleAdmin)
				target := user
				path := "/tokens"
				handler := s.handleCreateAPIToken
				if serviceAccount {
					var err error
					target, err = core.CreateServiceAccount(context.Background(), s.store, s.log, "Test bot")
					if err != nil {
						t.Fatal(err)
					}
					path = fmt.Sprintf("/%d/tokens", target.ID)
					handler = s.handleCreateServiceAccountToken
				}
				app := fiber.New()
				app.Use(func(c fiber.Ctx) error {
					c.Locals("user", user)
					c.Locals("auth_method", method)
					if method == "oauth" {
						c.Locals("oauth_token", &oauth.AccessToken{Principal: access.OAuthPrincipal(user, 1, "client", []models.TokenScope{models.TokenScopeTokensWrite})})
					}
					return c.Next()
				})
				app.Post("/tokens", handler)
				app.Post("/:userID/tokens", handler)
				req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"name":"child","scopes":["logs:read"]}`))
				req.Header.Set("Content-Type", "application/json")
				resp, err := doTest(app, req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				if resp.StatusCode != fiber.StatusForbidden {
					t.Fatalf("status = %d, want 403", resp.StatusCode)
				}
				tokens, err := core.ListAPITokensForUser(context.Background(), s.store, target.ID)
				if err != nil {
					t.Fatal(err)
				}
				if len(tokens) != 0 {
					t.Fatalf("denied request stored %d tokens", len(tokens))
				}
			})
		}
	}
}

func TestUserAdminGrantHTTP(t *testing.T) {
	for _, tc := range []struct {
		name      string
		session   bool
		update    bool
		body      string
		want      int
		role      models.UserRole
		persisted bool
	}{
		{"wildcard token create admin refused", false, false, `{"role":"admin"}`, fiber.StatusUnauthorized, "", false},
		{"wildcard token promote member refused", false, true, `{"role":"admin"}`, fiber.StatusUnauthorized, models.UserRoleMember, true},
		{"wildcard token create member refused", false, false, `{"role":"member"}`, fiber.StatusUnauthorized, "", false},
		{"wildcard token edit member refused", false, true, `{"full_name":"Updated Member"}`, fiber.StatusUnauthorized, models.UserRoleMember, true},
		{"session create admin", true, false, `{"role":"admin"}`, fiber.StatusCreated, models.UserRoleAdmin, true},
		{"session create member", true, false, `{"role":"member"}`, fiber.StatusCreated, models.UserRoleMember, true},
		{"session default member", true, false, `{}`, fiber.StatusCreated, models.UserRoleMember, true},
		{"session promote member", true, true, `{"role":"admin"}`, fiber.StatusOK, models.UserRoleAdmin, true},
		{"session edit member", true, true, `{"full_name":"Updated Member"}`, fiber.StatusOK, models.UserRoleMember, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newAuthzTestServer(t)
			admin := mkTestUser(t, s.store, "admin@example.com", models.UserRoleAdmin)
			var auth func(*http.Request)
			if tc.session {
				auth = withSession(sessionCookie(t, s.store, admin))
			} else {
				auth = withBearer(apiToken(t, s, admin, models.TokenScopeAll))
			}
			method, path := http.MethodPost, "/api/v1/admin/users"
			var body map[string]string
			if err := json.Unmarshal([]byte(tc.body), &body); err != nil {
				t.Fatal(err)
			}
			if tc.update {
				member := mkTestUser(t, s.store, "target@example.com", models.UserRoleMember)
				method = http.MethodPut
				path = fmt.Sprintf("%s/%d", path, member.ID)
			} else {
				body["email"] = "target@example.com"
				body["full_name"] = "Target User"
			}
			payload, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			resp := doAuthzRequest(t, s, method, path, string(payload), auth)
			if resp.status != tc.want {
				t.Fatalf("status = %d (%q), want %d", resp.status, resp.message, tc.want)
			}
			if tc.want == fiber.StatusUnauthorized && resp.errorType != string(models.SessionRequiredErrorType) {
				t.Errorf("error_type = %q, want %q", resp.errorType, models.SessionRequiredErrorType)
			}
			user, err := core.GetUserByEmail(context.Background(), s.store, "target@example.com")
			if !tc.persisted {
				if !errors.Is(err, core.ErrUserNotFound) {
					t.Fatalf("denied creation persisted a user: user=%v err=%v", user, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if user.Role != tc.role {
				t.Errorf("stored role = %q, want %q", user.Role, tc.role)
			}
			if tc.update && resp.status == fiber.StatusOK && body["full_name"] != "" && user.FullName != body["full_name"] {
				t.Errorf("stored name = %q, want %q", user.FullName, body["full_name"])
			}
		})
	}
}

func TestServiceAccountRoleHTTP(t *testing.T) {
	s := newAuthzTestServer(t)
	admin := mkTestUser(t, s.store, "admin@example.com", models.UserRoleAdmin)
	bearerResp := doAuthzRequest(t, s, http.MethodPost, "/api/v1/admin/service-accounts", `{"name":"Test bot","role":"admin"}`, withBearer(apiToken(t, s, admin, models.TokenScopeAll)))
	if bearerResp.status != fiber.StatusUnauthorized || bearerResp.errorType != string(models.SessionRequiredErrorType) {
		t.Fatalf("bearer status = %d error_type = %q, want 401 session_required", bearerResp.status, bearerResp.errorType)
	}
	resp := doAuthzRequest(t, s, http.MethodPost, "/api/v1/admin/service-accounts", `{"name":"Test bot","role":"admin"}`, withSession(sessionCookie(t, s.store, admin)))
	if resp.status != fiber.StatusCreated {
		t.Fatalf("status = %d (%q), want 201", resp.status, resp.message)
	}
	accounts, err := core.ListServiceAccounts(context.Background(), s.store)
	if err != nil {
		t.Fatal(err)
	}
	if len(accounts) != 1 || accounts[0].Role != models.UserRoleMember {
		t.Fatalf("service-account creation must produce one member, got %v", accounts)
	}
}

func TestUserAdminTransitionHTTP(t *testing.T) {
	for _, tc := range []struct {
		name         string
		session      bool
		beforeRole   models.UserRole
		beforeStatus models.UserStatus
		body         string
		want         int
		afterRole    models.UserRole
		afterStatus  models.UserStatus
	}{
		{"wildcard token reactivate admin refused", false, models.UserRoleAdmin, models.UserStatusInactive, `{"status":"active"}`, fiber.StatusUnauthorized, models.UserRoleAdmin, models.UserStatusInactive},
		{"wildcard token deactivate admin refused", false, models.UserRoleAdmin, models.UserStatusActive, `{"status":"inactive"}`, fiber.StatusUnauthorized, models.UserRoleAdmin, models.UserStatusActive},
		{"session reactivate admin", true, models.UserRoleAdmin, models.UserStatusInactive, `{"status":"active"}`, fiber.StatusOK, models.UserRoleAdmin, models.UserStatusActive},
		{"session deactivate admin", true, models.UserRoleAdmin, models.UserStatusActive, `{"status":"inactive"}`, fiber.StatusOK, models.UserRoleAdmin, models.UserStatusInactive},
		{"session edit active admin", true, models.UserRoleAdmin, models.UserStatusActive, `{"full_name":"Changed Name"}`, fiber.StatusOK, models.UserRoleAdmin, models.UserStatusActive},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newAuthzTestServer(t)
			admin := mkTestUser(t, s.store, "admin@example.com", models.UserRoleAdmin)
			target, err := core.CreateUser(context.Background(), s.store, s.log, access.SystemPrincipal(), "target@example.com", "Target User", tc.beforeRole, tc.beforeStatus)
			if err != nil {
				t.Fatal(err)
			}
			var auth func(*http.Request)
			if tc.session {
				auth = withSession(sessionCookie(t, s.store, admin))
			} else {
				auth = withBearer(apiToken(t, s, admin, models.TokenScopeAll))
			}
			resp := doAuthzRequest(t, s, http.MethodPut, fmt.Sprintf("/api/v1/admin/users/%d", target.ID), tc.body, auth)
			if resp.status != tc.want {
				t.Errorf("status = %d (%q), want %d", resp.status, resp.message, tc.want)
			}
			stored, err := core.GetUser(context.Background(), s.store, target.ID)
			if err != nil {
				t.Fatal(err)
			}
			if stored.Role != tc.afterRole || stored.Status != tc.afterStatus {
				t.Errorf("stored role/status = %s/%s, want %s/%s", stored.Role, stored.Status, tc.afterRole, tc.afterStatus)
			}
			wantName := "Target User"
			if tc.want == fiber.StatusOK && strings.Contains(tc.body, "Changed Name") {
				wantName = "Changed Name"
			}
			if stored.FullName != wantName {
				t.Errorf("stored name = %q, want %q", stored.FullName, wantName)
			}
		})
	}
}

func TestUserWriteBearerRefusalDoesNotLeakTokenInLogs(t *testing.T) {
	for _, update := range []bool{false, true} {
		t.Run(fmt.Sprintf("update=%t", update), func(t *testing.T) {
			var logs syncLogBuffer
			s := newAuthzTestServer(t, slog.New(slog.NewJSONHandler(&logs, nil)))
			admin := mkTestUser(t, s.store, "audit-admin@example.com", models.UserRoleAdmin)
			token := apiToken(t, s, admin, models.TokenScopeAll)
			method, path := http.MethodPost, "/api/v1/admin/users"
			body := `{"email":"audit-target@example.com","full_name":"Audit Target","role":"admin"}`
			if update {
				member := mkTestUser(t, s.store, "audit-target@example.com", models.UserRoleMember)
				method, path = http.MethodPut, fmt.Sprintf("%s/%d", path, member.ID)
				body = `{"role":"admin"}`
			}
			logs.Reset()
			resp := doAuthzRequest(t, s, method, path, body, withBearer(token))
			if resp.status != fiber.StatusUnauthorized || resp.errorType != string(models.SessionRequiredErrorType) {
				t.Fatalf("status = %d error_type = %q, want 401 session_required", resp.status, resp.errorType)
			}
			if strings.Contains(logs.String(), token) {
				t.Error("audit log contains token secret")
			}
		})
	}
}

func TestAdminAccountHandlersRejectMissingUsers(t *testing.T) {
	s := newAuthzTestServer(t)
	admin := mkTestUser(t, s.store, "admin@example.com", models.UserRoleAdmin)
	cookie := sessionCookie(t, s.store, admin)

	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/users/999999"},
		{http.MethodPut, "/users/999999"},
		{http.MethodDelete, "/users/999999"},
		{http.MethodGet, "/service-accounts/999999/tokens"},
		{http.MethodPost, "/service-accounts/999999/tokens"},
		{http.MethodDelete, "/service-accounts/999999/tokens/1"},
		{http.MethodGet, "/service-accounts/999999/teams"},
		{http.MethodPost, "/service-accounts/999999/teams"},
		{http.MethodDelete, "/service-accounts/999999/teams/1"},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "/api/v1/admin"+tc.path, strings.NewReader(`{}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", "http://"+req.Host)
			req.AddCookie(cookie)
			resp, err := doTest(s.app, req)
			if err != nil {
				t.Fatalf("app.Test: %v", err)
			}
			defer resp.Body.Close()
			var body Response
			if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if resp.StatusCode != http.StatusNotFound || body.Status != "error" || strings.Contains(body.Message, "panic") {
				t.Errorf("status = %d, body = %+v, want 404 error without panic", resp.StatusCode, body)
			}
		})
	}
}

// brokenUserStore fails to read one user, as a store does when its database is
// down.
type brokenUserStore struct {
	store.Store
	id atomic.Int64
}

func (s *brokenUserStore) GetUser(ctx context.Context, id models.UserID) (*models.User, error) {
	if int64(id) == s.id.Load() {
		return nil, errors.New("disk I/O error")
	}
	return s.Store.GetUser(ctx, id)
}

func TestServiceAccountRoutesReportDatabaseFailure(t *testing.T) {
	var broken *brokenUserStore
	e := newAuditRouteEnv(t, withAuditStore(func(db store.Store) store.Store {
		broken = &brokenUserStore{Store: db}
		return broken
	}))
	account := mkServiceAccount(t, e)
	broken.id.Store(int64(account.ID))
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "tokens"},
		{http.MethodPost, "tokens"},
		{http.MethodDelete, "tokens/1"},
		{http.MethodGet, "teams"},
		{http.MethodPost, "teams"},
		{http.MethodDelete, "teams/1"},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			resp := e.do(tc.method, fmt.Sprintf("/api/v1/admin/service-accounts/%d/%s", account.ID, tc.path), `{}`, e.cookie)
			if resp.status != http.StatusInternalServerError || !strings.Contains(string(resp.body), `"Error getting service account"`) {
				t.Errorf("status = %d, body = %s, want 500 with the generic message", resp.status, resp.body)
			}
		})
	}
}

func TestAdminListAllTeamMembershipsHTTP(t *testing.T) {
	ctx := context.Background()
	s := newAuthzTestServer(t)
	admin := mkTestUser(t, s.store, "admin@example.com", models.UserRoleAdmin)
	alice := mkTestUser(t, s.store, "alice@example.com", models.UserRoleMember)
	bob := mkTestUser(t, s.store, "bob@example.com", models.UserRoleMember)

	crux := &models.Team{Name: "Crux"}
	nomad := &models.Team{Name: "Nomad"}
	empty := &models.Team{Name: "Empty"}
	for _, team := range []*models.Team{crux, nomad, empty} {
		if err := s.store.CreateTeam(ctx, team); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.store.SetTeamManaged(ctx, nomad.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := s.store.AddTeamMember(ctx, crux.ID, alice.ID, models.TeamRoleAdmin); err != nil {
		t.Fatal(err)
	}
	if err := s.store.AddTeamMember(ctx, nomad.ID, alice.ID, models.TeamRoleMember); err != nil {
		t.Fatal(err)
	}
	if err := s.store.AddTeamMember(ctx, nomad.ID, bob.ID, models.TeamRoleEditor); err != nil {
		t.Fatal(err)
	}

	t.Run("session returns all memberships sorted with managed flag", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/team-memberships", http.NoBody)
		req.AddCookie(sessionCookie(t, s.store, admin))
		resp, err := doTest(s.app, req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200", resp.StatusCode)
		}
		var envelope struct {
			Status string                         `json:"status"`
			Data   []models.TeamMembershipSummary `json:"data"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
			t.Fatal(err)
		}
		if len(envelope.Data) != 3 {
			t.Fatalf("got %d memberships, want 3: %+v", len(envelope.Data), envelope.Data)
		}
		if envelope.Data[0].TeamName != "Crux" || envelope.Data[0].UserID != alice.ID || envelope.Data[0].Role != models.TeamRoleAdmin || envelope.Data[0].TeamManaged {
			t.Errorf("row[0] = %+v, want Crux/alice/admin/unmanaged", envelope.Data[0])
		}
		if envelope.Data[1].TeamName != "Nomad" || envelope.Data[1].UserID != alice.ID || envelope.Data[1].Role != models.TeamRoleMember || !envelope.Data[1].TeamManaged {
			t.Errorf("row[1] = %+v, want Nomad/alice/member/managed", envelope.Data[1])
		}
		if envelope.Data[2].TeamName != "Nomad" || envelope.Data[2].UserID != bob.ID || envelope.Data[2].Role != models.TeamRoleEditor || !envelope.Data[2].TeamManaged {
			t.Errorf("row[2] = %+v, want Nomad/bob/editor/managed", envelope.Data[2])
		}
	})

	t.Run("auth and token scope checks", func(t *testing.T) {
		memberResp := doAuthzRequest(t, s, http.MethodGet, "/api/v1/admin/team-memberships", "", withSession(sessionCookie(t, s.store, alice)))
		if memberResp.status != http.StatusForbidden {
			t.Errorf("non-admin status = %d, want 403", memberResp.status)
		}
		wrongScope := doAuthzRequest(t, s, http.MethodGet, "/api/v1/admin/team-memberships", "", withBearer(apiToken(t, s, admin, models.TokenScopeUsersRead)))
		if wrongScope.status != http.StatusForbidden {
			t.Errorf("missing teams:read status = %d, want 403", wrongScope.status)
		}
		okScope := doAuthzRequest(t, s, http.MethodGet, "/api/v1/admin/team-memberships", "", withBearer(apiToken(t, s, admin, models.TokenScopeTeamsRead)))
		if okScope.status != http.StatusOK {
			t.Errorf("teams:read status = %d (%q), want 200", okScope.status, okScope.message)
		}
	})
}

// TestServiceAccountLifecycleHTTP drives the admin service-account routes in
// order: create and list the account, issue, list and revoke a token, join
// and leave a team, and delete the account. A human user is not a service
// account to any of them.
func TestServiceAccountLifecycleHTTP(t *testing.T) {
	s := newAuthzTestServer(t)
	admin := mkTestUser(t, s.store, "admin@example.com", models.UserRoleAdmin)
	team, _ := mkTestTeam(t, s.store, "bots", admin)
	cookie := sessionCookie(t, s.store, admin)
	call := func(method, path, body string, want int, data any) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://"+req.Host)
		req.AddCookie(cookie)
		resp, err := doTest(s.app, req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		var envelope struct {
			Data    json.RawMessage `json:"data"`
			Message string          `json:"message"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
			t.Fatalf("%s %s: decode: %v", method, path, err)
		}
		if resp.StatusCode != want {
			t.Fatalf("%s %s = %d (%q), want %d", method, path, resp.StatusCode, envelope.Message, want)
		}
		if data != nil {
			if err := json.Unmarshal(envelope.Data, data); err != nil {
				t.Fatalf("%s %s: data %s: %v", method, path, envelope.Data, err)
			}
		}
	}
	listAccounts := func() []models.UserID {
		var accounts []models.User
		call(http.MethodGet, "/api/v1/admin/service-accounts", "", http.StatusOK, &accounts)
		ids := make([]models.UserID, 0, len(accounts))
		for _, a := range accounts {
			ids = append(ids, a.ID)
		}
		return ids
	}

	var account models.User
	call(http.MethodPost, "/api/v1/admin/service-accounts", `{"name":"Deploy bot"}`, http.StatusCreated, &account)
	if ids := listAccounts(); !slices.Equal(ids, []models.UserID{account.ID}) {
		t.Fatalf("service accounts = %v, want only %d", ids, account.ID)
	}
	base := fmt.Sprintf("/api/v1/admin/service-accounts/%d", account.ID)

	var created models.CreateAPITokenResponse
	call(http.MethodPost, base+"/tokens", `{"name":"deploy","scopes":["logs:read"]}`, http.StatusCreated, &created)
	var tokens []models.APIToken
	call(http.MethodGet, base+"/tokens", "", http.StatusOK, &tokens)
	if len(tokens) != 1 || tokens[0].ID != created.APIToken.ID || tokens[0].Name != "deploy" {
		t.Fatalf("service account tokens = %+v, want the deploy token", tokens)
	}
	apiToken(t, s, admin, models.TokenScopeLogsRead)
	call(http.MethodGet, "/api/v1/me/tokens", "", http.StatusOK, &tokens)
	if len(tokens) != 1 || tokens[0].Name != "authz" {
		t.Errorf("the admin's own tokens = %+v, want only the admin's authz token", tokens)
	}

	var teams []models.UserTeamDetails
	call(http.MethodPost, base+"/teams", fmt.Sprintf(`{"team_id":%d}`, team.ID), http.StatusCreated, nil)
	call(http.MethodPost, base+"/teams", `{"team_id":999999}`, http.StatusNotFound, nil)
	call(http.MethodGet, base+"/teams", "", http.StatusOK, &teams)
	if len(teams) != 1 || teams[0].ID != team.ID || teams[0].Role != models.TeamRoleMember {
		t.Fatalf("service account teams = %+v, want member of %d", teams, team.ID)
	}
	call(http.MethodDelete, fmt.Sprintf("%s/teams/%d", base, team.ID), "", http.StatusOK, nil)
	call(http.MethodGet, base+"/teams", "", http.StatusOK, &teams)
	if len(teams) != 0 {
		t.Fatalf("service account teams after removal = %+v, want none", teams)
	}

	tokenPath := fmt.Sprintf("%s/tokens/%d", base, created.APIToken.ID)
	call(http.MethodDelete, tokenPath, "", http.StatusOK, nil)
	call(http.MethodDelete, tokenPath, "", http.StatusNotFound, nil)
	call(http.MethodGet, base+"/tokens", "", http.StatusOK, &tokens)
	if len(tokens) != 0 {
		t.Fatalf("service account tokens after revoke = %+v, want none", tokens)
	}

	call(http.MethodDelete, fmt.Sprintf("/api/v1/admin/service-accounts/%d", admin.ID), "", http.StatusNotFound, nil)
	call(http.MethodDelete, base, "", http.StatusOK, nil)
	call(http.MethodDelete, base, "", http.StatusNotFound, nil)
	if ids := listAccounts(); len(ids) != 0 {
		t.Fatalf("service accounts after delete = %v, want none", ids)
	}
}
