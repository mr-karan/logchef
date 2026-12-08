package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/gofiber/fiber/v3"

	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/auth"
	"github.com/mr-karan/logchef/internal/core"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

// errInjectedAudit is the audit insert failure that faultyAuditStore injects.
var errInjectedAudit = errors.New("injected audit insert failure")

// auditFault picks the audit inserts that a faultyAuditStore fails.
type auditFault struct {
	// tx and root pick inserts inside a transaction and on the root store.
	tx, root bool
	// action limits the fault to one action; empty matches every action.
	action string
	// n fails only the first n matching inserts; zero fails all of them.
	n int
	// err is the error returned; nil returns errInjectedAudit.
	err error
}

// faultyAuditStore is a real store whose audit inserts fail once armed.
// Business writes and the inserts it lets through reach the database. It
// counts attempts inside transactions and on the root store separately.
type faultyAuditStore struct {
	store.Store
	mu       sync.Mutex
	fault    *auditFault
	failures int

	txAttempts, rootAttempts atomic.Int64
}

func (s *faultyAuditStore) arm(f auditFault) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fault, s.failures = &f, 0
}

func (s *faultyAuditStore) disarm() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fault = nil
}

// failed is how many inserts the current fault failed.
func (s *faultyAuditStore) failed() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failures
}

func (s *faultyAuditStore) inject(inTx bool, e *models.AuditEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.fault
	switch {
	case f == nil, inTx && !f.tx, !inTx && !f.root, f.action != "" && f.action != e.Action, f.n > 0 && s.failures >= f.n:
		return nil
	}
	s.failures++
	if f.err != nil {
		return f.err
	}
	return errInjectedAudit
}

func (s *faultyAuditStore) InsertAuditEvent(ctx context.Context, e *models.AuditEvent) error {
	s.rootAttempts.Add(1)
	if err := s.inject(false, e); err != nil {
		return err
	}
	return s.Store.InsertAuditEvent(ctx, e)
}

func (s *faultyAuditStore) WithTx(ctx context.Context, fn func(store.StoreOps) error) error {
	return s.Store.WithTx(ctx, func(tx store.StoreOps) error { return fn(faultyAuditOps{StoreOps: tx, s: s}) })
}

type faultyAuditOps struct {
	store.StoreOps
	s *faultyAuditStore
}

func (o faultyAuditOps) InsertAuditEvent(ctx context.Context, e *models.AuditEvent) error {
	o.s.txAttempts.Add(1)
	if err := o.s.inject(true, e); err != nil {
		return err
	}
	return o.StoreOps.InsertAuditEvent(ctx, e)
}

// forEachBackend runs fn on SQLite and on Postgres. Postgres skips without
// LOGCHEF_TEST_POSTGRES_DSN.
func forEachBackend(t *testing.T, fn func(t *testing.T, backend string, db store.Store, raw *sql.DB)) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()
			db, raw := backgroundTestStore(t, backend)
			fn(t, backend, db, raw)
		})
	}
}

// newFaultyAuditEnv starts a server on db whose audit inserts fail when
// armed, with the recorder's log lines in the env's log buffer.
func newFaultyAuditEnv(t *testing.T, db store.Store, options ...auditEnvOption) (*auditRouteEnv, *faultyAuditStore) {
	t.Helper()
	faults := &faultyAuditStore{Store: db}
	options = append([]auditEnvOption{withAuditStore(func(store.Store) store.Store { return faults }), withAuditLogLines()}, options...)
	return newAuditRouteEnvOn(t, db, options...), faults
}

// txAuditRequest is one request of a txAuditCase.
type txAuditRequest struct {
	method, path, body string
	cookie             *http.Cookie
}

// txAuditCase is a mandatory route whose change must roll back with its
// audit event.
type txAuditCase struct {
	name string
	// route is the route's "METHOD path" key in mandatoryAuditRoutes.
	route string
	// action is the success event's action.
	action string
	// status is the success status.
	status int
	// setup creates the fixtures and returns the request.
	setup func(t *testing.T, e *auditRouteEnv) txAuditRequest
	// state describes everything the request changes. A rolled-back request
	// leaves it as it was, a committed one changes it.
	state func(t *testing.T, e *auditRouteEnv) string
	// options change the server, such as its configuration.
	options []auditEnvOption
}

