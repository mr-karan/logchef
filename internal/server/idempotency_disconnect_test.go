package server

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/mr-karan/logchef/internal/alerts"
	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/notify"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

// Cancel the Fiber request immediately after commit or a direct send's seal.
type disconnectStore struct {
	store.Store
	failRead bool
}

type disconnectKey struct{}

func disconnect(ctx context.Context) {
	if cancel, ok := ctx.Value(disconnectKey{}).(context.CancelFunc); ok {
		cancel()
	}
}

func (db *disconnectStore) WithTx(ctx context.Context, write func(store.StoreOps) error) error {
	err := db.Store.WithTx(ctx, write)
	if err == nil {
		disconnect(ctx)
	}
	return err
}

func (db *disconnectStore) SealIdempotencyKey(ctx context.Context, id string, expires time.Time) (bool, error) {
	ok, err := db.Store.SealIdempotencyKey(ctx, id, expires)
	if ok {
		disconnect(ctx)
	}
	return ok, err
}

func (db *disconnectStore) ListTeamsForUser(ctx context.Context, id models.UserID) ([]*models.UserTeamDetails, error) {
	if db.failRead {
		return nil, errors.New("team lookup failed")
	}
	return db.Store.ListTeamsForUser(ctx, id)
}

func keyedDisconnectPost(t *testing.T, e *auditRouteEnv, user *models.User, path, body string, handler fiber.Handler) auditResp {
	t.Helper()
	app := fiber.New()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx = context.WithValue(ctx, disconnectKey{}, cancel)
	app.Post(path, func(c fiber.Ctx) error {
		c.SetContext(ctx)
		c.Locals("user", user)
		c.Locals("auth_method", "session")
		return c.Next()
	}, e.s.idempotency, handler)
	return keyedPost(t, &Server{app: app}, e.cookie, path, t.Name(), body)
}

func TestIdempotencyDisconnect(t *testing.T) {
	forEachBackend(t, func(t *testing.T, _ string, db store.Store, raw *sql.DB) {
		wrapped := &disconnectStore{Store: db}
		e := newAuditRouteEnvOn(t, db, withAlertsAndReports(), withAuditStore(func(store.Store) store.Store { return wrapped }))
		f := mkConfigFixture(t, e)
		q := reportQuery(t, e, f)
		for _, tc := range []struct {
			path, body string
			user       *models.User
			handler    fiber.Handler
		}{
			{"/api/v1/dashboards", `{"name":"dash","panels":` + emptyDashboard + "}", f.member, e.s.handleCreateDashboard},
			{"/api/v1/reports", reportBody("report", q), e.admin, e.s.handleCreateReport},
		} {
			t.Run(tc.path, func(t *testing.T) {
				post := func() auditResp { return keyedDisconnectPost(t, e, tc.user, tc.path, tc.body, tc.handler) }
				first := post()
				again := post()
				wantReplay(t, first, again)
				wantStatus(t, first, http.StatusCreated)
			})
		}
		t.Run("unknown", func(t *testing.T) {
			wrapped.failRead = true
			post := func() auditResp {
				return keyedDisconnectPost(t, e, f.member, "/api/v1/dashboards", `{"name":"other","panels":`+emptyDashboard+"}", e.s.handleCreateDashboard)
			}
			first := post()
			if _, err := raw.ExecContext(t.Context(), "UPDATE idempotency_keys SET reserved_at = 0"); err != nil {
				t.Fatal(err)
			}
			again := post()
			wantIdempotencyConflict(t, again, "idempotency_outcome_unknown")
			wantIdempotencyConflict(t, first, "idempotency_outcome_unknown")
		})
	})
}

