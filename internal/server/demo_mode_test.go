package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/gofiber/fiber/v3"

	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/pkg/models"
)

func TestEnforceDemoReadOnly(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		method string
		path   string
		want   int
	}{
		{name: "read remains available", method: http.MethodGet, path: "/api/v1/dashboards", want: http.StatusNoContent},
		{name: "local login remains available", method: http.MethodPost, path: "/api/v1/auth/local/login", want: http.StatusNoContent},
		{name: "logout remains available", method: http.MethodPost, path: "/api/v1/auth/logout", want: http.StatusNoContent},
		{name: "log query remains available", method: http.MethodPost, path: "/api/v1/teams/1/sources/5/logs/query", want: http.StatusNoContent},
		{name: "query cancellation remains available", method: http.MethodPost, path: "/api/v1/teams/1/sources/5/logs/query/abc/cancel", want: http.StatusNoContent},
		{name: "logchefql translation remains available", method: http.MethodPost, path: "/api/v1/teams/1/sources/5/logchefql/translate", want: http.StatusNoContent},
		{name: "dashboard create is blocked", method: http.MethodPost, path: "/api/v1/dashboards", want: http.StatusForbidden},
		{name: "preference update is blocked", method: http.MethodPut, path: "/api/v1/me/preferences", want: http.StatusForbidden},
		{name: "source validation is blocked", method: http.MethodPost, path: "/api/v1/admin/sources/validate", want: http.StatusForbidden},
		{name: "OAuth consent decision remains available", method: http.MethodPost, path: "/api/v1/oauth/requests/abc/decision", want: http.StatusNoContent},
		{name: "connected app revocation remains available", method: http.MethodDelete, path: "/api/v1/me/connected-apps/7", want: http.StatusNoContent},
		{name: "OAuth decision with another method is blocked", method: http.MethodPut, path: "/api/v1/oauth/requests/abc/decision", want: http.StatusForbidden},
		{name: "OAuth decision with a longer path is blocked", method: http.MethodPost, path: "/api/v1/oauth/requests/abc/decision/x", want: http.StatusForbidden},
		{name: "connected app POST is blocked", method: http.MethodPost, path: "/api/v1/me/connected-apps/7", want: http.StatusForbidden},
		{name: "connected apps collection DELETE is blocked", method: http.MethodDelete, path: "/api/v1/me/connected-apps", want: http.StatusForbidden},
		{name: "connected app subpath DELETE is blocked", method: http.MethodDelete, path: "/api/v1/me/connected-apps/7/x", want: http.StatusForbidden},
		{name: "exports stay blocked", method: http.MethodPost, path: "/api/v1/teams/1/sources/5/logs/export", want: http.StatusForbidden},
		{name: "windowed search remains available", method: http.MethodPost, path: "/api/v1/teams/1/sources/5/logs/windowed", want: http.StatusNoContent},
		{name: "alert test query remains available", method: http.MethodPost, path: "/api/v1/alerts/test", want: http.StatusNoContent},
		{name: "alert backtest remains available", method: http.MethodPost, path: "/api/v1/alerts/backtest", want: http.StatusNoContent},
		{name: "Ask Chef turn remains available", method: http.MethodPost, path: "/api/v1/ask-chef/turns", want: http.StatusNoContent},
		{name: "alert create is blocked", method: http.MethodPost, path: "/api/v1/alerts", want: http.StatusForbidden},
		{name: "alert resolve is blocked", method: http.MethodPost, path: "/api/v1/alerts/7/resolve", want: http.StatusForbidden},
		{name: "alert backtest with a longer path is blocked", method: http.MethodPost, path: "/api/v1/alerts/backtest/x", want: http.StatusForbidden},
		{name: "report preview stays blocked", method: http.MethodPost, path: "/api/v1/reports/3/preview", want: http.StatusForbidden},
		{name: "report run stays blocked", method: http.MethodPost, path: "/api/v1/reports/3/run", want: http.StatusForbidden},
		{name: "destination test stays blocked", method: http.MethodPost, path: "/api/v1/notification-destinations/test", want: http.StatusForbidden},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := &Server{config: &config.Config{Demo: config.DemoConfig{ReadOnly: true}}}
			app := fiber.New()
			app.Use(s.enforceDemoReadOnly)
			app.Add([]string{tt.method}, "/*", func(c fiber.Ctx) error { return c.SendStatus(http.StatusNoContent) })

			resp, err := doTest(app, httptest.NewRequest(tt.method, tt.path, http.NoBody))
			if err != nil {
				t.Fatalf("app.Test: %v", err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != tt.want {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tt.want)
			}
			if tt.want == http.StatusForbidden {
				var body Response
				if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
					t.Fatalf("decode response: %v", err)
				}
				if body.ErrorType != "DEMO_INSTANCE" || body.Message != publicDemoReadOnlyMessage {
					t.Fatalf("unexpected response: %+v", body)
				}
			}
		})
	}
}