// runTxAuditCases checks each case on both stores: with the transaction's
// audit insert failing, the route answers 503 and changes nothing, and the
// event log holds one failure event and no success line; once the insert
// works, the same request succeeds and stores one success event.
func runTxAuditCases(t *testing.T, cases []txAuditCase) {
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			forEachBackend(t, func(t *testing.T, _ string, db store.Store, _ *sql.DB) {
				e, faults := newFaultyAuditEnv(t, db, tc.options...)
				req := tc.setup(t, e)
				before := tc.state(t, e)
				e.reset()
				e.logs.Reset()

				faults.arm(auditFault{tx: true, action: tc.action})
				resp := e.do(req.method, req.path, req.body, req.cookie)
				if resp.status != http.StatusServiceUnavailable || !strings.Contains(string(resp.body), "Audit log unavailable") {
					t.Fatalf("with the audit insert failing: status %d %s, want 503 audit unavailable", resp.status, resp.body)
				}
				if ra := resp.header.Get(fiber.HeaderRetryAfter); ra != "" {
					t.Errorf("audit 503 has Retry-After %q", ra)
				}
				if faults.failed() == 0 {
					t.Fatalf("no %s insert ran inside a transaction", tc.action)
				}
				if got := tc.state(t, e); got != before {
					t.Errorf("state after the rolled-back request:\n%s\nwant unchanged:\n%s", got, before)
				}
				events := e.events()
				if len(events) != 1 || events[0].Outcome != models.AuditOutcomeFailure || events[0].Status != http.StatusServiceUnavailable {
					t.Errorf("events after the rolled-back request = %+v, want one failure with status 503", events)
				}
				if lines := e.logs.String(); strings.Contains(lines, `"outcome":"success"`) {
					t.Errorf("a rolled-back request wrote a success audit line: %s", lines)
				}

				faults.disarm()
				e.reset()
				resp = e.do(req.method, req.path, req.body, req.cookie)
				if resp.status != tc.status {
					t.Fatalf("retry: status %d %s, want %d", resp.status, resp.body, tc.status)
				}
				if got := tc.state(t, e); got == before {
					t.Errorf("retry changed nothing: %s", got)
				}
				ev := e.only()
				if got := ev.HTTPMethod + " " + ev.Route; got != tc.route {
					t.Errorf("retry event route %q, want %q", got, tc.route)
				}
				if ev.Action != tc.action || ev.Outcome != models.AuditOutcomeSuccess || ev.Status != tc.status || ev.ActorID == nil || *ev.ActorID != e.admin.ID {
					t.Errorf("retry event %s %s status %d actor %v, want %s success %d by %d", ev.Action, ev.Outcome, ev.Status, ev.ActorID, tc.action, tc.status, e.admin.ID)
				}
			})
		})
	}
}

// lookbackSetting is the stored alerts.default_lookback, or none.
func lookbackSetting(t *testing.T, e *auditRouteEnv) string {
	t.Helper()
	got, err := e.db.GetSetting(context.Background(), "alerts.default_lookback")
	if errors.Is(err, models.ErrNotFound) {
		return "<none>"
	}
	if err != nil {
		t.Fatal(err)
	}
	return got
}

const advisorFinding = "0123456789abcdef"

// mkAdvisorSource creates a ClickHouse source with a stored report of one
// finding.
func mkAdvisorSource(t *testing.T, e *auditRouteEnv) *models.Source {
	t.Helper()
	_, src := mkTestTeam(t, e.db, "advisor", e.admin)
	if err := e.db.UpsertSchemaAdvisorReport(context.Background(), &models.StoredSchemaAdvisorReport{
		SourceID: src.ID, WindowDays: 30,
		Report: models.SchemaAdvisorReport{Status: models.AdvisorStatusOK, Inputs: []models.AdvisorInput{}, Findings: []models.SchemaFinding{{ID: advisorFinding, Rule: "skip_index_bloom", Evidence: []models.AdvisorEvidence{}, DDL: []string{}}}},
	}); err != nil {
		t.Fatal(err)
	}
	return src
}

// advisorState is the source's dismissal and refresh schedule.
func advisorState(t *testing.T, e *auditRouteEnv) string {
	t.Helper()
	ctx := context.Background()
	sources, err := e.db.ListSources(ctx)
	if err != nil || len(sources) != 1 {
		t.Fatalf("sources %d, %v", len(sources), err)
	}
	id := sources[0].ID
	dismissal := "<none>"
	if d, err := e.db.GetSchemaAdvisorDismissal(ctx, id, advisorFinding); err == nil {
		dismissal = d.Reason
	} else if !errors.Is(err, models.ErrNotFound) {
		t.Fatal(err)
	}
	_, err = e.db.GetJob(ctx, string(core.SchemaAdviceRefreshKind), fmt.Sprint(id))
	if err != nil && !errors.Is(err, models.ErrNotFound) {
		t.Fatal(err)
	}
	return fmt.Sprintf("dismissal=%s scheduled=%v", dismissal, err == nil)
}

func adminPath(format string, args ...any) string {
	return "/api/v1/admin" + fmt.Sprintf(format, args...)
}

