package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/core"
	"github.com/mr-karan/logchef/internal/oauth"
	"github.com/mr-karan/logchef/internal/store/sqlite"
	"github.com/mr-karan/logchef/internal/store/sqlite/sqlitetest"
	"github.com/mr-karan/logchef/pkg/models"
)

func TestSettingsSensitiveValuesByPrincipal(t *testing.T) {
	s := newAuthzTestServer(t)
	admin := mkTestUser(t, s.store, "settings-admin@example.com", models.UserRoleAdmin)
	token := apiToken(t, s, admin, core.ReadOnlyTokenScopes()...)
	cookie := sessionCookie(t, s.store, admin)
	ctx := context.Background()
	const secret = "test-smtp-secret-value"
	for _, setting := range []struct {
		key, value string
		sensitive  bool
	}{
		{"alerts.smtp_password", secret, true},
		{"alerts.smtp_host", "smtp.example.com", false},
		{"custom.secret", secret, true},
		{"custom.empty_secret", "", true},
	} {
		if err := s.store.UpsertSetting(ctx, setting.key, setting.value, "string", "alerts", "", setting.sensitive); err != nil {
			t.Fatal(err)
		}
	}
	for _, method := range []string{"token", "session"} {
		for _, path := range []string{"/api/v1/admin/settings", "/api/v1/admin/settings/category/alerts", "/api/v1/admin/settings/alerts.smtp_password", "/api/v1/admin/settings/custom.secret", "/api/v1/admin/settings/custom.empty_secret", "/api/v1/admin/settings/alerts.smtp_host"} {
			t.Run(method+path, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodGet, path, http.NoBody)
				if method == "token" {
					req.Header.Set("Authorization", "Bearer "+token)
				} else {
					req.AddCookie(cookie)
				}
				resp, err := doTest(s.app, req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				body, err := io.ReadAll(resp.Body)
				if err != nil {
					t.Fatal(err)
				}
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("status = %d, want 200", resp.StatusCode)
				}
				var envelope struct {
					Data json.RawMessage `json:"data"`
				}
				if err := json.Unmarshal(body, &envelope); err != nil {
					t.Fatal(err)
				}
				var settings []SystemSettingResponse
				switch path {
				case "/api/v1/admin/settings":
					var categories []SettingsByCategoryResponse
					if err := json.Unmarshal(envelope.Data, &categories); err != nil {
						t.Fatal(err)
					}
					for _, category := range categories {
						settings = append(settings, category.Settings...)
					}
				case "/api/v1/admin/settings/category/alerts":
					if err := json.Unmarshal(envelope.Data, &settings); err != nil {
						t.Fatal(err)
					}
				default:
					var setting SystemSettingResponse
					if err := json.Unmarshal(envelope.Data, &setting); err != nil {
						t.Fatal(err)
					}
					settings = append(settings, setting)
				}
				if len(settings) == 0 {
					t.Fatal("no settings returned")
				}
				for _, setting := range settings {
					switch setting.Key {
					case "alerts.smtp_password", "custom.secret":
						want := secret
						if method == "token" {
							want = "********"
						}
						if setting.Value != want {
							t.Error("sensitive value did not match principal's reveal permission")
						}
					case "alerts.smtp_host":
						if setting.Value != "smtp.example.com" {
							t.Error("non-sensitive value was masked")
						}
					case "custom.empty_secret":
						if setting.Value != "" {
							t.Error("empty secret did not remain empty")
						}
					}
				}
				if method == "token" && bytes.Contains(body, []byte(secret)) {
					t.Error("API token response contains plaintext secret")
				}
			})
		}
	}
}

func TestSettingsRejectNonPositiveDurations(t *testing.T) {
	e := newCollectionRouteEnv(t)
	admin := mkTestUser(t, e.s.store, "duration-admin@example.com", models.UserRoleAdmin)
	cookie := sessionCookie(t, e.s.store, admin)
	keys := []string{"auth.session_duration", "auth.default_token_expiry", "alerts.default_lookback", "alerts.request_timeout"}
	for _, key := range keys {
		for _, valueType := range []string{"duration", "string"} {
			for _, value := range []string{"-1h", "0s", "1h"} {
				t.Run(key+"/"+valueType+"/"+value, func(t *testing.T) {
					if err := e.s.store.UpsertSetting(context.Background(), key, "2h", "duration", strings.Split(key, ".")[0], "", false); err != nil {
						t.Fatal(err)
					}
					body := fmt.Sprintf(`{"value":%q,"value_type":%q,"category":%q}`, value, valueType, strings.Split(key, ".")[0])
					want := http.StatusBadRequest
					if value == "1h" {
						want = http.StatusOK
					}
					req := httptest.NewRequest(http.MethodPut, "/api/v1/admin/settings/"+key, strings.NewReader(body))
					req.Header.Set("Content-Type", "application/json")
					req.Header.Set("Origin", "http://"+req.Host)
					req.AddCookie(cookie)
					resp, err := doTest(e.s.app, req)
					if err != nil {
						t.Fatal(err)
					}
					resp.Body.Close()
					if resp.StatusCode != want {
						t.Fatalf("status = %d, want %d", resp.StatusCode, want)
					}
					saved, err := e.s.store.GetSetting(context.Background(), key)
					if err != nil {
						t.Fatal(err)
					}
					expected := "2h"
					if want == http.StatusOK {
						expected = "1h"
					}
					if saved != expected {
						t.Errorf("stored value = %q, want %q", saved, expected)
					}
				})
			}
		}
	}
}