func TestEnforceDemoReadOnlyDisabled(t *testing.T) {
	t.Parallel()

	s := &Server{config: &config.Config{}}
	app := fiber.New()
	app.Use(s.enforceDemoReadOnly)
	app.Post("/api/v1/dashboards", func(c fiber.Ctx) error { return c.SendStatus(http.StatusNoContent) })

	resp, err := doTest(app, httptest.NewRequest(http.MethodPost, "/api/v1/dashboards", http.NoBody))
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusNoContent)
	}
}

func TestEnforceDemoReadOnlyAllowsTrustedProvisioning(t *testing.T) {
	t.Parallel()

	s := &Server{config: &config.Config{Demo: config.DemoConfig{
		ReadOnly:          true,
		ProvisioningToken: "private-bootstrap-token",
	}}}
	app := fiber.New()
	app.Use(s.enforceDemoReadOnly)
	app.Post("/api/v1/dashboards", func(c fiber.Ctx) error { return c.SendStatus(http.StatusNoContent) })

	req := httptest.NewRequest(http.MethodPost, "/api/v1/dashboards", http.NoBody)
	req.Header.Set(demoProvisioningTokenHeader, "private-bootstrap-token")
	resp, err := doTest(app, req)
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusNoContent)
	}
}

func TestEnforceDemoReadOnlyRejectsWrongProvisioningToken(t *testing.T) {
	t.Parallel()

	s := &Server{config: &config.Config{Demo: config.DemoConfig{
		ReadOnly:          true,
		ProvisioningToken: "private-bootstrap-token",
	}}}
	app := fiber.New()
	app.Use(s.enforceDemoReadOnly)
	app.Post("/api/v1/dashboards", func(c fiber.Ctx) error { return c.SendStatus(http.StatusNoContent) })

	req := httptest.NewRequest(http.MethodPost, "/api/v1/dashboards", http.NoBody)
	req.Header.Set(demoProvisioningTokenHeader, "wrong-token")
	resp, err := doTest(app, req)
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusForbidden)
	}
}

func TestDemoReadOnlyDoesNotExposeSharedQueryHistory(t *testing.T) {
	t.Parallel()

	s := &Server{config: &config.Config{Demo: config.DemoConfig{ReadOnly: true}}}
	app := fiber.New()
	app.Get("/api/v1/me/query-history", func(c fiber.Ctx) error {
		c.Locals("user", &models.User{ID: 1})
		return s.handleListQueryHistory(c)
	})

	resp, err := doTest(app, httptest.NewRequest(http.MethodGet, "/api/v1/me/query-history", http.NoBody))
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	var envelope struct {
		Data []models.QueryHistory `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(envelope.Data) != 0 {
		t.Fatalf("history = %+v, want empty", envelope.Data)
	}
}

// A read-only demo with OAuth enabled lets a session approve consent and
// revoke the resulting connected app; other mutations stay blocked.
func TestDemoReadOnlyAllowsOAuthConsent(t *testing.T) {
	t.Parallel()
	cfg := testOAuthConfig()
	cfg.Demo.ReadOnly = true
	e := newOAuthEnvWithConfig(t, cfg, models.UserRoleMember)

	p := newPKCE()
	e.tokens(cliAuthorizeParams(p), p) // approves consent through the decision route
	apps := e.connectedApps(e.session)
	if len(apps) != 1 {
		t.Fatalf("connected apps = %+v, want one", apps)
	}
	path := "/api/v1/me/connected-apps/" + strconv.Itoa(int(apps[0].ID))
	if resp := e.consentRequest(http.MethodDelete, path, e.session, "", map[string]string{"Origin": testIssuer}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("revoke status %d, want 204", resp.StatusCode)
	}
	if apps := e.connectedApps(e.session); len(apps) != 0 {
		t.Fatalf("connected apps after revoke = %+v, want none", apps)
	}

	resp := e.consentRequest(http.MethodPost, "/api/v1/saved-queries", e.session, `{"name":"q"}`, sameOriginJSON)
	var body Response
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.StatusCode != http.StatusForbidden || body.ErrorType != "DEMO_INSTANCE" {
		t.Fatalf("saved query create: status %d, %+v; want 403 DEMO_INSTANCE", resp.StatusCode, body)
	}
}