// credentialAndPilotCases covers the password, user create and token create
// routes, settings and the schema advisor.
var credentialAndPilotCases = []txAuditCase{
	{
		name: "setting update", route: "PUT /api/v1/admin/settings/:key",
		action: string(audit.SettingUpdate), status: http.StatusOK,
		state: lookbackSetting,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			return txAuditRequest{http.MethodPut, adminPath("/settings/alerts.default_lookback"), `{"value":"45s","value_type":"duration","category":"alerts"}`, e.cookie}
		},
	},
	{
		name: "setting delete", route: "DELETE /api/v1/admin/settings/:key",
		action: string(audit.SettingDelete), status: http.StatusOK,
		state: lookbackSetting,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			if err := e.db.UpsertSetting(context.Background(), "alerts.default_lookback", "30s", "duration", "alerts", "", false); err != nil {
				t.Fatal(err)
			}
			return txAuditRequest{http.MethodDelete, adminPath("/settings/alerts.default_lookback"), "", e.cookie}
		},
	},
	{
		name: "advisor schedule", route: "PUT /api/v1/admin/sources/:sourceID/advisor/schedule",
		action: string(audit.SchemaAdvisorScheduleUpdate), status: http.StatusOK,
		state: advisorState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			src := mkAdvisorSource(t, e)
			return txAuditRequest{http.MethodPut, adminPath("/sources/%d/advisor/schedule", src.ID), `{"enabled":true}`, e.cookie}
		},
	},
	{
		name: "advisor dismiss", route: "PUT /api/v1/admin/sources/:sourceID/advisor/findings/:findingID/dismissal",
		action: string(audit.SchemaAdvisorDismissalCreate), status: http.StatusOK,
		state: advisorState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			src := mkAdvisorSource(t, e)
			return txAuditRequest{http.MethodPut, adminPath("/sources/%d/advisor/findings/%s/dismissal", src.ID, advisorFinding), `{"reason":"known"}`, e.cookie}
		},
	},
	{
		name: "advisor restore", route: "DELETE /api/v1/admin/sources/:sourceID/advisor/findings/:findingID/dismissal",
		action: string(audit.SchemaAdvisorDismissalDelete), status: http.StatusNoContent,
		state: advisorState,
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			src := mkAdvisorSource(t, e)
			if err := e.db.UpsertSchemaAdvisorDismissal(context.Background(), &models.SchemaAdvisorDismissal{SourceID: src.ID, FindingID: advisorFinding, Reason: "known", DismissedBy: &e.admin.ID}); err != nil {
				t.Fatal(err)
			}
			return txAuditRequest{http.MethodDelete, adminPath("/sources/%d/advisor/findings/%s/dismissal", src.ID, advisorFinding), "", e.cookie}
		},
	},
	{
		name: "user create", route: "POST /api/v1/admin/users",
		action: string(audit.UserCreate), status: http.StatusCreated,
		state: userState("new@example.com"),
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			return txAuditRequest{http.MethodPost, adminPath("/users"), `{"email":"new@example.com","full_name":"New User"}`, e.cookie}
		},
	},
	{
		name: "user create with password", route: "POST /api/v1/admin/users",
		action: string(audit.UserCreate), status: http.StatusCreated,
		state: userState("new@example.com"),
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			return txAuditRequest{http.MethodPost, adminPath("/users"), `{"email":"new@example.com","full_name":"New User","password":"created-pass-1"}`, e.cookie}
		},
	},
	{
		name: "password set", route: "POST /api/v1/admin/users/:userID/password",
		action: string(audit.UserPasswordSet), status: http.StatusOK,
		state: userState("member@example.com"),
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			member := mkLocalUser(t, e, "member@example.com", models.UserRoleMember, "current-password-1")
			return txAuditRequest{http.MethodPost, adminPath("/users/%d/password", member.ID), `{"password":"admin-reset-pass-1"}`, e.cookie}
		},
	},
	{
		name: "password change", route: "PUT /api/v1/me/password",
		action: string(audit.UserPasswordChange), status: http.StatusOK,
		state: userState("admin@example.com"),
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			setLocalPassword(t, e, e.admin, "current-password-1")
			return txAuditRequest{http.MethodPut, "/api/v1/me/password", `{"current_password":"current-password-1","new_password":"self-change-pass-1"}`, e.cookie}
		},
	},
	{
		name: "token create", route: "POST /api/v1/me/tokens",
		action: string(audit.APITokenCreate), status: http.StatusCreated,
		state: func(t *testing.T, e *auditRouteEnv) string { return tokenState(t, e, e.admin.ID) },
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			return txAuditRequest{http.MethodPost, "/api/v1/me/tokens", `{"name":"ci","scopes":["profile:read"]}`, e.cookie}
		},
	},
	{
		name: "service account token create", route: "POST /api/v1/admin/service-accounts/:userID/tokens",
		action: string(audit.APITokenCreate), status: http.StatusCreated,
		state: func(t *testing.T, e *auditRouteEnv) string {
			sa, err := e.db.GetUserByEmail(context.Background(), "svc@example.com")
			if err != nil {
				t.Fatal(err)
			}
			return tokenState(t, e, sa.ID)
		},
		setup: func(t *testing.T, e *auditRouteEnv) txAuditRequest {
			sa := &models.User{Email: "svc@example.com", FullName: "Service", Role: models.UserRoleMember, Status: models.UserStatusActive, AccountType: models.UserAccountTypeService}
			if err := e.db.CreateUser(context.Background(), sa); err != nil {
				t.Fatal(err)
			}
			return txAuditRequest{http.MethodPost, adminPath("/service-accounts/%d/tokens", sa.ID), `{"name":"svc"}`, e.cookie}
		},
	},
}

// TestCredentialAndPilotRoutesRollBackWithTheirAuditEvent: an audit insert
// that fails rolls the change back.
func TestCredentialAndPilotRoutesRollBackWithTheirAuditEvent(t *testing.T) {
	t.Parallel()
	runTxAuditCases(t, credentialAndPilotCases)
}

