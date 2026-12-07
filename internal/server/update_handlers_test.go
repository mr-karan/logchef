package server

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/core"
	"github.com/mr-karan/logchef/internal/updatecheck"
	"github.com/mr-karan/logchef/pkg/models"
)

const updateStatusPath = "/api/v1/admin/update-status"

// releaseFeed serves {"version": v} and counts requests.
func releaseFeed(t *testing.T, v string) (string, *atomic.Int64) {
	t.Helper()
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, `{"version":"`+v+`"}`)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/v1/latest.json", &hits
}

// checkedOnce returns a checker that has made exactly one check against url;
// its next wait blocks until ctx ends.
func checkedOnce(t *testing.T, ctx context.Context, current, url string) *updatecheck.Checker {
	t.Helper()
	var waits atomic.Int64
	checker, err := updatecheck.New(updatecheck.Options{
		Version: current,
		URL:     url,
		Wait: func(ctx context.Context, _ time.Duration) bool {
			if waits.Add(1) == 1 {
				return true
			}
			<-ctx.Done()
			return false
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		checker.Run(ctx)
	}()
	t.Cleanup(func() { cancel(); <-done })
	deadline := time.Now().Add(5 * time.Second)
	for waits.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatal("checker did not finish its first check")
		}
		time.Sleep(5 * time.Millisecond)
	}
	return checker
}

type updateStatusBody struct {
	Data struct {
		Enabled          bool       `json:"enabled"`
		CurrentVersion   string     `json:"current_version"`
		AvailableVersion *string    `json:"available_version"`
		ReleaseNotesURL  *string    `json:"release_notes_url"`
		CheckedAt        *time.Time `json:"checked_at"`
	} `json:"data"`
}

type updateStatusResult struct {
	StatusCode int
	Header     http.Header
}

func getUpdateStatus(t *testing.T, s *Server, auth func(*http.Request)) (updateStatusResult, updateStatusBody) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, updateStatusPath, http.NoBody)
	auth(req)
	resp, err := s.app.Test(req, fiber.TestConfig{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body updateStatusBody
	raw, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(raw, &body)
	return updateStatusResult{StatusCode: resp.StatusCode, Header: resp.Header}, body
}

func TestUpdateStatusAccess(t *testing.T) {
	s := newAuthzTestServer(t)
	url, hits := releaseFeed(t, "v2.9.1")
	s.updates = checkedOnce(t, t.Context(), "v2.9.0", url)
	s.version = "v2.9.0"

	ctx := context.Background()
	admin := mkTestUser(t, s.store, "update-admin@example.com", models.UserRoleAdmin)
	member := mkTestUser(t, s.store, "update-member@example.com", models.UserRoleMember)
	teamAdmin := mkTestUser(t, s.store, "update-team-admin@example.com", models.UserRoleMember)
	team, _ := mkTestTeam(t, s.store, "update-team", member)
	if err := s.store.AddTeamMember(ctx, team.ID, teamAdmin.ID, models.TeamRoleAdmin); err != nil {
		t.Fatal(err)
	}
	isTeamAdmin, err := core.IsAnyTeamAdmin(ctx, s.store, teamAdmin.ID)
	if err != nil || !isTeamAdmin {
		t.Fatalf("team admin fixture: %v %v", isTeamAdmin, err)
	}

	for _, tc := range []struct {
		name string
		auth func(*http.Request)
		want int
	}{
		{"anonymous", func(*http.Request) {}, http.StatusUnauthorized},
		{"member session", withSession(sessionCookie(t, s.store, member)), http.StatusForbidden},
		{"team admin session", withSession(sessionCookie(t, s.store, teamAdmin)), http.StatusForbidden},
		{"member token", withBearer(apiToken(t, s, member, models.TokenScopeAll)), http.StatusForbidden},
		// Session-only, like the other browser-only admin route (test-email).
		{"global admin token", withBearer(apiToken(t, s, admin, models.TokenScopeAll)), http.StatusUnauthorized},
		{"global admin session", withSession(sessionCookie(t, s.store, admin)), http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := getUpdateStatus(t, s, tc.auth)
			if resp.StatusCode != tc.want {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.want)
			}
			if tc.want != http.StatusOK {
				return
			}
			if got := resp.Header.Get(fiber.HeaderCacheControl); got != "private, no-store" {
				t.Errorf("Cache-Control = %q, want private, no-store", got)
			}
			d := body.Data
			if !d.Enabled || d.CurrentVersion != "v2.9.0" || d.AvailableVersion == nil || *d.AvailableVersion != "v2.9.1" ||
				d.ReleaseNotesURL == nil || *d.ReleaseNotesURL != "https://github.com/mr-karan/logchef/releases/tag/v2.9.1" || d.CheckedAt == nil {
				t.Errorf("body = %+v", d)
			}
		})
	}

	cookie := sessionCookie(t, s.store, admin)
	for range 20 {
		getUpdateStatus(t, s, withSession(cookie))
	}
	if got := hits.Load(); got != 1 {
		t.Errorf("feed requests after 25 status reads = %d, want only the 1 scheduled check", got)
	}
}

