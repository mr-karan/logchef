package server

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mr-karan/logchef/internal/alerts"
	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/notify"
	"github.com/mr-karan/logchef/internal/oauth"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

func keyedPost(t *testing.T, s *Server, cookie *http.Cookie, path, key, body string) auditResp {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", key)
	withSession(cookie)(req)
	resp, err := doTest(s.app, req)
	if err != nil {
		t.Errorf("POST %s: %v", path, err)
		return auditResp{}
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Error(err)
	}
	return auditResp{status: resp.StatusCode, body: b, header: resp.Header}
}

func TestIdempotencyWebhook(t *testing.T) {
	forEachBackend(t, func(t *testing.T, _ string, db store.Store, raw *sql.DB) {
		var calls atomic.Int32
		started, resume := make(chan struct{}), make(chan struct{})
		receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
			if calls.Add(1) == 1 {
				close(started)
				select {
				case <-resume:
				case <-request.Context().Done():
				}
			}
			w.WriteHeader(http.StatusNoContent)
		}))
		defer receiver.Close()
		allowed, err := config.ParseWebhookAllowlist([]string{"127.0.0.1"})
		if err != nil {
			t.Fatal(err)
		}
		e := newAuditRouteEnvOn(t, db, func(setup *auditEnvSetup) {
			setup.opts.Config.Alerts.Enabled = true
			sender := notify.NewWebhookSender(notify.WebhookSenderOptions{Logger: setup.opts.Logger, AllowedHosts: allowed})
			setup.opts.AlertsManager = alerts.NewManager(alerts.Options{DB: db, Logger: setup.opts.Logger, Senders: map[models.DestinationType]notify.Sender{models.DestinationTypeWebhook: sender}})
		})
		body := fmt.Sprintf(`{"name":"probe","type":"webhook","scope":"private","secret":%q}`, receiver.URL+"/receiver")
		send := func() auditResp { return keyedPost(t, e.s, e.cookie, destinationsPath+"/test", "test", body) }
		first := make(chan auditResp, 1)
		go func() { first <- send() }()
		select {
		case got := <-first:
			t.Fatalf("request ended before delivery: %d %s", got.status, got.body)
		case <-started:
		}
		duplicate := send()
		close(resume)
		wantStatus(t, <-first, http.StatusOK)
		wantIdempotencyConflict(t, duplicate, "idempotency_in_progress")
		again := send()
		wantStatus(t, again, http.StatusOK)
		if calls.Load() != 1 || again.header.Get("Idempotency-Replayed") != "true" || !bytes.Contains(again.body, []byte(`"ok":true`)) {
			t.Fatalf("calls=%d, replay=%s", calls.Load(), again.body)
		}
		var stored string
		if err := raw.QueryRowContext(t.Context(), "SELECT response_body FROM idempotency_keys").Scan(&stored); err != nil || strings.Contains(stored, receiver.URL) {
			t.Fatalf("stored a webhook URL or lookup failed: %v", err)
		}
		e.only()
	})
}

func TestIdempotencyHTTP(t *testing.T) {
	forEachBackend(t, func(t *testing.T, _ string, db store.Store, raw *sql.DB) {
		e := newAuditRouteEnvOn(t, db)
		const path = "/api/v1/collections"
		const body = `{"name":"Ops","description":"On call"}`
		post := func(body string) auditResp { return keyedPost(t, e.s, e.cookie, path, "a", body) }
		wantStatus(t, post(`{`), http.StatusBadRequest)
		created := post(body)
		wantStatus(t, created, http.StatusCreated)
		got := post(`{ "description":"On call", "name":"Ops" }`)
		wantReplay(t, created, got)
		wantIdempotencyConflict(t, post(`{"name":"Other"}`), "idempotency_conflict")
		e.only()
		other := mkTestUser(t, db, "other@example.com", models.UserRoleMember)
		second := keyedPost(t, e.s, sessionCookie(t, db, other), path, "a", body)
		wantStatus(t, second, http.StatusCreated)
		if bytes.Equal(second.body, created.body) || second.header.Get("Idempotency-Replayed") != "" {
			t.Fatal("replayed another user's collection")
		}
		wantStatus(t, keyedPost(t, e.s, e.cookie, path, strings.Repeat("x", 129), body), http.StatusBadRequest)
		wantStatus(t, keyedPost(t, e.s, e.cookie, path, "é", body), http.StatusBadRequest)
		// No key still runs the handler and does not write a replay record.
		wantStatus(t, e.do(http.MethodPost, path, `{"name":"unkeyed"}`, e.cookie), http.StatusCreated)
		var count int
		if err := raw.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM idempotency_keys").Scan(&count); err != nil || count != 2 {
			t.Fatalf("stored keys = %d, err = %v", count, err)
		}
	})
}