// userState is a user's role, status, password hash and session count, or
// none.
func userState(email string) func(*testing.T, *auditRouteEnv) string {
	return func(t *testing.T, e *auditRouteEnv) string {
		t.Helper()
		ctx := context.Background()
		u, err := e.db.GetUserByEmail(ctx, email)
		if errors.Is(err, models.ErrNotFound) {
			return "<none>"
		}
		if err != nil {
			t.Fatal(err)
		}
		sessions, err := e.db.CountUserSessions(ctx, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("role=%s status=%s hash=%s sessions=%d", u.Role, u.Status, u.PasswordHash, sessions)
	}
}

func setLocalPassword(t *testing.T, e *auditRouteEnv, u *models.User, password string) {
	t.Helper()
	hash, err := auth.HashLocalPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.db.SetUserPasswordHash(context.Background(), u.ID, hash); err != nil {
		t.Fatal(err)
	}
}

// tokenState names the user's API tokens.
func tokenState(t *testing.T, e *auditRouteEnv, userID models.UserID) string {
	t.Helper()
	tokens, err := e.db.ListAPITokensForUser(context.Background(), userID)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		names = append(names, fmt.Sprintf("%d:%s", tok.ID, tok.Name))
	}
	return strings.Join(names, ",")
}

// An audit insert that the database itself rejects, through a trigger on
// SQLite and a check constraint on Postgres, rolls the change back too. On
// Postgres the failed insert aborts the transaction, which must then roll
// back rather than commit what ran before it.
func TestDatabaseRejectedAuditInsertRollsBack(t *testing.T) {
	t.Parallel()
	forEachBackend(t, func(t *testing.T, backend string, db store.Store, raw *sql.DB) {
		ctx := context.Background()
		e := newAuditRouteEnvOn(t, db)
		reject, allow := `CREATE TRIGGER reject_setting_update BEFORE INSERT ON audit_events WHEN NEW.action = 'setting.update' BEGIN SELECT RAISE(ABORT, 'audit rejected'); END`, `DROP TRIGGER reject_setting_update`
		if backend == "postgres" {
			reject, allow = `ALTER TABLE audit_events ADD CONSTRAINT reject_setting_update CHECK (action <> 'setting.update') NOT VALID`, `ALTER TABLE audit_events DROP CONSTRAINT reject_setting_update`
		}
		if _, err := raw.ExecContext(ctx, reject); err != nil {
			t.Fatal(err)
		}
		put := func() auditResp {
			return e.do(http.MethodPut, adminPath("/settings/alerts.default_lookback"), `{"value":"45s","value_type":"duration","category":"alerts"}`, e.cookie)
		}
		state := lookbackSetting
		before := state(t, e)
		wantStatus(t, put(), http.StatusServiceUnavailable)
		if got := state(t, e); got != before {
			t.Errorf("setting after a rejected audit insert = %s, want %s", got, before)
		}
		// The failure event has the same action, so the database rejects it
		// too and nothing is stored.
		if events := e.events(); len(events) != 0 {
			t.Errorf("stored %d events, want none", len(events))
		}
		if _, err := raw.ExecContext(ctx, allow); err != nil {
			t.Fatal(err)
		}
		wantStatus(t, put(), http.StatusOK)
		if got := state(t, e); got != "45s" {
			t.Errorf("setting after the retry = %s, want 45s", got)
		}
		if ev := e.only(); ev.Action != string(audit.SettingUpdate) || ev.Outcome != models.AuditOutcomeSuccess {
			t.Errorf("retry event %s %s", ev.Action, ev.Outcome)
		}
	})
}

// An audit insert that finds the database busy is an audit failure: 503
// without Retry-After, and the route's own audit message where it has one. A
// transaction that cannot begin keeps the route's busy answer.
func TestAuditBusyIsAnAuditFailure(t *testing.T) {
	t.Parallel()
	busyErr := fmt.Errorf("insert audit event: %w: database is locked", models.ErrDatabaseBusy)

	e, faults := newFaultyAuditEnv(t, newServerTestDB(t))
	faults.arm(auditFault{tx: true, err: busyErr})
	resp := e.do(http.MethodPut, adminPath("/settings/alerts.default_lookback"), `{"value":"45s","value_type":"duration","category":"alerts"}`, e.cookie)
	if resp.status != http.StatusServiceUnavailable || !strings.Contains(string(resp.body), msgAuditUnavailable) || resp.header.Get(fiber.HeaderRetryAfter) != "" {
		t.Errorf("setting update with a busy audit insert: %d %q Retry-After %q, want 503 %q without Retry-After", resp.status, resp.body, resp.header.Get(fiber.HeaderRetryAfter), msgAuditUnavailable)
	}
	member := mkLocalUser(t, e, "member@example.com", models.UserRoleMember, "current-password-1")
	resp = e.setPassword(member.ID, "admin-reset-pass-1", e.cookie)
	if resp.status != http.StatusServiceUnavailable || !strings.Contains(string(resp.body), msgPasswordAuditFailed) || resp.header.Get(fiber.HeaderRetryAfter) != "" {
		t.Errorf("password set with a busy audit insert: %d %q Retry-After %q, want 503 %q without Retry-After", resp.status, resp.body, resp.header.Get(fiber.HeaderRetryAfter), msgPasswordAuditFailed)
	}

	var busy *armedBusyStore
	e = newAuditRouteEnv(t, withAuditStore(func(db store.Store) store.Store {
		busy = &armedBusyStore{Store: db}
		return busy
	}))
	busy.busy.Store(true)
	resp = e.do(http.MethodPut, adminPath("/settings/alerts.default_lookback"), `{"value":"45s","value_type":"duration","category":"alerts"}`, e.cookie)
	if resp.status != http.StatusInternalServerError || strings.Contains(string(resp.body), "Audit log") {
		t.Errorf("setting update that cannot begin: %d %s, want the route's 500", resp.status, resp.body)
	}
	member = mkLocalUser(t, e, "member@example.com", models.UserRoleMember, "current-password-1")
	resp = e.setPassword(member.ID, "admin-reset-pass-1", e.cookie)
	if resp.status != http.StatusServiceUnavailable || resp.header.Get(fiber.HeaderRetryAfter) != "1" || strings.Contains(string(resp.body), "Audit log") {
		t.Errorf("password set that cannot begin: %d %s Retry-After %q, want the busy 503 with Retry-After 1", resp.status, resp.body, resp.header.Get(fiber.HeaderRetryAfter))
	}
}