func TestManagedGuardsFailClosed(t *testing.T) {
	for _, kind := range []string{"source", "team"} {
		for _, state := range []string{"unmanaged", "managed", "database_error", "missing"} {
			t.Run(kind+"/"+state, func(t *testing.T) {
				db := newServerTestDB(t)
				owner := mkTestUser(t, db, "guard-owner@example.com", models.UserRoleMember)
				team, source := mkTestTeam(t, db, "guard-team", owner)
				s := &Server{store: db, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
				id := int(team.ID)
				guard := s.requireTeamNotManaged
				path := "/:teamID"
				if kind == "source" {
					id = int(source.ID)
					guard = s.requireSourceNotManaged
					path = "/:sourceID"
				}
				if state == "managed" {
					var err error
					if kind == "source" {
						err = db.SetSourceManaged(context.Background(), source.ID, true, "")
					} else {
						err = db.SetTeamManaged(context.Background(), team.ID, true)
					}
					if err != nil {
						t.Fatal(err)
					}
				}
				if state == "database_error" {
					if err := db.Close(); err != nil {
						t.Fatal(err)
					}
				}
				if state == "missing" {
					id = 999999
				}
				mutated := false
				app := fiber.New()
				app.Put(path, guard, func(c fiber.Ctx) error {
					if state == "missing" {
						return c.SendStatus(http.StatusNotFound)
					}
					mutated = true
					return c.SendStatus(http.StatusNoContent)
				})
				resp, err := doTest(app, httptest.NewRequest(http.MethodPut, fmt.Sprintf("/%d", id), http.NoBody))
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				want := http.StatusNoContent
				if state == "missing" {
					want = http.StatusNotFound
				}
				if state == "managed" {
					want = http.StatusForbidden
				}
				if state == "database_error" {
					want = http.StatusInternalServerError
				}
				if resp.StatusCode != want {
					t.Errorf("status = %d, want %d", resp.StatusCode, want)
				}
				if mutated != (state == "unmanaged") {
					t.Errorf("mutation reached = %v in state %s", mutated, state)
				}
			})
		}
	}
}

func TestCredentialErrorsDoNotLeakInHandlerLogs(t *testing.T) {
	for _, kind := range []string{"session", "share"} {
		t.Run(kind, func(t *testing.T) {
			db := newServerTestDB(t)
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			s := &Server{store: db, log: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))}
			app := fiber.New()
			const credential = "12345678-secret-credential-suffix"
			path := "/protected"
			if kind == "session" {
				app.Get(path, s.authenticateWithSession)
			} else {
				app.Get("/:token", func(c fiber.Ctx) error { c.Locals("user", &models.User{ID: 1}); return c.Next() }, s.handleGetQueryShare)
				path = "/" + credential
			}
			req := httptest.NewRequest(http.MethodGet, path, http.NoBody)
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: credential})
			resp, err := doTest(app, req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusInternalServerError {
				t.Fatalf("status = %d, want 500", resp.StatusCode)
			}
			if logs.Len() == 0 {
				t.Fatal("error path did not log")
			}
			if strings.Contains(logs.String(), credential) {
				t.Error("handler log contains full credential")
			}
			if !strings.Contains(logs.String(), "12345678") {
				t.Error("handler log lacks credential prefix")
			}
		})
	}
}

func TestSettingsPreserveSensitivityOnUpdate(t *testing.T) {
	e := newCollectionRouteEnv(t)
	admin := mkTestUser(t, e.s.store, "sensitive-admin@example.com", models.UserRoleAdmin)
	token := e.token(admin, models.TokenScopeSettingsRead)
	cookie := sessionCookie(t, e.s.store, admin)
	for _, key := range []string{"ai.api_key", "alerts.smtp_password", "custom.secret"} {
		t.Run(key, func(t *testing.T) {
			if key == "custom.secret" {
				if err := e.s.store.UpsertSetting(context.Background(), key, "old-secret", "string", "ai", "", true); err != nil {
					t.Fatal(err)
				}
			}
			for _, sensitivity := range []string{"", `,"is_sensitive":false`} {
				req := httptest.NewRequest(http.MethodPut, "/api/v1/admin/settings/"+key, strings.NewReader(`{"value":"new-secret-value","value_type":"string","category":"ai"`+sensitivity+`}`))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Origin", "http://"+req.Host)
				req.AddCookie(cookie)
				resp, err := doTest(e.s.app, req)
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("session update status = %d, want 200", resp.StatusCode)
				}
				body := e.expect(token, http.MethodGet, "/api/v1/admin/settings/"+key, "", http.StatusOK)
				if strings.Contains(string(body), "new-secret-value") || !strings.Contains(string(body), "********") {
					t.Error("token can read updated secret")
				}
				settings, err := e.s.store.ListSettings(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				for _, setting := range settings {
					if setting.Key == key && !setting.IsSensitive {
						t.Error("updated setting lost sensitivity")
					}
				}
			}
		})
	}
}