func wantReplay(t *testing.T, first, again auditResp) {
	t.Helper()
	if first.header.Get("Idempotency-Replayed") != "" || again.header.Get("Idempotency-Replayed") != "true" || first.status != again.status || !bytes.Equal(first.body, again.body) {
		t.Fatalf("replay = %d %s, want %d %s", again.status, again.body, first.status, first.body)
	}
}

func wantIdempotencyConflict(t *testing.T, resp auditResp, kind string) {
	t.Helper()
	wantStatus(t, resp, http.StatusConflict)
	var result Response
	if err := json.Unmarshal(resp.body, &result); err != nil || result.ErrorType != kind {
		t.Fatalf("got %s, want %s", resp.body, kind)
	}
}

func TestIdempotencyToken(t *testing.T) {
	forEachBackend(t, func(t *testing.T, _ string, db store.Store, raw *sql.DB) {
		e := newAuditRouteEnvOn(t, db)
		create := func() auditResp {
			return keyedPost(t, e.s, e.cookie, "/api/v1/me/tokens", "once", `{"name":"ci","scopes":["profile:read"]}`)
		}
		if got := create(); got.status != http.StatusCreated {
			t.Fatalf("create token: %d", got.status)
		}
		wantIdempotencyConflict(t, create(), "idempotency_response_unavailable")
		var body string
		if err := raw.QueryRowContext(t.Context(), "SELECT response_body FROM idempotency_keys").Scan(&body); err != nil || body != "" {
			t.Fatalf("stored a token response or lookup failed: %v", err)
		}
		tokens, err := db.ListAPITokensForUser(t.Context(), e.admin.ID)
		if err != nil || len(tokens) != 1 {
			t.Fatalf("tokens = %d, err = %v", len(tokens), err)
		}
	})
}

func TestIdempotencyReportRun(t *testing.T) {
	forEachBackend(t, func(t *testing.T, _ string, db store.Store, _ *sql.DB) {
		e := newAuditRouteEnvOn(t, db, withAlertsAndReports())
		report := mkReport(t, e, mkConfigFixture(t, e))
		run := func(body string) auditResp {
			return keyedPost(t, e.s, e.cookie, reportPath(report, "/run"), "run", body)
		}
		first := run("")
		wantStatus(t, first, http.StatusAccepted)
		wantReplay(t, first, run(""))
		wantIdempotencyConflict(t, run(`{"recipients":"all"}`), "idempotency_conflict")
		wantIdempotencyConflict(t, keyedPost(t, e.s, e.cookie, "/api/v1/reports/999/run", "run", ""), "idempotency_conflict")
		runs, err := db.ListReportRuns(t.Context(), report.ID, 0, 10)
		if err != nil || len(runs) != 1 {
			t.Fatalf("runs = %d, err = %v", len(runs), err)
		}
	})
}

func TestIdempotencyAlert(t *testing.T) {
	forEachBackend(t, func(t *testing.T, _ string, db store.Store, _ *sql.DB) {
		e, faults := newFaultyAuditEnv(t, db, withAlertsAndReports())
		fixture := mkConfigFixture(t, e)
		body := alertBody(fixture.source.ID, "On call")
		create := func() auditResp { return keyedPost(t, e.s, e.cookie, "/api/v1/alerts", "same", body) }
		faults.arm(auditFault{tx: true, action: string(audit.AlertCreate)})
		wantStatus(t, create(), http.StatusServiceUnavailable)
		faults.disarm()
		first := create()
		wantStatus(t, first, http.StatusCreated)
		wantReplay(t, first, create())
		var result struct {
			Data models.Alert `json:"data"`
		}
		if err := json.Unmarshal(first.body, &result); err != nil {
			t.Fatal(err)
		}
		id := result.Data.ID
		if _, err := db.InsertAlertHistory(t.Context(), id, "", nil, models.AlertStatusTriggered, nil, "firing", nil); err != nil {
			t.Fatal(err)
		}
		resolve := func() auditResp {
			return keyedPost(t, e.s, e.cookie, fmt.Sprintf("/api/v1/alerts/%d/resolve", id), "same", `{"message":"fixed"}`)
		}
		closed := resolve()
		wantStatus(t, closed, http.StatusOK)
		wantReplay(t, closed, resolve())
	})
}

func TestIdempotencySensitiveResponses(t *testing.T) {
	body := []byte(`{"status":"success","data":{"id":7,"ok":false,"config":{"urls":["private"]},"connection":{"password":"private"},"token":"private","results":[{"target":"private","error":"private"}]}}`)
	for _, action := range []audit.Action{audit.APITokenCreate, audit.QueryShareCreate, audit.SourceCreate, audit.NotificationDestinationCreate, audit.NotificationDestinationTest} {
		if strings.Contains(replayBody(oauth.ActionID(action), http.StatusCreated, body), "private") {
			t.Errorf("sensitive value persisted for %s", action)
		}
	}
}