// A mandatory route that succeeds without storing its event in the
// transaction stores no event after the fact and counts a violation. Not
// parallel: it changes mandatoryAuditRoutes.
func TestMandatoryRouteWithoutTransactionalEvent(t *testing.T) {
	const route = "PUT /test/audit/mandatory"
	mandatoryAuditRoutes[route] = true
	t.Cleanup(func() { delete(mandatoryAuditRoutes, route) })
	e := newAuditRouteEnv(t)
	e.s.app.Put("/test/audit/mandatory", e.s.requireAuth, func(c fiber.Ctx) error {
		auditSet(c, audit.SettingTarget("k"), nil, audit.NewFields().Set("value", "v"))
		return c.SendStatus(fiber.StatusOK)
	}).Name(string(audit.SettingUpdate))
	e.logs.Reset()
	wantStatus(t, e.do(http.MethodPut, "/test/audit/mandatory", `{}`, e.cookie), http.StatusOK)
	if events := e.events(); len(events) != 0 {
		t.Errorf("stored %d events after the fact, want none", len(events))
	}
	if !strings.Contains(e.logs.String(), "audit invariant violation") {
		t.Errorf("no invariant violation logged: %s", e.logs.String())
	}
}

// A panic inside an audited write rolls the change back, and the failure
// event does not describe the write. Not parallel: it changes
// mandatoryAuditRoutes.
func TestPanicInAuditedWriteRollsBack(t *testing.T) {
	const route = "PUT /test/audit/panic"
	mandatoryAuditRoutes[route] = true
	t.Cleanup(func() { delete(mandatoryAuditRoutes, route) })
	e := newAuditRouteEnv(t)
	e.s.app.Put("/test/audit/panic", e.s.requireAuth, func(c fiber.Ctx) error {
		auditTarget(c, audit.SettingTarget("request-target"))
		auditDetail(c, "request", true)
		return e.s.auditedTx(c, fiber.StatusOK, func(tx store.StoreOps) error {
			if err := tx.UpsertSetting(c.Context(), "alerts.default_lookback", "45s", "duration", "alerts", "", false); err != nil {
				return err
			}
			auditSet(c, audit.SettingTarget("alerts.default_lookback"), nil, audit.NewFields().Set("value", "45s"))
			auditDetail(c, "claim", true)
			panic("boom")
		})
	}).Name(string(audit.SettingUpdate))
	wantStatus(t, e.do(http.MethodPut, "/test/audit/panic", `{}`, e.cookie), http.StatusInternalServerError)
	if got := lookbackSetting(t, e); got != "<none>" {
		t.Errorf("setting after the panic = %s, want none", got)
	}
	ev := e.only()
	if ev.Outcome != models.AuditOutcomeFailure || strings.Contains(string(ev.Detail), "claim") || (len(ev.Changes) != 0 && string(ev.Changes) != "{}") {
		t.Errorf("failure event %s detail %s changes %s, want a failure without the write", ev.Outcome, ev.Detail, ev.Changes)
	}
	if ev.TargetID != "request-target" || !strings.Contains(string(ev.Detail), `"request":true`) {
		t.Errorf("failure event target %q detail %s, want what the request staged before the write", ev.TargetID, ev.Detail)
	}
}

// errCommitFailed is the error commitFailStore returns for a commit.
var errCommitFailed = errors.New("commit failed")

// commitFailStore runs each transaction's callback, then rolls it back and
// returns errCommitFailed, as a commit that fails would.
type commitFailStore struct{ store.Store }

func (s commitFailStore) WithTx(ctx context.Context, fn func(store.StoreOps) error) error {
	err := s.Store.WithTx(ctx, func(tx store.StoreOps) error {
		if err := fn(tx); err != nil {
			return err
		}
		return errCommitFailed
	})
	if errors.Is(err, errCommitFailed) {
		return fmt.Errorf("commit: %w", errCommitFailed)
	}
	return err
}