func TestIdempotencySealedSend(t *testing.T) {
	var calls atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls.Add(1); w.WriteHeader(http.StatusNoContent) }))
	defer receiver.Close()
	allowed, err := config.ParseWebhookAllowlist([]string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	e := newAuditRouteEnv(t, withAlertsAndReports())
	db := &disconnectStore{Store: e.db}
	sender := notify.NewWebhookSender(notify.WebhookSenderOptions{Logger: e.s.log, AllowedHosts: allowed})
	s := &Server{store: db, log: e.s.log, alertsManager: alerts.NewManager(alerts.Options{DB: e.db, Logger: e.s.log, Senders: map[models.DestinationType]notify.Sender{models.DestinationTypeWebhook: sender}})}
	body := fmt.Sprintf(`{"name":"probe","type":"webhook","scope":"private","secret":%q}`, receiver.URL+"/test")
	for range 2 {
		wantStatus(t, keyedDisconnectPost(t, e, e.admin, destinationsPath+"/test", body, s.handleTestDestination), http.StatusOK)
	}
	if calls.Load() != 1 {
		t.Errorf("webhook deliveries = %d, want 1", calls.Load())
	}

	// Reject the SMTP greeting so we can also verify replay of a known provider failure.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var connections atomic.Int32
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			if connections.Add(1) == 1 {
				_, _ = fmt.Fprint(conn, "554 rejected\r\n")
				_ = conn.Close()
				continue
			}
			// Read DATA and drop the connection without acknowledging it.
			smtp := textproto.NewConn(conn)
			for _, reply := range []int{220, 250, 250, 250} {
				_ = smtp.PrintfLine("%d OK", reply)
				_, _ = smtp.ReadLine()
			}
			_ = smtp.PrintfLine("354 send message")
			_, _ = smtp.ReadDotBytes()
			_ = smtp.Close()
		}
	}()
	host, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{"host": host, "port": port, "from": "sender@example.org", "security": "none"} {
		if err := e.db.UpsertSetting(t.Context(), "alerts.smtp_"+key, value, "string", "alerts", "", false); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		wantStatus(t, keyedDisconnectPost(t, e, e.admin, "/api/v1/admin/settings/test-email", "{}", s.handleTestEmail), http.StatusBadGateway)
	}
	if connections.Load() != 1 {
		t.Errorf("SMTP connections = %d, want 1", connections.Load())
	}
	t.Run("missing SMTP reply", func(t *testing.T) {
		got := keyedDisconnectPost(t, e, e.admin, "/api/v1/admin/settings/test-email", "{}", s.handleTestEmail)
		wantIdempotencyConflict(t, got, "idempotency_outcome_unknown")
	})
}

// unrecordedStore loses the final write that stores a request's outcome.
type unrecordedStore struct{ store.Store }

func (unrecordedStore) CompleteIdempotencyKey(context.Context, string, int, string, time.Time) (bool, error) {
	return false, models.ErrDatabaseBusy
}

func (unrecordedStore) ReleaseIdempotencyKey(context.Context, string) (bool, error) {
	return false, models.ErrDatabaseBusy
}

// A committed write must reach the caller even when its outcome cannot be
// stored: the response can hold a token that is shown only once.
func TestIdempotencyOutcomeNotRecorded(t *testing.T) {
	forEachBackend(t, func(t *testing.T, _ string, db store.Store, raw *sql.DB) {
		e := newAuditRouteEnvOn(t, db, withAuditStore(func(s store.Store) store.Store { return unrecordedStore{s} }))
		create := func(key, body string) auditResp {
			return keyedPost(t, e.s, e.cookie, "/api/v1/me/tokens", key, body)
		}
		const body = `{"name":"ci","scopes":["profile:read"]}`
		first := create("once", body)
		wantStatus(t, first, http.StatusCreated)
		if !bytes.Contains(first.body, []byte(`"token"`)) {
			t.Error("the response lost the new token")
		}
		wantIdempotencyConflict(t, create("once", body), "idempotency_in_progress")
		if _, err := raw.ExecContext(t.Context(), "UPDATE idempotency_keys SET reserved_at = 0"); err != nil {
			t.Fatal(err)
		}
		wantIdempotencyConflict(t, create("once", body), "idempotency_outcome_unknown")
		if tokens, err := db.ListAPITokensForUser(t.Context(), e.admin.ID); err != nil || len(tokens) != 1 {
			t.Fatalf("tokens = %d, err = %v", len(tokens), err)
		}
		// Nothing was sealed, so the caller sees why the request was refused.
		wantStatus(t, create("invalid", `{`), http.StatusBadRequest)
	})
}