func TestUpdateStatusWithoutNotice(t *testing.T) {
	for _, tc := range []struct {
		name, feed string
		enabled    bool
	}{
		{"disabled", "", false},
		{"current", "v2.9.0", true},
		{"older", "v2.8.3", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newAuthzTestServer(t)
			s.version = "v2.9.0"
			if tc.feed != "" {
				url, _ := releaseFeed(t, tc.feed)
				s.updates = checkedOnce(t, t.Context(), "v2.9.0", url)
			}
			admin := mkTestUser(t, s.store, "update-admin@example.com", models.UserRoleAdmin)
			resp, body := getUpdateStatus(t, s, withSession(sessionCookie(t, s.store, admin)))
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d", resp.StatusCode)
			}
			d := body.Data
			if d.Enabled != tc.enabled || d.CurrentVersion != "v2.9.0" || d.AvailableVersion != nil || d.ReleaseNotesURL != nil {
				t.Errorf("body = %+v", d)
			}
			if (d.CheckedAt != nil) != tc.enabled {
				t.Errorf("checked_at = %v", d.CheckedAt)
			}
		})
	}
}

func TestNewUpdateCheckerSkips(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	for _, tc := range []struct {
		enabled bool
		version string
		want    bool
	}{
		{true, "v2.9.0", true},
		{false, "v2.9.0", false},
		{true, "unknown", false},
		{true, "v2.9.0-rc.1", false},
		{true, "v2.8.3-12-gabc1234", false},
		{true, "v2.9.0-SNAPSHOT-abc1234", false},
	} {
		cfg := &config.Config{}
		cfg.Server.CheckUpdates = tc.enabled
		if got := newUpdateChecker(cfg, tc.version, log) != nil; got != tc.want {
			t.Errorf("check_updates=%v version=%q: checker = %v, want %v", tc.enabled, tc.version, got, tc.want)
		}
	}
}

// TestUpdateCheckerStartsAfterBindAndStopsOnShutdown runs the real Start and
// Shutdown: the worker starts only once the listener is bound, and Shutdown
// cancels its pending wait.
func TestUpdateCheckerStartsAfterBindAndStopsOnShutdown(t *testing.T) {
	s := newAuthzTestServer(t)
	s.config.Server.Host = "127.0.0.1"
	s.config.Server.Port = freePort(t)
	waiting := make(chan time.Duration, 1)
	stopped := make(chan struct{})
	checker, err := updatecheck.New(updatecheck.Options{
		Version: "v2.9.0",
		URL:     "http://127.0.0.1:1/unused",
		Wait: func(ctx context.Context, d time.Duration) bool {
			waiting <- d
			<-ctx.Done()
			close(stopped)
			return false
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	s.updates = checker

	started := make(chan error, 1)
	go func() { started <- s.Start() }()
	select {
	case d := <-waiting:
		if d < 10*time.Minute || d > 20*time.Minute {
			t.Errorf("startup delay = %v, want 10–20m", d)
		}
	case err := <-started:
		t.Fatalf("Start returned before the checker started: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("checker did not start after the listener bound")
	}
	conn, err := net.Dial("tcp", s.listener.Addr().String())
	if err != nil {
		t.Fatalf("listener not bound when the checker started: %v", err)
	}
	_ = conn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	select {
	case <-stopped:
	default:
		t.Fatal("Shutdown returned before the checker stopped")
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}