// A commit that fails after the audit insert stores no success event and
// writes no success line: the batch is published only after a commit.
func TestFailedCommitStoresNoSuccessEvent(t *testing.T) {
	t.Parallel()
	forEachBackend(t, func(t *testing.T, _ string, db store.Store, _ *sql.DB) {
		e := newAuditRouteEnvOn(t, db, withAuditStore(func(db store.Store) store.Store { return commitFailStore{db} }), withAuditLogLines())
		e.logs.Reset()
		resp := e.do(http.MethodPut, adminPath("/settings/alerts.default_lookback"), `{"value":"45s","value_type":"duration","category":"alerts"}`, e.cookie)
		wantStatus(t, resp, http.StatusInternalServerError)
		if got := lookbackSetting(t, e); got == "45s" {
			t.Error("the failed commit stored the setting")
		}
		if lines := e.logs.String(); strings.Contains(lines, `"outcome":"success"`) {
			t.Errorf("a failed commit wrote a success audit line: %s", lines)
		}
		if ev := e.only(); ev.Outcome != models.AuditOutcomeFailure || ev.Status != http.StatusInternalServerError {
			t.Errorf("event %s status %d, want one failure with 500", ev.Outcome, ev.Status)
		}
	})
}

// A core function may map the transaction's error to one of its own; the
// request still answers 503 when the audit insert caused it. Not parallel:
// it changes mandatoryAuditRoutes.
func TestRemappedAuditFailureStillAnswers503(t *testing.T) {
	const route = "PUT /test/audit/remap"
	mandatoryAuditRoutes[route] = true
	t.Cleanup(func() { delete(mandatoryAuditRoutes, route) })
	e, faults := newFaultyAuditEnv(t, newServerTestDB(t))
	errMapped := errors.New("not found")
	e.s.app.Put("/test/audit/remap", e.s.requireAuth, func(c fiber.Ctx) error {
		w := e.s.beginAuditedWrite(c, fiber.StatusOK)
		err := e.s.store.WithTx(c.Context(), func(tx store.StoreOps) error {
			if err := tx.UpsertSetting(c.Context(), "alerts.default_lookback", "45s", "duration", "alerts", "", false); err != nil {
				return err
			}
			auditSet(c, audit.SettingTarget("alerts.default_lookback"), nil, audit.NewFields().Set("value", "45s"))
			return w.record(tx)
		})
		if err != nil {
			err = errMapped // as a core function that maps every error would
		}
		if err := w.done(err); err != nil {
			return SendError(c, fiber.StatusNotFound, err.Error())
		}
		return c.SendStatus(fiber.StatusOK)
	}).Name(string(audit.SettingUpdate))
	faults.arm(auditFault{tx: true})
	resp := e.do(http.MethodPut, "/test/audit/remap", `{}`, e.cookie)
	if resp.status != http.StatusServiceUnavailable {
		t.Fatalf("status %d %s, want 503", resp.status, resp.body)
	}
	if got := lookbackSetting(t, e); got != "<none>" {
		t.Errorf("setting = %s, want none", got)
	}
}

// A mandatory route whose request has no event to build, such as one with
// no actor, fails closed. Not parallel: it changes mandatoryAuditRoutes.
func TestMandatoryRouteWithoutEnvelopeFailsClosed(t *testing.T) {
	const route = "PUT /test/audit/anonymous"
	mandatoryAuditRoutes[route] = true
	t.Cleanup(func() { delete(mandatoryAuditRoutes, route) })
	e := newAuditRouteEnv(t)
	e.s.app.Put("/test/audit/anonymous", func(c fiber.Ctx) error {
		return e.s.auditedTx(c, fiber.StatusOK, func(tx store.StoreOps) error {
			auditSet(c, audit.SettingTarget("alerts.default_lookback"), nil, audit.NewFields().Set("value", "45s"))
			return tx.UpsertSetting(c.Context(), "alerts.default_lookback", "45s", "duration", "alerts", "", false)
		})
	}).Name(string(audit.SettingUpdate))
	wantStatus(t, e.do(http.MethodPut, "/test/audit/anonymous", `{}`), http.StatusServiceUnavailable)
	if got := lookbackSetting(t, e); got != "<none>" {
		t.Errorf("setting = %s, want none", got)
	}
}

// pendingTxAudit marks a configuration route that M2 has not yet moved into
// the transaction of its change.
const pendingTxAudit = "pending: moves into the change's transaction later in M2"

