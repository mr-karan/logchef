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
	"sync"
	"sync/atomic"
	"testing"

	"github.com/mr-karan/logchef/internal/auth"
	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/core"
	"github.com/mr-karan/logchef/internal/oauth"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/internal/store/sqlite"
	"github.com/mr-karan/logchef/pkg/models"
)

const bootstrapAdminEmail = "bootstrap@example.com"

// newPasswordEnv is an audit route env with local auth on and a config
// bootstrap admin, as ensureLocalAdmin leaves it at startup.
func newPasswordEnv(t *testing.T, options ...auditEnvOption) (*auditRouteEnv, *models.User) {
	t.Helper()
	options = append([]auditEnvOption{withConfig(func(cfg *config.Config) {
		cfg.Auth.Local.AdminEmail = bootstrapAdminEmail
		cfg.Auth.Local.AdminPassword = "bootstrap-password"
	})}, options...)
	e := newAuditRouteEnv(t, options...)
	bootstrap := mkLocalUser(t, e, bootstrapAdminEmail, models.UserRoleAdmin, "bootstrap-password")
	return e, bootstrap
}

// mkLocalUser creates a user, with a local password unless password is empty.
func mkLocalUser(t *testing.T, e *auditRouteEnv, email string, role models.UserRole, password string) *models.User {
	t.Helper()
	u := mkTestUser(t, e.db, email, role)
	if password != "" {
		hash, err := auth.HashLocalPassword(password)
		if err != nil {
			t.Fatal(err)
		}
		if err := e.db.SetUserPasswordHash(context.Background(), u.ID, hash); err != nil {
			t.Fatal(err)
		}
		u.PasswordHash = hash
	}
	return u
}

func (e *auditRouteEnv) login(email, password string) auditResp {
	e.t.Helper()
	body, err := json.Marshal(map[string]string{"email": email, "password": password})
	if err != nil {
		e.t.Fatal(err)
	}
	return e.do(http.MethodPost, "/api/v1/auth/local/login", string(body))
}

func (e *auditRouteEnv) setPassword(userID models.UserID, password string, cookie *http.Cookie) auditResp {
	e.t.Helper()
	body, err := json.Marshal(map[string]string{"password": password})
	if err != nil {
		e.t.Fatal(err)
	}
	return e.do(http.MethodPost, fmt.Sprintf("/api/v1/admin/users/%d/password", userID), string(body), cookie)
}

func (e *auditRouteEnv) changePassword(current, next string, cookie *http.Cookie) auditResp {
	e.t.Helper()
	body, err := json.Marshal(map[string]string{"current_password": current, "new_password": next})
	if err != nil {
		e.t.Fatal(err)
	}
	return e.do(http.MethodPut, "/api/v1/me/password", string(body), cookie)
}

// sessionAlive reports whether cookie still authenticates.
func (e *auditRouteEnv) sessionAlive(cookie *http.Cookie) bool {
	e.t.Helper()
	switch resp := e.do(http.MethodGet, "/api/v1/me", "", cookie); resp.status {
	case http.StatusOK:
		return true
	case http.StatusUnauthorized:
		return false
	default:
		e.t.Fatalf("GET /me: status %d: %s", resp.status, resp.body)
		return false
	}
}

// wantNoSecrets fails if a response or a stored event holds a password or a
// bcrypt hash.
func wantNoSecrets(t *testing.T, where string, data []byte, passwords ...string) {
	t.Helper()
	text := string(data)
	if strings.Contains(text, "$2a$") || strings.Contains(text, "$2b$") || strings.Contains(text, "password_hash") {
		t.Errorf("%s holds a password hash: %s", where, text)
	}
	for _, p := range passwords {
		if strings.Contains(text, p) {
			t.Errorf("%s holds the password %q", where, p)
		}
	}
}

// wantRejected checks a 400 whose message mentions fragment.
func wantRejected(t *testing.T, resp auditResp, fragment string) {
	t.Helper()
	wantStatus(t, resp, http.StatusBadRequest)
	if !strings.Contains(string(resp.body), fragment) {
		t.Errorf("response %s, want it to mention %q", resp.body, fragment)
	}
}