func TestTestEmailRequiresBrowserSession(t *testing.T) {
	e := newCollectionRouteEnv(t)
	e.cfg.Alerts.Enabled = true
	admin := mkTestUser(t, e.s.store, "email-admin@example.com", models.UserRoleAdmin)
	token := e.token(admin, models.TokenScopeAll)
	tokReq := httptest.NewRequest(http.MethodPost, "/api/v1/admin/settings/test-email", strings.NewReader(`{}`))
	tokReq.Header.Set("Content-Type", "application/json")
	tokReq.Header.Set("Authorization", "Bearer "+token)
	tokResp, err := doTest(e.s.app, tokReq)
	if err != nil {
		t.Fatal(err)
	}
	tokBody, err := io.ReadAll(tokResp.Body)
	tokResp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if tokResp.StatusCode != http.StatusUnauthorized || !bytes.Contains(tokBody, []byte(models.SessionRequiredErrorType)) {
		t.Fatalf("token response = %d %s, want 401 session_required", tokResp.StatusCode, tokBody)
	}
	cookie := sessionCookie(t, e.s.store, admin)

	// Missing or mismatched Origin must be rejected even with a valid session.
	for _, origin := range []string{"", "https://evil.example"} {
		badReq := httptest.NewRequest(http.MethodPost, "/api/v1/admin/settings/test-email", strings.NewReader(`{}`))
		badReq.Header.Set("Content-Type", "application/json")
		if origin != "" {
			badReq.Header.Set("Origin", origin)
		}
		badReq.AddCookie(cookie)
		badResp, err := doTest(e.s.app, badReq)
		if err != nil {
			t.Fatal(err)
		}
		badResp.Body.Close()
		if badResp.StatusCode != http.StatusForbidden {
			t.Fatalf("origin %q status = %d, want 403", origin, badResp.StatusCode)
		}
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/settings/test-email", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://"+req.Host)
	req.AddCookie(cookie)
	resp, err := doTest(e.s.app, req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("session status = %d, want unconfigured SMTP 400", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(body, []byte("SMTP is not configured")) {
		t.Fatal("browser session did not reach SMTP configuration check")
	}
}

func TestMissingManagedResourcesReturnNotFound(t *testing.T) {
	s := newAuthzTestServer(t)
	e := &collectionRouteEnv{t: t, s: s, cfg: s.config}
	admin := mkTestUser(t, e.s.store, "missing-admin@example.com", models.UserRoleAdmin)
	token := e.token(admin, models.TokenScopeTeamsWrite, models.TokenScopeSourcesWrite)
	for _, path := range []string{"/api/v1/admin/teams/999999", "/api/v1/admin/sources/999999"} {
		e.expect(token, http.MethodDelete, path, "", http.StatusNotFound)
		if strings.Contains(path, "/sources/") {
			e.expect(token, http.MethodPut, path, `{}`, http.StatusNotFound)
		}
	}
}

func TestLegacySettingsRemainSensitive(t *testing.T) {
	ctx := context.Background()
	path := sqlitetest.Path(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	db, err := sqlite.New(ctx, sqlite.Options{Logger: logger, Config: config.SQLiteConfig{Path: path}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	for _, key := range []string{"ai.api_key", "alerts.smtp_password"} {
		if _, err := raw.ExecContext(ctx, `INSERT INTO system_settings (key, value, value_type, category, is_sensitive) VALUES (?, 'legacy-secret-value', 'string', ?, 0) ON CONFLICT(key) DO UPDATE SET value = excluded.value, is_sensitive = 0`, key, strings.Split(key, ".")[0]); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.Config{Auth: config.AuthConfig{APITokenSecret: authzTestTokenSecret}}
	s := New(ServerOptions{Config: cfg, SQLite: db, Audit: testAuditRecorder(t, db), Logger: logger, FS: http.Dir(t.TempDir())})
	t.Cleanup(func() { _ = s.Shutdown(ctx) })
	e := &collectionRouteEnv{t: t, s: s, cfg: cfg}
	admin := mkTestUser(t, db, "legacy-admin@example.com", models.UserRoleAdmin)
	token := e.token(admin, models.TokenScopeSettingsRead)
	for _, path := range []string{"/api/v1/admin/settings", "/api/v1/admin/settings/category/ai", "/api/v1/admin/settings/category/alerts", "/api/v1/admin/settings/ai.api_key", "/api/v1/admin/settings/alerts.smtp_password"} {
		body := e.expect(token, http.MethodGet, path, "", http.StatusOK)
		if strings.Contains(string(body), "legacy-secret-value") || !strings.Contains(string(body), "********") {
			t.Errorf("legacy secret exposed at %s", path)
		}
	}
}

func TestSettingsSecretDestinationsRequireSession(t *testing.T) {
	s := newAuthzTestServer(t)
	admin := mkTestUser(t, s.store, "destination-admin@example.com", models.UserRoleAdmin)
	token := apiToken(t, s, admin, models.TokenScopeAll)
	cookie := sessionCookie(t, s.store, admin)
	for _, setting := range []struct{ key, value, valueType string }{
		{"alerts.smtp_host", "smtp.example.com", "string"},
		{"alerts.smtp_port", "465", "number"},
		{"alerts.smtp_security", "tls", "string"},
		{"alerts.tls_insecure_skip_verify", "true", "boolean"},
		{"ai.base_url", "https://ai.example.com", "string"},
		{"server.frontend_url", "https://frontend.example.com", "string"},
		{"reports.external_recipients", "true", "boolean"},
		{"reports.allowed_email_domains", "example.com", "string"},
		{"ai.api_key", "fixture-key", "string"},
		{"custom.secret", "fixture-key", "string"},
		{"alerts.history_limit", "50", "number"},
	} {
		t.Run(setting.key, func(t *testing.T) {
			ctx := context.Background()
			category, _, _ := strings.Cut(setting.key, ".")
			if category == "custom" {
				category = "ai"
			}
			if err := s.store.UpsertSetting(ctx, setting.key, "original", setting.valueType, category, "", setting.key == "custom.secret"); err != nil {
				t.Fatal(err)
			}
			body := fmt.Sprintf(`{"value":%q,"value_type":%q,"category":%q}`, setting.value, setting.valueType, category)
			for _, principal := range []string{"token", "session"} {
				for _, method := range []string{http.MethodPut, http.MethodDelete} {
					reqBody := body
					if method == http.MethodDelete {
						reqBody = ""
					}
					req := httptest.NewRequest(method, "/api/v1/admin/settings/"+setting.key, strings.NewReader(reqBody))
					if reqBody != "" {
						req.Header.Set("Content-Type", "application/json")
					}
					if principal == "token" {
						req.Header.Set("Authorization", "Bearer "+token)
					} else {
						req.Header.Set("Origin", "http://"+req.Host)
						req.AddCookie(cookie)
					}
					resp, err := doTest(s.app, req)
					if err != nil {
						t.Fatal(err)
					}
					respBody, _ := io.ReadAll(resp.Body)
					resp.Body.Close()
					want := http.StatusUnauthorized
					if principal == "session" {
						want = http.StatusOK
					}
					if resp.StatusCode != want {
						t.Errorf("%s %s status = %d (%s), want %d", principal, method, resp.StatusCode, respBody, want)
					}
					if principal == "token" && !bytes.Contains(respBody, []byte(models.SessionRequiredErrorType)) {
						t.Errorf("%s %s body = %s, want session_required", principal, method, respBody)
					}
					saved, err := s.store.GetSetting(ctx, setting.key)
					if principal == "token" && (err != nil || saved != "original") {
						t.Error("token modified session-only setting")
					}
					if principal == "session" && method == http.MethodDelete && err == nil {
						t.Error("session delete was not persisted")
					}
					if principal == "session" && method == http.MethodPut && (err != nil || saved != setting.value) {
						t.Error("session update was not persisted")
					}
				}
			}
		})
	}
}

// A run history can quote query text in its panel errors, so only the
// report owner and global admins read it (RFC 0008).
func TestReportRunErrorsStayWithOwnerAndAdmins(t *testing.T) {
	e := newReportRouteEnv(t, true)
	id := e.create("Daily 5xx")
	ctx := context.Background()
	run, err := e.db.CreateReportRun(ctx, models.ReportRunClaim{ReportID: models.ReportID(id), Trigger: models.ReportTriggerManual, ScheduledFor: time.Now().UTC(), ActorID: &e.owner.ID, HandlerBudget: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	const quoted = "Unknown column secret_column in SELECT secret_column FROM logs"
	if _, err := e.db.FinishReportRun(ctx, run.ID, models.ReportRunResult{
		Status: models.ReportRunFailed, Reason: models.ReportReasonAllPanelsFailed,
		Panels: []models.ReportPanelOutcome{{PanelID: "query", Status: models.ReportPanelFailed, Error: quoted}},
	}); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/api/v1/reports/%d/runs", id)
	for _, c := range []struct {
		user   *models.User
		status int
		quoted bool
	}{{e.owner, http.StatusOK, true}, {e.admin, http.StatusOK, true}, {e.other, http.StatusNotFound, false}} {
		got := e.do(c.user, "", http.MethodGet, path, "")
		if got.status != c.status || strings.Contains(got.body, quoted) != c.quoted {
			t.Errorf("%s: status %d, quoted %v; want %d, %v", c.user.Email, got.status, strings.Contains(got.body, quoted), c.status, c.quoted)
		}
	}
}

// TestTierCRoutesRejectWildcardAPIToken verifies RFC 0012 S5: a '*' API token
// receives 401 session_required with a UI page hint on all 14 converted Tier C
// routes and on POST /admin/settings/test-email, while a legacy token carrying
// retired write scopes still works for its remaining read scopes.
func TestTierCRoutesRejectWildcardAPIToken(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := sqlitetest.Path(t)
	db := openServerTestDB(t, dbPath)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := &config.Config{
		Auth:   config.AuthConfig{APITokenSecret: authzTestTokenSecret, Local: config.LocalAuthConfig{Enabled: true}},
		Alerts: config.AlertsConfig{Enabled: true},
	}
	s := New(ServerOptions{Config: cfg, SQLite: db, Audit: testAuditRecorder(t, db), Logger: logger, FS: http.Dir(t.TempDir())})
	t.Cleanup(func() { _ = s.Shutdown(ctx) })

	admin := mkTestUser(t, db, "s5-admin@example.com", models.UserRoleAdmin)
	targetUser := mkTestUser(t, db, "s5-member@example.com", models.UserRoleMember)
	team, _ := mkTestTeam(t, db, "s5-team", admin)
	svc, err := core.CreateServiceAccount(ctx, db, logger, "S5 Bot")
	if err != nil {
		t.Fatalf("CreateServiceAccount: %v", err)
	}
	if err := db.AddTeamMember(ctx, team.ID, svc.ID, models.TeamRoleMember); err != nil {
		t.Fatalf("AddTeamMember(svc): %v", err)
	}
	ownToken, err := core.CreateAPIToken(ctx, db, logger, &cfg.Auth, admin.ID, "own-wildcard", nil, []models.TokenScope{models.TokenScopeAll})
	if err != nil {
		t.Fatalf("CreateAPIToken(own): %v", err)
	}
	svcToken, err := core.CreateAPIToken(ctx, db, logger, &cfg.Auth, svc.ID, "svc-read", nil, []models.TokenScope{models.TokenScopeLogsRead})
	if err != nil {
		t.Fatalf("CreateAPIToken(svc): %v", err)
	}
	if err := db.UpsertSetting(ctx, "alerts.history_limit", "100", "number", "alerts", "", false); err != nil {
		t.Fatalf("UpsertSetting: %v", err)
	}

	routes := []struct {
		name     string
		method   string
		path     string
		body     string
		wantPage string
	}{
		{"own token create", http.MethodPost, "/api/v1/me/tokens", `{"name":"minted","scopes":["*"]}`, uiPageProfile},
		{"own token revoke", http.MethodDelete, fmt.Sprintf("/api/v1/me/tokens/%d", ownToken.APIToken.ID), "", uiPageProfile},
		{"service account token create", http.MethodPost, fmt.Sprintf("/api/v1/admin/service-accounts/%d/tokens", svc.ID), `{"name":"minted","scopes":["logs:read"]}`, uiPageServiceTokens},
		{"service account token revoke", http.MethodDelete, fmt.Sprintf("/api/v1/admin/service-accounts/%d/tokens/%d", svc.ID, svcToken.APIToken.ID), "", uiPageServiceTokens},
		{"service account create", http.MethodPost, "/api/v1/admin/service-accounts", `{"name":"New Bot"}`, uiPageServiceTokens},
		{"service account delete", http.MethodDelete, fmt.Sprintf("/api/v1/admin/service-accounts/%d", svc.ID), "", uiPageServiceTokens},
		{"service account add team", http.MethodPost, fmt.Sprintf("/api/v1/admin/service-accounts/%d/teams", svc.ID), fmt.Sprintf(`{"team_id":%d,"role":"member"}`, team.ID), uiPageServiceTokens},
		{"service account remove team", http.MethodDelete, fmt.Sprintf("/api/v1/admin/service-accounts/%d/teams/%d", svc.ID, team.ID), "", uiPageServiceTokens},
		{"user create", http.MethodPost, "/api/v1/admin/users", `{"email":"new-s5@example.com","full_name":"New S5"}`, uiPageUsers},
		{"user update", http.MethodPut, fmt.Sprintf("/api/v1/admin/users/%d", targetUser.ID), `{"full_name":"Hijacked"}`, uiPageUsers},
		{"user delete", http.MethodDelete, fmt.Sprintf("/api/v1/admin/users/%d", targetUser.ID), "", uiPageUsers},
		{"user set password", http.MethodPost, fmt.Sprintf("/api/v1/admin/users/%d/password", targetUser.ID), `{"password":"new-password-123"}`, uiPageUsers},
		{"setting update", http.MethodPut, "/api/v1/admin/settings/alerts.history_limit", `{"value":"999","value_type":"number","category":"alerts"}`, uiPageSettings},
		{"setting delete", http.MethodDelete, "/api/v1/admin/settings/alerts.history_limit", "", uiPageSettings},
		{"test email", http.MethodPost, "/api/v1/admin/settings/test-email", `{}`, uiPageSettings},
	}

	for _, tc := range routes {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			if tc.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			req.Header.Set("Authorization", "Bearer "+ownToken.Token)
			resp, err := doTest(s.app, req)
			if err != nil {
				t.Fatalf("%s %s: %v", tc.method, tc.path, err)
			}
			defer resp.Body.Close()
			var parsed Response
			if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if resp.StatusCode != http.StatusUnauthorized {
				t.Errorf("%s %s status = %d (%+v), want 401", tc.method, tc.path, resp.StatusCode, parsed)
			}
			if parsed.ErrorType != string(models.SessionRequiredErrorType) {
				t.Errorf("%s %s error_type = %q, want %q", tc.method, tc.path, parsed.ErrorType, models.SessionRequiredErrorType)
			}
			if !strings.Contains(parsed.Message, tc.wantPage) {
				t.Errorf("%s %s message = %q, want UI hint containing %q", tc.method, tc.path, parsed.Message, tc.wantPage)
			}
		})
	}

	// Verify none of the refused calls mutated state.
	if saved, err := db.GetSetting(ctx, "alerts.history_limit"); err != nil || saved != "100" {
		t.Errorf("setting changed after refused token calls: %q, %v", saved, err)
	}
	if _, err := db.GetUser(ctx, targetUser.ID); err != nil {
		t.Errorf("target user disappeared after refused token calls: %v", err)
	}
	if _, err := db.GetUser(ctx, svc.ID); err != nil {
		t.Errorf("service account disappeared after refused token calls: %v", err)
	}

	// A pre-existing token persisted with retired write scopes + read scopes keeps
	// working for reads and gets 401 session_required on the Tier C mutations.
	legacy, err := core.CreateAPIToken(ctx, db, logger, &cfg.Auth, admin.ID, "legacy-seed", nil, []models.TokenScope{
		models.TokenScopeTokensRead, models.TokenScopeUsersRead, models.TokenScopeSettingsRead,
	})
	if err != nil {
		t.Fatalf("CreateAPIToken(legacy seed): %v", err)
	}
	legacyScopes, err := json.Marshal([]models.TokenScope{
		models.TokenScopeTokensRead, models.TokenScopeTokensWrite,
		models.TokenScopeUsersRead, models.TokenScopeUsersWrite,
		models.TokenScopeSettingsRead, models.TokenScopeSettingsWrite,
	})
	if err != nil {
		t.Fatal(err)
	}
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() { _ = rawDB.Close() })
	if _, err := rawDB.ExecContext(ctx, `UPDATE api_tokens SET scopes = ? WHERE id = ?`, string(legacyScopes), legacy.APIToken.ID); err != nil {
		t.Fatalf("seed legacy retired scopes: %v", err)
	}
	for _, readPath := range []string{"/api/v1/me/tokens", "/api/v1/admin/users", "/api/v1/admin/settings"} {
		resp := doAuthzRequest(t, s, http.MethodGet, readPath, "", withBearer(legacy.Token))
		if resp.status != http.StatusOK {
			t.Errorf("legacy token GET %s = %d (%q), want 200", readPath, resp.status, resp.message)
		}
	}
	for _, writePath := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/v1/me/tokens", `{"name":"x","scopes":["logs:read"]}`},
		{http.MethodPost, "/api/v1/admin/users", `{"email":"x@example.com","full_name":"X"}`},
		{http.MethodPut, "/api/v1/admin/settings/alerts.history_limit", `{"value":"50","value_type":"number","category":"alerts"}`},
	} {
		resp := doAuthzRequest(t, s, writePath.method, writePath.path, writePath.body, withBearer(legacy.Token))
		if resp.status != http.StatusUnauthorized || resp.errorType != string(models.SessionRequiredErrorType) {
			t.Errorf("legacy token %s %s = %d/%q, want 401/session_required", writePath.method, writePath.path, resp.status, resp.errorType)
		}
	}
}

// TestTeamMemberMutationsRejectServiceAccountViaAPIToken verifies RFC 0012 S5
// on POST/PUT/DELETE /api/v1/teams/:teamID/members: API-token callers cannot
// add, re-role, or remove a service account, while sessions still can and API
// tokens can still manage human team members.
func TestTeamMemberMutationsRejectServiceAccountViaAPIToken(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newAuthzTestServer(t)
	admin := mkTestUser(t, s.store, "tm-sa-admin@example.com", models.UserRoleAdmin)
	human := mkTestUser(t, s.store, "tm-sa-human@example.com", models.UserRoleMember)
	team, _ := mkTestTeam(t, s.store, "tm-sa-team", admin)
	svc, err := core.CreateServiceAccount(ctx, s.store, s.log, "Team Guard Bot")
	if err != nil {
		t.Fatalf("CreateServiceAccount: %v", err)
	}
	wildcardToken := apiToken(t, s, admin, models.TokenScopeAll)
	teamsWriteToken := apiToken(t, s, admin, models.TokenScopeTeamsWrite)
	adminSession := withSession(sessionCookie(t, s.store, admin))
	base := fmt.Sprintf("/api/v1/teams/%d/members", team.ID)

	// POST with service account via API token is refused and does not add it.
	for _, tok := range []string{wildcardToken, teamsWriteToken} {
		resp := doAuthzRequest(t, s, http.MethodPost, base, fmt.Sprintf(`{"user_id":%d,"role":"member"}`, svc.ID), withBearer(tok))
		if resp.status != http.StatusForbidden || resp.errorType != string(models.SessionRequiredErrorType) || !strings.Contains(resp.message, uiPageServiceTokens) {
			t.Fatalf("POST service account via token = %d/%q (%q), want 403/session_required naming %s", resp.status, resp.errorType, resp.message, uiPageServiceTokens)
		}
	}
	if member, err := s.store.GetTeamMember(ctx, team.ID, svc.ID); err != nil || member != nil {
		t.Fatalf("refused POST added service account: %+v, %v", member, err)
	}

	// Same POST via browser session succeeds.
	if resp := doAuthzRequest(t, s, http.MethodPost, base, fmt.Sprintf(`{"user_id":%d,"role":"member"}`, svc.ID), adminSession); resp.status != http.StatusOK {
		t.Fatalf("POST service account via session = %d (%q), want 200", resp.status, resp.message)
	}

	// PUT and DELETE targeting the service account via API token are refused.
	svcPath := fmt.Sprintf("%s/%d", base, svc.ID)
	putTok := doAuthzRequest(t, s, http.MethodPut, svcPath, `{"role":"editor"}`, withBearer(wildcardToken))
	if putTok.status != http.StatusForbidden || putTok.errorType != string(models.SessionRequiredErrorType) {
		t.Fatalf("PUT service account via token = %d/%q, want 403/session_required", putTok.status, putTok.errorType)
	}
	delTok := doAuthzRequest(t, s, http.MethodDelete, svcPath, "", withBearer(wildcardToken))
	if delTok.status != http.StatusForbidden || delTok.errorType != string(models.SessionRequiredErrorType) {
		t.Fatalf("DELETE service account via token = %d/%q, want 403/session_required", delTok.status, delTok.errorType)
	}
	if member, err := s.store.GetTeamMember(ctx, team.ID, svc.ID); err != nil || member == nil || member.Role != models.TeamRoleMember {
		t.Fatalf("service account membership changed by refused token calls: %+v, %v", member, err)
	}

	// PUT and DELETE targeting the service account via session succeed.
	if resp := doAuthzRequest(t, s, http.MethodPut, svcPath, `{"role":"editor"}`, adminSession); resp.status != http.StatusOK {
		t.Fatalf("PUT service account via session = %d (%q), want 200", resp.status, resp.message)
	}
	if resp := doAuthzRequest(t, s, http.MethodDelete, svcPath, "", adminSession); resp.status != http.StatusOK {
		t.Fatalf("DELETE service account via session = %d (%q), want 200", resp.status, resp.message)
	}

	// API token mutations targeting a human user keep working.
	if resp := doAuthzRequest(t, s, http.MethodPost, base, fmt.Sprintf(`{"user_id":%d,"role":"member"}`, human.ID), withBearer(teamsWriteToken)); resp.status != http.StatusOK {
		t.Fatalf("POST human via token = %d (%q), want 200", resp.status, resp.message)
	}
	humanPath := fmt.Sprintf("%s/%d", base, human.ID)
	if resp := doAuthzRequest(t, s, http.MethodPut, humanPath, `{"role":"editor"}`, withBearer(teamsWriteToken)); resp.status != http.StatusOK {
		t.Fatalf("PUT human via token = %d (%q), want 200", resp.status, resp.message)
	}
	if resp := doAuthzRequest(t, s, http.MethodDelete, humanPath, "", withBearer(teamsWriteToken)); resp.status != http.StatusOK {
		t.Fatalf("DELETE human via token = %d (%q), want 200", resp.status, resp.message)
	}
}

// TestRequireBrowserOrigin verifies unified Origin and Content-Type checks
// across all three configurations: OAuth on, OAuth off with public_url /
// browser_url set, and OAuth off with neither set (Host comparison).
func TestRequireBrowserOrigin(t *testing.T) {
	t.Parallel()
	newApp := func(s *Server, trustProxy bool) *fiber.App {
		app := fiber.New(fiber.Config{
			TrustProxy:       trustProxy,
			TrustProxyConfig: fiber.TrustProxyConfig{Proxies: []string{"0.0.0.0/0"}},
		})
		app.Post("/mutate", s.requireBrowserOrigin, func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusOK) })
		app.Put("/mutate", s.requireBrowserOrigin, func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusOK) })
		app.Delete("/mutate", s.requireBrowserOrigin, func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusOK) })
		return app
	}
	send := func(t *testing.T, app *fiber.App, method, target, origin, contentType, body string, extra map[string]string) int {
		t.Helper()
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		for k, v := range extra {
			req.Header.Set(k, v)
		}
		resp, err := doTest(app, req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, target, err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}

	t.Run("oauth on uses browser_url or public_url", func(t *testing.T) {
		db := newServerTestDB(t)
		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		cfg := testOAuthConfig()
		cfg.Server.BrowserURL = "https://ui.example.com"
		oauthSrv, err := oauth.New(cfg, db, testAuditRecorder(t, db), logger)
		if err != nil {
			t.Fatalf("oauth.New: %v", err)
		}
		app := newApp(&Server{config: cfg, oauth: oauthSrv}, false)

		if got := send(t, app, http.MethodPost, "https://api.example.com/mutate", "https://ui.example.com", "application/json", `{}`, nil); got != http.StatusOK {
			t.Errorf("matching browser_url origin = %d, want 200", got)
		}
		if got := send(t, app, http.MethodPost, "https://api.example.com/mutate", cfg.Server.PublicURL, "application/json", `{}`, nil); got != http.StatusForbidden {
			t.Errorf("public_url when browser_url set = %d, want 403", got)
		}
		if got := send(t, app, http.MethodPost, "https://api.example.com/mutate", "https://evil.example", "application/json", `{}`, nil); got != http.StatusForbidden {
			t.Errorf("mismatched origin = %d, want 403", got)
		}
		if got := send(t, app, http.MethodPost, "https://api.example.com/mutate", "", "application/json", `{}`, nil); got != http.StatusForbidden {
			t.Errorf("missing origin = %d, want 403", got)
		}
	})

	t.Run("oauth off with public_url and browser_url", func(t *testing.T) {
		// OAuth is nil: must not panic and must enforce configured URL origin.
		cfgPublic := &config.Config{Server: config.ServerConfig{PublicURL: "https://logs.example.com"}}
		appPublic := newApp(&Server{config: cfgPublic, oauth: nil}, false)

		if got := send(t, appPublic, http.MethodPost, "http://internal:8125/mutate", "https://logs.example.com", "application/json", `{}`, nil); got != http.StatusOK {
			t.Errorf("matching public_url = %d, want 200", got)
		}
		if got := send(t, appPublic, http.MethodPost, "http://internal:8125/mutate", "http://internal:8125", "application/json", `{}`, nil); got != http.StatusForbidden {
			t.Errorf("host instead of configured public_url = %d, want 403", got)
		}
		if got := send(t, appPublic, http.MethodPost, "http://internal:8125/mutate", "https://evil.example", "application/json", `{}`, nil); got != http.StatusForbidden {
			t.Errorf("mismatched origin = %d, want 403", got)
		}
		if got := send(t, appPublic, http.MethodPost, "http://internal:8125/mutate", "", "application/json", `{}`, nil); got != http.StatusForbidden {
			t.Errorf("missing origin = %d, want 403", got)
		}

		// browser_url overrides public_url and canonicalizes uppercase / default port / path.
		cfgBrowser := &config.Config{Server: config.ServerConfig{
			PublicURL:  "https://api.example.com",
			BrowserURL: "HTTPS://UI.example.com:443/logchef",
		}}
		appBrowser := newApp(&Server{config: cfgBrowser, oauth: nil}, false)
		if got := send(t, appBrowser, http.MethodPost, "http://internal:8125/mutate", "https://ui.example.com", "application/json", `{}`, nil); got != http.StatusOK {
			t.Errorf("canonicalized browser_url = %d, want 200", got)
		}
		if got := send(t, appBrowser, http.MethodPost, "http://internal:8125/mutate", "https://api.example.com", "application/json", `{}`, nil); got != http.StatusForbidden {
			t.Errorf("public_url when browser_url set = %d, want 403", got)
		}

		// Malformed configured URL fails closed.
		cfgBad := &config.Config{Server: config.ServerConfig{PublicURL: "not-a-valid-url"}}
		appBad := newApp(&Server{config: cfgBad, oauth: nil}, false)
		if got := send(t, appBad, http.MethodPost, "http://internal:8125/mutate", "http://internal:8125", "application/json", `{}`, nil); got != http.StatusForbidden {
			t.Errorf("malformed public_url = %d, want 403 fail closed", got)
		}
	})

	t.Run("oauth off with neither url compares against request host", func(t *testing.T) {
		app := newApp(&Server{config: &config.Config{}, oauth: nil}, false)
		for _, tc := range []struct {
			name        string
			method      string
			target      string
			origin      string
			contentType string
			body        string
			want        int
		}{
			{"matching localhost port", http.MethodPost, "http://localhost:8125/mutate", "http://localhost:8125", "application/json", `{}`, http.StatusOK},
			{"matching https behind proxy", http.MethodPost, "http://logs.example.com/mutate", "https://logs.example.com", "application/json", `{}`, http.StatusOK},
			{"matching https default port in Host", http.MethodPost, "http://logs.example.com:443/mutate", "https://logs.example.com", "application/json", `{}`, http.StatusOK},
			{"matching ipv6 host", http.MethodPost, "http://[::1]:8125/mutate", "http://[::1]:8125", "application/json", `{}`, http.StatusOK},
			{"mismatched host", http.MethodPost, "http://localhost:8125/mutate", "http://evil.example", "application/json", `{}`, http.StatusForbidden},
			{"mismatched port", http.MethodPost, "http://localhost:8125/mutate", "http://localhost:5173", "application/json", `{}`, http.StatusForbidden},
			{"missing origin", http.MethodPost, "http://localhost:8125/mutate", "", "application/json", `{}`, http.StatusForbidden},
			{"null origin", http.MethodPost, "http://localhost:8125/mutate", "null", "application/json", `{}`, http.StatusForbidden},
			{"origin with path rejected", http.MethodPost, "http://localhost:8125/mutate", "http://localhost:8125/evil", "application/json", `{}`, http.StatusForbidden},
			{"non-json post rejected", http.MethodPost, "http://localhost:8125/mutate", "http://localhost:8125", "text/plain", `{}`, http.StatusUnsupportedMediaType},
			{"non-json put rejected", http.MethodPut, "http://localhost:8125/mutate", "http://localhost:8125", "application/x-www-form-urlencoded", `a=1`, http.StatusUnsupportedMediaType},
			{"empty delete without content-type allowed", http.MethodDelete, "http://localhost:8125/mutate", "http://localhost:8125", "", "", http.StatusOK},
			{"non-empty delete without json rejected", http.MethodDelete, "http://localhost:8125/mutate", "http://localhost:8125", "text/plain", `x`, http.StatusUnsupportedMediaType},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if got := send(t, app, tc.method, tc.target, tc.origin, tc.contentType, tc.body, nil); got != tc.want {
					t.Errorf("status = %d, want %d", got, tc.want)
				}
			})
		}

		// Over HTTPS (via trusted proxy), an http:// Origin downgrade is rejected.
		proxyApp := newApp(&Server{config: &config.Config{}, oauth: nil}, true)
		if got := send(t, proxyApp, http.MethodPost, "http://logs.example.com/mutate", "http://logs.example.com", "application/json", `{}`, map[string]string{"X-Forwarded-Proto": "https"}); got != http.StatusForbidden {
			t.Errorf("http origin over https request = %d, want 403", got)
		}
		if got := send(t, proxyApp, http.MethodPost, "http://logs.example.com/mutate", "https://logs.example.com", "application/json", `{}`, map[string]string{"X-Forwarded-Proto": "https"}); got != http.StatusOK {
			t.Errorf("https origin over https request = %d, want 200", got)
		}
	})
}