// auditBestEffortRoutes lists each route with an audit action whose success
// event the middleware records after the response, and why (RFC 0009).
var auditBestEffortRoutes = []auditExemption{
	{http.MethodPost, "/api/v1/auth/local/login", "a sign-in stays available during an audit outage"},
	{http.MethodGet, "/api/v1/auth/callback", "a sign-in stays available during an audit outage"},
	{http.MethodPost, "/api/v1/auth/logout", "a sign-out stays available during an audit outage"},
	{http.MethodGet, "/api/v1/admin/audit-events/export", "reads the audit log"},
	{http.MethodPost, "/api/v1/admin/settings/test-email", "sends a test email, changes no configuration"},
	{http.MethodPost, "/api/v1/notification-destinations/test", "sends a test notification, changes no configuration"},
	{http.MethodPost, teamSourcePrefix + "/logs/export", "stores log.export before the stream starts (RecordOrFail)"},
	{http.MethodPost, teamSourcePrefix + "/exports", "stores log.export with the job in one transaction"},
	{http.MethodGet, teamSourcePrefix + "/exports/:exportID/download", "reads an export"},
	{http.MethodDelete, "/api/v1/query-shares/:token", pendingTxAudit},
	{http.MethodDelete, "/api/v1/me/tokens/:tokenID", pendingTxAudit},
	{http.MethodPut, "/api/v1/admin/users/:userID", pendingTxAudit},
	{http.MethodDelete, "/api/v1/admin/users/:userID", pendingTxAudit},
	{http.MethodPost, "/api/v1/admin/service-accounts", pendingTxAudit},
	{http.MethodDelete, "/api/v1/admin/service-accounts/:userID", pendingTxAudit},
	{http.MethodDelete, "/api/v1/admin/service-accounts/:userID/tokens/:tokenID", pendingTxAudit},
	{http.MethodPost, "/api/v1/admin/service-accounts/:userID/teams", pendingTxAudit},
	{http.MethodDelete, "/api/v1/admin/service-accounts/:userID/teams/:teamID", pendingTxAudit},
	{http.MethodPost, "/api/v1/admin/teams", pendingTxAudit},
	{http.MethodDelete, "/api/v1/admin/teams/:teamID", pendingTxAudit},
	{http.MethodPost, "/api/v1/admin/sources", pendingTxAudit},
	{http.MethodPut, "/api/v1/admin/sources/:sourceID", pendingTxAudit},
	{http.MethodDelete, "/api/v1/admin/sources/:sourceID", pendingTxAudit},
	{http.MethodPost, "/api/v1/teams/:teamID/members/", pendingTxAudit},
	{http.MethodPut, "/api/v1/teams/:teamID/members/:userID", pendingTxAudit},
	{http.MethodDelete, "/api/v1/teams/:teamID/members/:userID", pendingTxAudit},
	{http.MethodPut, "/api/v1/teams/:teamID", pendingTxAudit},
	{http.MethodPost, "/api/v1/collections/", pendingTxAudit},
	{http.MethodPut, "/api/v1/collections/:collectionID", pendingTxAudit},
	{http.MethodDelete, "/api/v1/collections/:collectionID", pendingTxAudit},
	{http.MethodPost, "/api/v1/collections/:collectionID/members", pendingTxAudit},
	{http.MethodPut, "/api/v1/collections/:collectionID/members/:userID", pendingTxAudit},
	{http.MethodDelete, "/api/v1/collections/:collectionID/members/:userID", pendingTxAudit},
	{http.MethodPost, "/api/v1/collections/:collectionID/teams", pendingTxAudit},
	{http.MethodDelete, "/api/v1/collections/:collectionID/teams/:teamID", pendingTxAudit},
	{http.MethodPost, "/api/v1/collections/:collectionID/items", pendingTxAudit},
	{http.MethodPut, "/api/v1/collections/:collectionID/items/:queryID", pendingTxAudit},
	{http.MethodDelete, "/api/v1/collections/:collectionID/items/:queryID", pendingTxAudit},
	{http.MethodPost, "/api/v1/saved-queries/", pendingTxAudit},
	{http.MethodPut, "/api/v1/saved-queries/:queryID", pendingTxAudit},
	{http.MethodDelete, "/api/v1/saved-queries/:queryID", pendingTxAudit},
	{http.MethodPost, "/api/v1/teams/:teamID/sources/", pendingTxAudit},
	{http.MethodDelete, "/api/v1/teams/:teamID/sources/:sourceID", pendingTxAudit},
	{http.MethodPost, "/api/v1/teams/:teamID/sources/:sourceID/query-shares", pendingTxAudit},
	{http.MethodPost, "/api/v1/teams/:teamID/sources/:sourceID/views", pendingTxAudit},
	{http.MethodPut, "/api/v1/teams/:teamID/sources/:sourceID/views/:viewID", pendingTxAudit},
	{http.MethodDelete, "/api/v1/teams/:teamID/sources/:sourceID/views/:viewID", pendingTxAudit},
	{http.MethodPut, "/api/v1/teams/:teamID/sources/:sourceID/views/:viewID/default", pendingTxAudit},
	{http.MethodDelete, "/api/v1/teams/:teamID/sources/:sourceID/views/:viewID/default", pendingTxAudit},
	{http.MethodPost, "/api/v1/alerts/", pendingTxAudit},
	{http.MethodPut, "/api/v1/alerts/:alertID", pendingTxAudit},
	{http.MethodDelete, "/api/v1/alerts/:alertID", pendingTxAudit},
	{http.MethodPost, "/api/v1/alerts/:alertID/resolve", pendingTxAudit},
	{http.MethodPost, "/api/v1/alert-silences/", pendingTxAudit},
	{http.MethodPut, "/api/v1/alert-silences/:silenceID", pendingTxAudit},
	{http.MethodDelete, "/api/v1/alert-silences/:silenceID", pendingTxAudit},
	{http.MethodPost, "/api/v1/notification-destinations/", pendingTxAudit},
	{http.MethodPut, "/api/v1/notification-destinations/:destinationID", pendingTxAudit},
	{http.MethodDelete, "/api/v1/notification-destinations/:destinationID", pendingTxAudit},
	{http.MethodPost, "/api/v1/dashboards/", pendingTxAudit},
	{http.MethodPut, "/api/v1/dashboards/:dashboardID", pendingTxAudit},
	{http.MethodDelete, "/api/v1/dashboards/:dashboardID", pendingTxAudit},
	{http.MethodPost, "/api/v1/reports/", pendingTxAudit},
	{http.MethodPut, "/api/v1/reports/:reportID", pendingTxAudit},
	{http.MethodDelete, "/api/v1/reports/:reportID", pendingTxAudit},
	{http.MethodPost, "/api/v1/reports/:reportID/pause", pendingTxAudit},
	{http.MethodPost, "/api/v1/reports/:reportID/resume", pendingTxAudit},
	{http.MethodPost, "/api/v1/reports/:reportID/claim", pendingTxAudit},
	{http.MethodDelete, "/api/v1/reports/:reportID/recipients/me", pendingTxAudit},
	{http.MethodPost, "/api/v1/oauth/requests/:requestID/decision", pendingTxAudit},
	{http.MethodDelete, "/api/v1/me/connected-apps/:grantID", pendingTxAudit},
}