func eventJSON(t *testing.T, ev models.AuditEvent) []byte {
	t.Helper()
	data, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestAdminSetUserPassword(t *testing.T) {
	t.Parallel()
	e, bootstrap := newPasswordEnv(t)
	member := mkLocalUser(t, e, "member@example.com", models.UserRoleMember, "")
	first, second := sessionCookie(t, e.db, member), sessionCookie(t, e.db, member)

	// An initial password for a user without one ends every session.
	const initial = "initial-password-1"
	resp := e.setPassword(member.ID, initial, e.cookie)
	wantStatus(t, resp, http.StatusOK)
	wantNoSecrets(t, "set response", resp.body, initial)
	ev := e.only()
	checkActorAndTarget(t, ev, "user_password.set", e.admin, "user", strconv.Itoa(int(member.ID)))
	if d := detailOf(t, ev); d["initial"] != true || d["sessions_revoked"] != "all" {
		t.Errorf("detail %s, want initial true and sessions_revoked all", ev.Detail)
	}
	if len(ev.Changes) != 0 && string(ev.Changes) != "null" && string(ev.Changes) != "{}" {
		t.Errorf("a password event stored changes %s", ev.Changes)
	}
	wantNoSecrets(t, "set event", eventJSON(t, ev), initial)
	if e.sessionAlive(first) || e.sessionAlive(second) {
		t.Error("an admin password set left a session of the user alive")
	}
	wantStatus(t, e.login(member.Email, initial), http.StatusOK)
	e.reset()

	// A reset of an existing password: the old one stops working and the
	// session from the last sign-in ends.
	live := sessionCookie(t, e.db, member)
	const reset = "reset-password-22"
	wantStatus(t, e.setPassword(member.ID, reset, e.cookie), http.StatusOK)
	ev = e.only()
	if d := detailOf(t, ev); d["initial"] != false || d["sessions_revoked"] != "all" {
		t.Errorf("reset detail %s", ev.Detail)
	}
	wantNoSecrets(t, "reset event", eventJSON(t, ev), initial, reset)
	if e.sessionAlive(live) {
		t.Error("an admin reset left the user's session alive")
	}
	wantStatus(t, e.login(member.Email, initial), http.StatusUnauthorized)
	wantStatus(t, e.login(member.Email, reset), http.StatusOK)
	e.reset()

	// Rejections store no password event and change nothing.
	wantRejected(t, e.setPassword(member.ID, "short", e.cookie), "at least 10 characters")
	wantRejected(t, e.setPassword(member.ID, strings.Repeat("x", 73), e.cookie), "at most 72 bytes")
	wantRejected(t, e.setPassword(e.admin.ID, "own-password-12", e.cookie), "Settings")
	wantRejected(t, e.setPassword(bootstrap.ID, "bootstrap-new-1", e.cookie), "auth.local.admin_password")
	wantStatus(t, e.setPassword(member.ID, "member-password", sessionCookie(t, e.db, member)), http.StatusForbidden)
	wantStatus(t, e.setPassword(models.UserID(99999), "missing-user-1", e.cookie), http.StatusNotFound)
	for _, ev := range e.events() {
		if strings.HasPrefix(ev.Action, "user_password.") {
			t.Errorf("a rejected request stored %s", ev.Action)
		}
	}
	wantStatus(t, e.login(member.Email, reset), http.StatusOK)
	wantStatus(t, e.login(bootstrap.Email, "bootstrap-password"), http.StatusOK)
}

// doRaw sends a request with the given content type and headers.
func (e *auditRouteEnv) doRaw(method, path, contentType, body string, headers map[string]string, cookies ...*http.Cookie) auditResp {
	e.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := doTest(e.s.app, req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	return auditResp{status: resp.StatusCode, header: resp.Header, body: data}
}

// bearerPost POSTs JSON with an API token.
func (e *auditRouteEnv) bearerPost(path, token, body string) auditResp {
	e.t.Helper()
	return e.doRaw(http.MethodPost, path, "application/json", body, map[string]string{"Authorization": "Bearer " + token})
}

// wantNoPasswordWrite checks that a refused request stored no password and
// no successful password event for user. A 5xx still records its failure.
func wantNoPasswordWrite(t *testing.T, e *auditRouteEnv, user *models.User) {
	t.Helper()
	got, err := e.db.GetUser(context.Background(), user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.PasswordHash != user.PasswordHash {
		t.Errorf("a refused request changed the password of %s", user.Email)
	}
	events := e.events()
	for i := range events {
		if strings.HasPrefix(events[i].Action, "user_password.") && events[i].Outcome == models.AuditOutcomeSuccess {
			t.Errorf("a refused request stored a successful %s", events[i].Action)
		}
	}
}

// A password lets its holder sign in as the user, so every password-bearing
// write needs an admin browser session or an admin token with '*' scope.
func TestPasswordWritesNeedFullAuthority(t *testing.T) {
	t.Parallel()
	e, bootstrap := newPasswordEnv(t, withConfig(func(cfg *config.Config) { cfg.Auth.AdminEmails = []string{"boss@example.com"} }))
	member := mkLocalUser(t, e, "member@example.com", models.UserRoleMember, "")
	inactiveAdmin := mkLocalUser(t, e, "dormant-admin@example.com", models.UserRoleAdmin, "")
	inactiveAdmin.Status = models.UserStatusInactive
	if err := e.db.UpdateUser(context.Background(), inactiveAdmin); err != nil {
		t.Fatal(err)
	}
	// An auth.admin_emails account that someone demoted: the next startup
	// promotes it back, so a password planted now becomes an admin login.
	demoted := mkLocalUser(t, e, "boss@example.com", models.UserRoleMember, "")

	usersWrite := apiToken(t, e.s, e.admin, models.TokenScopeUsersWrite)
	setPath := func(u *models.User) string { return fmt.Sprintf("/api/v1/admin/users/%d/password", u.ID) }

	// (1) Reset a member's password, then sign in as the member.
	wantStatus(t, e.bearerPost(setPath(member), usersWrite, `{"password":"stolen-pass-1"}`), http.StatusForbidden)
	wantStatus(t, e.login(member.Email, "stolen-pass-1"), http.StatusUnauthorized)
	// (2) Plant a password on an inactive admin, by set or by create.
	wantStatus(t, e.bearerPost(setPath(inactiveAdmin), usersWrite, `{"password":"stolen-pass-1"}`), http.StatusForbidden)
	wantStatus(t, e.bearerPost("/api/v1/admin/users", usersWrite,
		`{"email":"sleeper@example.com","full_name":"Sleeper","role":"admin","status":"inactive","password":"stolen-pass-1"}`), http.StatusForbidden)
	if _, err := e.db.GetUserByEmail(context.Background(), "sleeper@example.com"); !models.IsNotFound(err) {
		t.Errorf("a refused create still created the user: %v", err)
	}
	// A member created with a password is refused too.
	wantStatus(t, e.bearerPost("/api/v1/admin/users", usersWrite,
		`{"email":"plain@example.com","full_name":"Plain","password":"stolen-pass-1"}`), http.StatusForbidden)
	// (3) Plant a password on a demoted auth.admin_emails account.
	wantStatus(t, e.bearerPost(setPath(demoted), usersWrite, `{"password":"stolen-pass-1"}`), http.StatusForbidden)
	for _, u := range []*models.User{member, inactiveAdmin, demoted} {
		wantNoPasswordWrite(t, e, u)
	}
	// users:write without a password still creates users, as before.
	wantStatus(t, e.bearerPost("/api/v1/admin/users", usersWrite, `{"email":"sso-only@example.com","full_name":"SSO"}`), http.StatusCreated)

	// An admin token with '*' scope, and the admin's session, may.
	full := apiToken(t, e.s, e.admin, models.TokenScopeAll)
	wantStatus(t, e.bearerPost(setPath(member), full, `{"password":"granted-pass-1"}`), http.StatusOK)
	wantStatus(t, e.bearerPost(setPath(inactiveAdmin), full, `{"password":"granted-pass-1"}`), http.StatusOK)
	wantStatus(t, e.setPassword(demoted.ID, "granted-pass-2", e.cookie), http.StatusOK)
	// A member's '*' token never reaches the admin routes.
	memberFull := apiToken(t, e.s, member, models.TokenScopeAll)
	wantStatus(t, e.bearerPost(setPath(demoted), memberFull, `{"password":"granted-pass-3"}`), http.StatusForbidden)

	// The bootstrap admin is refused even with full authority.
	wantRejected(t, e.bearerPost(setPath(bootstrap), full, `{"password":"bootstrap-new-1"}`), "auth.local.admin_password")
}

// A password-bearing write takes JSON only, so a cross-site HTML form cannot
// send one with the admin's cookie.
func TestPasswordWritesRefuseFormBodies(t *testing.T) {
	t.Parallel()
	e, _ := newPasswordEnv(t)
	member := mkLocalUser(t, e, "member@example.com", models.UserRoleMember, "current-password-1")
	memberSession := sessionCookie(t, e.db, member)
	setPath := fmt.Sprintf("/api/v1/admin/users/%d/password", member.ID)
	const boundary = "x-boundary"
	multipart := func(fields map[string]string) string {
		var b strings.Builder
		for k, v := range fields {
			fmt.Fprintf(&b, "--%s\r\nContent-Disposition: form-data; name=%q\r\n\r\n%s\r\n", boundary, k, v)
		}
		b.WriteString("--" + boundary + "--\r\n")
		return b.String()
	}
	for _, tc := range []struct {
		name, method, path, contentType, body string
		cookie                                *http.Cookie
	}{
		{"set, form", http.MethodPost, setPath, "application/x-www-form-urlencoded", "password=forged-pass-1", e.cookie},
		{"set, multipart", http.MethodPost, setPath, "multipart/form-data; boundary=" + boundary, multipart(map[string]string{"password": "forged-pass-1"}), e.cookie},
		{"set, text", http.MethodPost, setPath, "text/plain", `{"password":"forged-pass-1"}`, e.cookie},
		{"set, no type", http.MethodPost, setPath, "", `{"password":"forged-pass-1"}`, e.cookie},
		{"create, form", http.MethodPost, "/api/v1/admin/users", "application/x-www-form-urlencoded", "email=forged%40example.com&full_name=F&role=admin&password=forged-pass-1", e.cookie},
		{"create, multipart", http.MethodPost, "/api/v1/admin/users", "multipart/form-data; boundary=" + boundary, multipart(map[string]string{"email": "forged@example.com", "full_name": "F", "password": "forged-pass-1"}), e.cookie},
		{"change, form", http.MethodPut, "/api/v1/me/password", "application/x-www-form-urlencoded", "current_password=current-password-1&new_password=forged-pass-1", memberSession},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := e.doRaw(tc.method, tc.path, tc.contentType, tc.body, nil, tc.cookie)
			if resp.status != http.StatusUnsupportedMediaType {
				t.Errorf("status %d, want 415: %s", resp.status, resp.body)
			}
		})
	}
	if _, err := e.db.GetUserByEmail(context.Background(), "forged@example.com"); !models.IsNotFound(err) {
		t.Errorf("a form body created a user: %v", err)
	}
	wantNoPasswordWrite(t, e, member)
	wantStatus(t, e.login(member.Email, "current-password-1"), http.StatusOK)
}

// withOAuthOrigin runs the env with Logchef OAuth, which gives the server a
// browser origin.
func withOAuthOrigin(t *testing.T) auditEnvOption {
	return func(setup *auditEnvSetup) {
		oauthCfg := testOAuthConfig()
		setup.opts.Config.Server.PublicURL = oauthCfg.Server.PublicURL
		setup.opts.Config.Auth.OAuth = oauthCfg.Auth.OAuth
		setup.opts.Config.Auth.APITokenSecret = oauthCfg.Auth.APITokenSecret
		oauthServer, err := oauth.New(setup.opts.Config, setup.db, testAuditRecorder(t, setup.db), slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatalf("oauth.New: %v", err)
		}
		setup.opts.OAuth = oauthServer
	}
}

// With Logchef OAuth on, the server knows its browser origin, and session
// callers of the password routes must send it.
func TestPasswordWritesCheckSessionOrigin(t *testing.T) {
	t.Parallel()
	e := newAuditRouteEnv(t, withOAuthOrigin(t))
	member := mkLocalUser(t, e, "member@example.com", models.UserRoleMember, "")
	path := fmt.Sprintf("/api/v1/admin/users/%d/password", member.ID)
	body := `{"password":"origin-pass-1"}`
	wantStatus(t, e.doRaw(http.MethodPost, path, "application/json", body, map[string]string{"Origin": "https://evil.example"}, e.cookie), http.StatusForbidden)
	wantStatus(t, e.doRaw(http.MethodPost, path, "application/json", body, nil, e.cookie), http.StatusForbidden)
	wantStatus(t, e.doRaw(http.MethodPost, path, "application/json", body, map[string]string{"Origin": e.s.oauth.BrowserOrigin()}, e.cookie), http.StatusOK)
}

func TestAdminCreateUserWithPassword(t *testing.T) {
	t.Parallel()
	e, _ := newPasswordEnv(t)

	const password = "created-password-1"
	resp := e.do(http.MethodPost, "/api/v1/admin/users",
		fmt.Sprintf(`{"email":"new@example.com","full_name":"New","role":"member","status":"active","password":%q}`, password), e.cookie)
	wantStatus(t, resp, http.StatusCreated)
	wantNoSecrets(t, "create response", resp.body, password)
	ev := e.only()
	if ev.Action != "user.create" || detailOf(t, ev)["local_login"] != true {
		t.Errorf("create event %s detail %s, want local_login", ev.Action, ev.Detail)
	}
	wantNoSecrets(t, "create event", eventJSON(t, ev), password)
	wantStatus(t, e.login("new@example.com", password), http.StatusOK)

	// Without a password the user is created as before, with no local login.
	wantStatus(t, e.do(http.MethodPost, "/api/v1/admin/users", `{"email":"sso@example.com","full_name":"SSO"}`, e.cookie), http.StatusCreated)
	if u, err := e.db.GetUserByEmail(context.Background(), "sso@example.com"); err != nil || u.PasswordHash != "" {
		t.Errorf("user created without a password: %v, hash set %v", err, u != nil && u.PasswordHash != "")
	}

	// An invalid password creates no user.
	wantRejected(t, e.do(http.MethodPost, "/api/v1/admin/users", `{"email":"short@example.com","full_name":"Short","password":"short"}`, e.cookie), "at least 10 characters")
	if _, err := e.db.GetUserByEmail(context.Background(), "short@example.com"); !models.IsNotFound(err) {
		t.Errorf("a rejected password still created the user: %v", err)
	}
}

func TestPasswordRoutesWithLocalAuthDisabled(t *testing.T) {
	t.Parallel()
	e := newAuditRouteEnv(t, withConfig(func(cfg *config.Config) { cfg.Auth.Local.Enabled = false }))
	member := mkTestUser(t, e.db, "member@example.com", models.UserRoleMember)

	wantStatus(t, e.setPassword(member.ID, "some-password-1", e.cookie), http.StatusNotFound)
	wantStatus(t, e.changePassword("current-password", "next-password-1", e.cookie), http.StatusNotFound)
	wantRejected(t, e.do(http.MethodPost, "/api/v1/admin/users", `{"email":"x@example.com","full_name":"X","password":"some-password-1"}`, e.cookie), "not enabled")
	if _, err := e.db.GetUserByEmail(context.Background(), "x@example.com"); !models.IsNotFound(err) {
		t.Errorf("a password with local auth off still created the user: %v", err)
	}
	if strings.Contains(string(e.do(http.MethodGet, "/api/v1/me", "", e.cookie).body), "local_password") {
		t.Error("/me reports a local password with local auth off")
	}
}

func TestChangeOwnPassword(t *testing.T) {
	t.Parallel()
	e, bootstrap := newPasswordEnv(t)
	const current, next = "current-password-1", "next-password-22"
	user := mkLocalUser(t, e, "user@example.com", models.UserRoleMember, current)
	mine, other := sessionCookie(t, e.db, user), sessionCookie(t, e.db, user)
	bystander := mkLocalUser(t, e, "bystander@example.com", models.UserRoleMember, "")
	bystanderSession := sessionCookie(t, e.db, bystander)

	me := e.do(http.MethodGet, "/api/v1/me", "", mine)
	if !strings.Contains(string(me.body), `"local_password":{"managed_by_config":false,"set":true}`) {
		t.Errorf("/me %s, want local_password set and not managed by config", me.body)
	}
	wantNoSecrets(t, "/me", me.body, current)

	// Rejections first: each leaves the password and every session as they were.
	wantRejected(t, e.changePassword("not-the-password", next, mine), "Current password is incorrect")
	wantRejected(t, e.changePassword(current, current, mine), "must be different")
	wantRejected(t, e.changePassword(current, "short", mine), "at least 10 characters")
	wantRejected(t, e.changePassword(current, strings.Repeat("y", 73), mine), "at most 72 bytes")
	if got := e.events(); len(got) != 0 {
		t.Errorf("rejected changes stored %d events", len(got))
	}
	if !e.sessionAlive(other) {
		t.Fatal("a rejected change ended a session")
	}

	resp := e.changePassword(current, next, mine)
	wantStatus(t, resp, http.StatusOK)
	wantNoSecrets(t, "change response", resp.body, current, next)
	ev := e.only()
	checkActorAndTarget(t, ev, "user_password.change", user, "user", strconv.Itoa(int(user.ID)))
	if d := detailOf(t, ev); d["sessions_revoked"] != "others" {
		t.Errorf("detail %s, want sessions_revoked others", ev.Detail)
	}
	wantNoSecrets(t, "change event", eventJSON(t, ev), current, next)
	if !e.sessionAlive(mine) {
		t.Error("the change ended the session that made it")
	}
	if e.sessionAlive(other) {
		t.Error("the change left the user's other session alive")
	}
	if !e.sessionAlive(bystanderSession) {
		t.Error("the change ended another user's session")
	}
	wantStatus(t, e.login(user.Email, current), http.StatusUnauthorized)
	wantStatus(t, e.login(user.Email, next), http.StatusOK)

	// An account without a password signs in with SSO and has nothing to change.
	wantRejected(t, e.changePassword("anything-at-all", next, bystanderSession), "no password")
	// The config bootstrap admin's password comes from config.
	bootstrapSession := sessionCookie(t, e.db, bootstrap)
	if !strings.Contains(string(e.do(http.MethodGet, "/api/v1/me", "", bootstrapSession).body), `"managed_by_config":true`) {
		t.Error("/me does not mark the bootstrap admin's password as managed by config")
	}
	wantRejected(t, e.changePassword("bootstrap-password", "bootstrap-next-1", bootstrapSession), "auth.local.admin_password")
	wantStatus(t, e.login(bootstrap.Email, "bootstrap-password"), http.StatusOK)
}

func TestChangeOwnPasswordNeedsBrowserSession(t *testing.T) {
	t.Parallel()
	e, _ := newPasswordEnv(t)
	user := mkLocalUser(t, e, "user@example.com", models.UserRoleMember, "current-password-1")
	token := apiToken(t, e.s, user, models.TokenScopeAll)
	req := httptest.NewRequest(http.MethodPut, "/api/v1/me/password", strings.NewReader(`{"current_password":"current-password-1","new_password":"next-password-22"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := doTest(e.s.app, req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("API token: status %d, want 401", resp.StatusCode)
	}
	wantStatus(t, e.changePassword("current-password-1", "next-password-22", nil), http.StatusUnauthorized)
}

func TestChangeOwnPasswordRateLimit(t *testing.T) {
	t.Parallel()
	e, _ := newPasswordEnv(t)
	const current = "current-password-1"
	user := mkLocalUser(t, e, "user@example.com", models.UserRoleMember, current)
	cookie := sessionCookie(t, e.db, user)

	// Five attempts per account per minute, as for local sign-in.
	for i := range 5 {
		wantStatus(t, e.changePassword(fmt.Sprintf("wrong-guess-%02d", i), "next-password-22", cookie), http.StatusBadRequest)
	}
	wantStatus(t, e.changePassword(current, "next-password-22", cookie), http.StatusTooManyRequests)
	wantStatus(t, e.login(user.Email, current), http.StatusOK)
}

// Password writes fail closed: without a stored event nothing changes.
func TestPasswordWritesFailClosedWithoutAudit(t *testing.T) {
	t.Parallel()
	e, _ := newPasswordEnv(t,
		withAuditStore(func(db *sqlite.DB) store.Store { return auditDownStore{Store: db} }),
		withAuditLogLines(),
	)
	member := mkLocalUser(t, e, "member@example.com", models.UserRoleMember, "current-password-1")
	memberSession, otherSession := sessionCookie(t, e.db, member), sessionCookie(t, e.db, member)

	wantStatus(t, e.setPassword(member.ID, "admin-reset-pass-1", e.cookie), http.StatusServiceUnavailable)
	wantStatus(t, e.changePassword("current-password-1", "self-change-pass-1", memberSession), http.StatusServiceUnavailable)
	wantStatus(t, e.do(http.MethodPost, "/api/v1/admin/users",
		`{"email":"new@example.com","full_name":"New User","password":"created-pass-1"}`, e.cookie), http.StatusServiceUnavailable)

	wantNoPasswordWrite(t, e, member)
	if !e.sessionAlive(memberSession) || !e.sessionAlive(otherSession) {
		t.Error("a write without a stored event ended sessions")
	}
	if _, err := e.db.GetUserByEmail(context.Background(), "new@example.com"); !models.IsNotFound(err) {
		t.Errorf("a create without a stored event left the user: %v", err)
	}
	if strings.Contains(e.logs.String(), `"stored":true`) {
		t.Errorf("a log line says stored true: %s", e.logs)
	}
}

// The create event of a user made with a password is stored in the same
// transaction, and the middleware does not store it twice.
func TestCreateWithPasswordStoresOneEvent(t *testing.T) {
	t.Parallel()
	e, _ := newPasswordEnv(t)
	wantStatus(t, e.do(http.MethodPost, "/api/v1/admin/users",
		`{"email":"new@example.com","full_name":"New User","password":"created-pass-1"}`, e.cookie), http.StatusCreated)
	ev := e.only()
	if ev.Action != "user.create" || ev.TargetLabel != "new@example.com" || detailOf(t, ev)["local_login"] != true {
		t.Errorf("create event %s %q %s", ev.Action, ev.TargetLabel, ev.Detail)
	}
}

func TestCreateWithPasswordRefusesBootstrapEmail(t *testing.T) {
	t.Parallel()
	// The bootstrap row does not exist yet, as before the first startup with
	// auth.local.admin_email set, so the duplicate check cannot catch it.
	e := newAuditRouteEnv(t, withConfig(func(cfg *config.Config) {
		cfg.Auth.Local.AdminEmail = bootstrapAdminEmail
		cfg.Auth.Local.AdminPassword = "bootstrap-password"
	}))
	wantRejected(t, e.do(http.MethodPost, "/api/v1/admin/users",
		`{"email":" BOOTSTRAP@example.com ","full_name":"Planted","role":"admin","password":"planted-pass-1"}`, e.cookie), "auth.local.admin_password")
	if _, err := e.db.GetUserByEmail(context.Background(), bootstrapAdminEmail); !models.IsNotFound(err) {
		t.Errorf("the bootstrap email was created: %v", err)
	}
}

// A current password longer than bcrypt's limit is wrong even when its first
// 72 bytes match, so bcrypt and the equality check cannot disagree.
func TestChangeOwnPasswordRefusesOverlongCurrent(t *testing.T) {
	t.Parallel()
	e, _ := newPasswordEnv(t)
	current := strings.Repeat("c", 72)
	user := mkLocalUser(t, e, "user@example.com", models.UserRoleMember, current)
	cookie := sessionCookie(t, e.db, user)
	wantRejected(t, e.changePassword(current+"x", "next-password-22", cookie), "Current password is incorrect")
	wantNoPasswordWrite(t, e, user)
}

// resetBeforeTxStore commits a password reset right before the next
// transaction, the way an admin reset would land between a sign-in's
// password check and its session insert.
type resetBeforeTxStore struct {
	store.Store
	mu  sync.Mutex
	pre func()
}

func (s *resetBeforeTxStore) arm(pre func()) {
	s.mu.Lock()
	s.pre = pre
	s.mu.Unlock()
}

func (s *resetBeforeTxStore) WithTx(ctx context.Context, fn func(store.StoreOps) error) error {
	s.mu.Lock()
	pre := s.pre
	s.pre = nil
	s.mu.Unlock()
	if pre != nil {
		pre()
	}
	return s.Store.WithTx(ctx, fn)
}

func TestLocalLoginRaceWithReset(t *testing.T) {
	t.Parallel()
	var racing *resetBeforeTxStore
	e, _ := newPasswordEnv(t, withAuditStore(func(db *sqlite.DB) store.Store {
		racing = &resetBeforeTxStore{Store: db}
		return racing
	}))
	user := mkLocalUser(t, e, "user@example.com", models.UserRoleMember, "old-password-12")
	newHash, err := auth.HashLocalPassword("new-password-34")
	if err != nil {
		t.Fatal(err)
	}
	racing.arm(func() {
		if err := e.db.SetUserPasswordHash(context.Background(), user.ID, newHash); err != nil {
			t.Error(err)
		}
		if err := e.db.DeleteUserSessions(context.Background(), user.ID); err != nil {
			t.Error(err)
		}
	})
	resp := e.login(user.Email, "old-password-12")
	wantStatus(t, resp, http.StatusUnauthorized)
	for _, c := range resp.cookies {
		if c.Name == sessionCookieName && c.Value != "" {
			t.Error("the refused sign-in set a session cookie")
		}
	}
	if n, err := e.db.CountUserSessions(context.Background(), user.ID); err != nil || n != 0 {
		t.Errorf("sessions after the refused sign-in: %d, %v", n, err)
	}
	wantStatus(t, e.login(user.Email, "new-password-34"), http.StatusOK)
}

// TestChangeOwnPasswordRechecksInsideTheTransaction: the handler checks the
// current password, the session and the bootstrap admin before it hashes the
// new password, and the transaction checks them again on the locked row. A
// change that commits in between is refused with the status that names it,
// and the new password is not stored.
func TestChangeOwnPasswordRechecksInsideTheTransaction(t *testing.T) {
	t.Parallel()
	const current, next = "current-password-1", "next-password-22"
	for _, tc := range []struct {
		name    string
		race    func(t *testing.T, e *auditRouteEnv, user, bootstrap *models.User, session *http.Cookie)
		status  int
		message string
	}{
		{"another change committed first", func(t *testing.T, e *auditRouteEnv, user, _ *models.User, _ *http.Cookie) {
			hash, err := auth.HashLocalPassword("other-password-33")
			if err != nil {
				t.Error(err)
			}
			if err := e.db.SetUserPasswordHash(context.Background(), user.ID, hash); err != nil {
				t.Error(err)
			}
		}, http.StatusConflict, core.ErrPasswordChangedConcurrently.Error()},
		{"the session ended", func(t *testing.T, e *auditRouteEnv, _, _ *models.User, session *http.Cookie) {
			if err := e.db.DeleteSession(context.Background(), models.SessionID(session.Value)); err != nil {
				t.Error(err)
			}
		}, http.StatusUnauthorized, "Your session ended"},
		{"the account became the bootstrap admin", func(t *testing.T, e *auditRouteEnv, user, bootstrap *models.User, _ *http.Cookie) {
			bootstrap.Email = "former-bootstrap@example.com"
			user.Email = bootstrapAdminEmail
			for _, u := range []*models.User{bootstrap, user} {
				if err := e.db.UpdateUser(context.Background(), u); err != nil {
					t.Error(err)
				}
			}
		}, http.StatusBadRequest, "auth.local.admin_password"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var racing *resetBeforeTxStore
			e, bootstrap := newPasswordEnv(t, withAuditStore(func(db *sqlite.DB) store.Store {
				racing = &resetBeforeTxStore{Store: db}
				return racing
			}))
			user := mkLocalUser(t, e, "user@example.com", models.UserRoleMember, current)
			session := sessionCookie(t, e.db, user)
			racing.arm(func() { tc.race(t, e, user, bootstrap, session) })

			resp := e.changePassword(current, next, session)
			wantStatus(t, resp, tc.status)
			if !strings.Contains(string(resp.body), tc.message) {
				t.Errorf("body %s, want %q", resp.body, tc.message)
			}
			stored, err := e.db.GetUser(context.Background(), user.ID)
			if err != nil {
				t.Fatal(err)
			}
			if auth.VerifyLocalPassword(stored.PasswordHash, next) {
				t.Error("the refused change stored the new password")
			}
		})
	}
}

// The status an admin picks is honoured when a password is set at creation:
// an inactive user with a password cannot sign in.
func TestCreateWithPasswordHonoursInactiveStatus(t *testing.T) {
	t.Parallel()
	e, _ := newPasswordEnv(t)
	wantStatus(t, e.do(http.MethodPost, "/api/v1/admin/users",
		`{"email":"dormant@example.com","full_name":"Dormant User","role":"member","status":"inactive","password":"dormant-pass-1"}`, e.cookie), http.StatusCreated)
	u, err := e.db.GetUserByEmail(context.Background(), "dormant@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if u.Status != models.UserStatusInactive || u.PasswordHash == "" {
		t.Errorf("created status %q, password set %v; want inactive with a password", u.Status, u.PasswordHash != "")
	}
	wantStatus(t, e.login("dormant@example.com", "dormant-pass-1"), http.StatusUnauthorized)
}

// auditTxDownStore fails audit inserts inside a transaction only, so the
// middleware can still store the failure event of the rolled-back write.
type auditTxDownStore struct{ store.Store }

func (s auditTxDownStore) WithTx(ctx context.Context, fn func(store.StoreOps) error) error {
	return s.Store.WithTx(ctx, func(tx store.StoreOps) error { return fn(auditDownOps{tx}) })
}

// The failure event of a rolled-back password write must not claim the
// effects of the write it describes.
func TestRolledBackPasswordWriteFailureEventHasNoDetail(t *testing.T) {
	t.Parallel()
	e, _ := newPasswordEnv(t, withAuditStore(func(db *sqlite.DB) store.Store { return auditTxDownStore{Store: db} }))
	member := mkLocalUser(t, e, "member@example.com", models.UserRoleMember, "current-password-1")
	memberSession := sessionCookie(t, e.db, member)

	wantStatus(t, e.setPassword(member.ID, "admin-reset-pass-1", e.cookie), http.StatusServiceUnavailable)
	wantStatus(t, e.changePassword("current-password-1", "self-change-pass-1", memberSession), http.StatusServiceUnavailable)
	wantStatus(t, e.do(http.MethodPost, "/api/v1/admin/users",
		`{"email":"new@example.com","full_name":"New User","password":"created-pass-1"}`, e.cookie), http.StatusServiceUnavailable)

	events := e.events()
	if len(events) != 3 {
		t.Fatalf("stored %d failure events, want 3", len(events))
	}
	for i := range events {
		ev := events[i]
		if ev.Outcome != models.AuditOutcomeFailure {
			t.Errorf("%s: outcome %s, want failure", ev.Action, ev.Outcome)
		}
		for _, claim := range []string{"sessions_revoked", "initial", "local_login"} {
			if strings.Contains(string(ev.Detail), claim) {
				t.Errorf("%s failure event claims %s: %s", ev.Action, claim, ev.Detail)
			}
		}
		if len(ev.Changes) != 0 && string(ev.Changes) != "null" && string(ev.Changes) != "{}" {
			t.Errorf("%s failure event has changes %s", ev.Action, ev.Changes)
		}
	}
}

// armedBusyStore answers every transaction with SQLite's busy error once armed.
type armedBusyStore struct {
	store.Store
	busy atomic.Bool
}

func (s *armedBusyStore) WithTx(ctx context.Context, fn func(store.StoreOps) error) error {
	if s.busy.Load() {
		return fmt.Errorf("begin transaction: %w: database is locked", models.ErrDatabaseBusy)
	}
	return s.Store.WithTx(ctx, fn)
}

// A write the database could not lock wrote nothing, so it answers 503 with
// Retry-After instead of a 500.
func TestPasswordWritesAnswerBusyWith503(t *testing.T) {
	t.Parallel()
	var busy *armedBusyStore
	e, _ := newPasswordEnv(t, withAuditStore(func(db *sqlite.DB) store.Store {
		busy = &armedBusyStore{Store: db}
		return busy
	}))
	member := mkLocalUser(t, e, "member@example.com", models.UserRoleMember, "current-password-1")
	memberSession := sessionCookie(t, e.db, member)
	busy.busy.Store(true)

	for name, resp := range map[string]auditResp{
		"login":  e.login(member.Email, "current-password-1"),
		"set":    e.setPassword(member.ID, "admin-reset-pass-1", e.cookie),
		"change": e.changePassword("current-password-1", "self-change-pass-1", memberSession),
		"create": e.do(http.MethodPost, "/api/v1/admin/users", `{"email":"new@example.com","full_name":"New User","password":"created-pass-1"}`, e.cookie),
	} {
		if resp.status != http.StatusServiceUnavailable || resp.header.Get("Retry-After") != "1" {
			t.Errorf("%s: status %d, Retry-After %q; want 503 with Retry-After 1: %s", name, resp.status, resp.header.Get("Retry-After"), resp.body)
		}
	}
	busy.busy.Store(false)
	wantNoPasswordWrite(t, e, member)
}