// txAuditCaseTables lists every table of txAuditCase.
var txAuditCaseTables = [][]txAuditCase{credentialAndPilotCases}

// auditPolicyProblems names each route with an audit action that is neither
// mandatory nor best-effort, or both; each mandatory route without an
// injection case; and each policy entry that matches no route.
func auditPolicyProblems(routes []fiber.Route, bestEffort []auditExemption, mandatory map[string]bool, tables [][]txAuditCase) []string {
	var problems []string
	covered := map[string]bool{}
	for _, table := range tables {
		for _, tc := range table {
			covered[tc.route] = true
		}
	}
	seen := map[string]bool{}
	for i := range routes {
		r := &routes[i]
		if _, named := audit.Lookup(r.Name); !named || r.Method == fiber.MethodHead {
			continue
		}
		key := r.Method + " " + r.Path
		if seen[key] {
			continue
		}
		seen[key] = true
		be := slices.ContainsFunc(bestEffort, func(e auditExemption) bool { return e.method == r.Method && e.path == r.Path })
		switch {
		case mandatory[key] && be:
			problems = append(problems, key+" is mandatory and best-effort")
		case mandatory[key] && !covered[key]:
			problems = append(problems, key+" is mandatory and has no audit failure case")
		case !mandatory[key] && !be:
			problems = append(problems, key+" has an audit action and no audit policy")
		}
	}
	for key := range mandatory {
		if !seen[key] {
			problems = append(problems, "mandatory route "+key+" matches no route")
		}
	}
	for _, e := range bestEffort {
		if !seen[e.method+" "+e.path] {
			problems = append(problems, "best-effort route "+e.method+" "+e.path+" matches no route")
		}
	}
	slices.Sort(problems)
	return problems
}

func TestEveryAuditedRouteHasAnAuditPolicy(t *testing.T) {
	t.Parallel()
	e := newOAuthEnvWithConfig(t, testOAuthConfig(), models.UserRoleAdmin)
	routes := e.srv.app.GetRoutes(true)
	for _, p := range auditPolicyProblems(routes, auditBestEffortRoutes, mandatoryAuditRoutes, txAuditCaseTables) {
		t.Error(p)
	}

	// A mandatory route without a case, or with no policy, fails.
	if got := auditPolicyProblems(routes, auditBestEffortRoutes, mandatoryAuditRoutes, nil); len(got) != len(mandatoryAuditRoutes) {
		t.Errorf("problems without cases = %q, want one per mandatory route", got)
	}
	if got := auditPolicyProblems(routes, nil, mandatoryAuditRoutes, txAuditCaseTables); len(got) != len(auditBestEffortRoutes) {
		t.Errorf("problems without best-effort routes = %d, want %d", len(got), len(auditBestEffortRoutes))
	}
}

// A mandatory route that names no registered action has no event to store,
// so it fails closed and writes nothing. Not parallel: it changes
// mandatoryAuditRoutes.
func TestMandatoryRouteWithoutActionFailsClosed(t *testing.T) {
	const route = "PUT /test/audit/unnamed"
	mandatoryAuditRoutes[route] = true
	t.Cleanup(func() { delete(mandatoryAuditRoutes, route) })
	e := newAuditRouteEnv(t)
	e.s.app.Put("/test/audit/unnamed", e.s.requireAuth, func(c fiber.Ctx) error {
		return e.s.auditedTx(c, fiber.StatusOK, func(tx store.StoreOps) error {
			return tx.UpsertSetting(c.Context(), "alerts.default_lookback", "45s", "duration", "alerts", "", false)
		})
	})
	wantStatus(t, e.do(http.MethodPut, "/test/audit/unnamed", `{}`, e.cookie), http.StatusServiceUnavailable)
	if got := lookbackSetting(t, e); got != "<none>" {
		t.Errorf("setting = %s, want none", got)
	}
}
