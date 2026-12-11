package server

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/gofiber/fiber/v3"

	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/core/access"
	"github.com/mr-karan/logchef/internal/metrics"
	"github.com/mr-karan/logchef/pkg/models"
)

// failedSignInEventsPerMinute bounds the failed sign-in events that one
// process stores. The auth rate limiter is optional, so without this bound a
// credential-stuffing run would fill the table and push real events past
// audit.max_rows. Events above it go to the log line only.
const failedSignInEventsPerMinute = 600

// auditStageKey holds the *auditStage a handler fills for the audit
// middleware.
type auditStageKey struct{}

// auditStage is what a handler staged for its route's audit event.
type auditStage struct {
	action        audit.Action
	target        *audit.Target
	before, after *audit.Fields
	fields        bool
	detail        *audit.Fields
	actor         *audit.Actor
	outcome       models.AuditOutcome
	reason        string
	// skip says that the middleware records nothing: the handler stored the
	// event with the change, or the request changed nothing.
	skip bool
	// signInFailure puts the event under failedSignInEventsPerMinute.
	signInFailure bool
	// write is set while an auditedWrite runs, so a panic drops what the
	// rolled-back write staged. writeTarget and writeDetail are what was
	// staged before the write began: they describe the request, so a
	// failure event keeps them.
	write       bool
	writeTarget *audit.Target
	writeDetail *audit.Fields
	// auditErr is the audit failure that rolled the change back; the
	// middleware answers 503 unless auditAnswered says the handler did.
	auditErr      error
	auditAnswered bool
}

func stagedAudit(c fiber.Ctx) *auditStage {
	st, _ := c.Locals(auditStageKey{}).(*auditStage)
	return st
}

func auditStageFor(c fiber.Ctx) *auditStage {
	if st := stagedAudit(c); st != nil {
		return st
	}
	st := &auditStage{}
	c.Locals(auditStageKey{}, st)
	return st
}

// auditSet stages the target and its snapshots from the mutation. A nil
// before means a create, a nil after a delete.
func auditSet(c fiber.Ctx, target audit.Target, before, after *audit.Fields) {
	st := auditStageFor(c)
	st.target, st.before, st.after, st.fields = &target, before, after, true
}

// clearAuditFields drops the staged target and fields, for a change that
// rolled back after the handler staged them.
func clearAuditFields(c fiber.Ctx) {
	if st := stagedAudit(c); st != nil {
		st.target, st.before, st.after, st.fields = nil, nil, nil, false
	}
}

// rollbackWrite drops what a rolled-back auditedWrite staged and restores
// what the handler staged before it began.
func (st *auditStage) rollbackWrite() {
	st.target, st.before, st.after, st.fields = st.writeTarget, nil, nil, false
	st.detail, st.skip, st.write = st.writeDetail, false, false
}

// auditTarget stages the target without fields.
func auditTarget(c fiber.Ctx, target audit.Target) {
	auditStageFor(c).target = &target
}

// auditDetail adds one detail field.
func auditDetail(c fiber.Ctx, key string, value any) {
	st := auditStageFor(c)
	if st.detail == nil {
		st.detail = audit.NewFields()
	}
	st.detail.Set(key, value)
}

// auditAction replaces the route's action with another action of the same
// resource. Any other action is a bug in the handler.
func auditAction(c fiber.Ctx, action audit.Action) {
	route, ok := audit.Lookup(c.Route().Name)
	next, nextOK := audit.Lookup(string(action))
	if !ok || !nextOK || route.TargetType != next.TargetType {
		panic("audit: " + string(action) + " cannot replace the action of route " + c.Route().Name)
	}
	auditStageFor(c).action = action
}

// auditAuth stages the actor, the outcome and a fixed reason code for a
// route that runs without requireAuth.
func auditAuth(c fiber.Ctx, actor audit.Actor, outcome models.AuditOutcome, reason string) {
	st := auditStageFor(c)
	st.actor, st.outcome, st.reason = &actor, outcome, reason
}

// auditSession stages the user of a sign-in or a sign-out. The response
// status decides the outcome. method is local or oidc for a sign-in.
func auditSession(c fiber.Ctx, user *models.User, method string) {
	auditAuth(c, userActor(user, models.AuditAuthSession), "", "")
	auditTarget(c, audit.SessionUserTarget(&user.ID, user.Email))
	if method != "" {
		auditDetail(c, "method", method)
	}
}

// auditSessionFields stages the session that a sign-in created or a
// sign-out revoked.
func auditSessionFields(c fiber.Ctx, before, after *models.Session) {
	st := auditStageFor(c)
	st.before, st.after, st.fields = sessionFields(before), sessionFields(after), true
}

func sessionFields(s *models.Session) *audit.Fields {
	if s == nil {
		return nil
	}
	return audit.SessionFields(s)
}

// auditSignInFailure stages a failed sign-in. No user is known, so the actor
// is anonymous and its label is the attempted email, if any.
func auditSignInFailure(c fiber.Ctx, email, method, reason string) {
	auditAuth(c, audit.Actor{Type: models.AuditActorAnonymous, Label: email, AuthMethod: models.AuditAuthNone}, models.AuditOutcomeFailure, reason)
	auditTarget(c, audit.SessionUserTarget(nil, email))
	auditDetail(c, "method", method)
	auditStageFor(c).signInFailure = true
}

// withAuditRequest hands the request metadata to a handler that records its
// own events, such as the OAuth endpoints, through the request context.
func withAuditRequest(next fiber.Handler) fiber.Handler {
	return func(c fiber.Ctx) error {
		c.SetContext(audit.WithRequest(c.Context(), auditRequest(c)))
		return next(c)
	}
}

// auditRequest copies the request metadata of an event, so it outlives the
// request context that Fiber reuses.
func auditRequest(c fiber.Ctx) audit.Request {
	return audit.Request{
		IP:        strings.Clone(c.IP()),
		UserAgent: strings.Clone(c.Get(fiber.HeaderUserAgent)),
		Method:    strings.Clone(c.Method()),
		Route:     c.Route().Path,
	}
}

// userActor is the actor for a user who signed in with a session.
func userActor(user *models.User, method models.AuditAuthMethod) audit.Actor {
	a := audit.Actor{Type: models.AuditActorUser, ID: &user.ID, Label: user.Email, AuthMethod: method}
	if user.AccountType == models.UserAccountTypeService {
		a.Type = models.AuditActorServiceAccount
		if user.FullName != "" {
			a.Label = user.FullName
		}
	}
	return a
}

// requestActor builds the actor from what requireAuth stored. ok is false
// when the request carries no authenticated user.
func requestActor(c fiber.Ctx) (audit.Actor, bool) {
	p := principalFromLocals(c)
	if p.User == nil {
		return audit.Actor{}, false
	}
	switch p.Method {
	case access.AuthSession:
		return userActor(p.User, models.AuditAuthSession), true
	case access.AuthAPIToken:
		a := userActor(p.User, models.AuditAuthAPIToken)
		if token, ok := c.Locals("api_token").(*models.APIToken); ok && token != nil {
			a.CredentialID = strconv.Itoa(token.ID)
		}
		return a, true
	case access.AuthOAuth:
		method := models.AuditAuthOAuthAPI
		if strings.HasPrefix(c.Route().Path, MCPPath) {
			method = models.AuditAuthOAuthMCP
		}
		return oauthActor(p, method), true
	case access.AuthAssistant:
		return userActor(p.User, models.AuditAuthAssistant), true
	case access.AuthSystem, access.AuthReport:
	}
	return audit.Actor{}, false
}

// oauthActor is the actor for an OAuth access token's principal.
func oauthActor(p access.Principal, method models.AuditAuthMethod) audit.Actor {
	a := userActor(p.User, method)
	a.CredentialID, a.ClientID = strconv.Itoa(int(p.GrantID)), string(p.ClientID)
	return a
}

// responseStatus is the status the client receives. Fiber runs the error
// handler after the middleware chain unwinds, so a handler error has not set
// the response status yet.
func responseStatus(c fiber.Ctx, chainErr error) int {
	status := c.Response().StatusCode()
	if chainErr != nil {
		if e, ok := errors.AsType[*fiber.Error](chainErr); ok {
			status = e.Code
		} else if status == fiber.StatusOK {
			status = fiber.StatusInternalServerError
		}
	}
	return status
}

// auditMiddleware records one event for each request to a route whose name
// is a registered action. It records from a deferred function so that a
// panicking handler still records one failure before recoverMiddleware
// answers. A change that rolled back for its audit event answers 503.
func (s *Server) auditMiddleware(c fiber.Ctx) (err error) {
	defer func() {
		if p := recover(); p != nil {
			if st := stagedAudit(c); st != nil && st.write {
				st.rollbackWrite()
			}
			s.recordRouteEvent(c, fiber.StatusInternalServerError)
			panic(p)
		}
		if answerAuditFailure(c, stagedAudit(c)) {
			err = nil
		}
		s.recordRouteEvent(c, responseStatus(c, err))
	}()
	return c.Next()
}

func (s *Server) recordRouteEvent(c fiber.Ctx, status int) {
	st := stagedAudit(c)
	if st == nil {
		st = &auditStage{}
	}
	if st.skip {
		return
	}
	ev, ok := s.routeEvent(c, st, status)
	if !ok {
		return
	}
	if ev.Outcome == models.AuditOutcomeSuccess && mandatoryAuditRoute(c.Method(), c.Route().Path) {
		s.reportMissingAuditEvent(c, status)
		return
	}
	if st.signInFailure && !s.signInFailureAudit.Allow("sign_in") {
		s.audit.RecordLimited(c.Context(), ev)
		return
	}
	s.audit.Record(c.Context(), ev)
}

// addRouteEvent adds the route's event, built from what the handler staged,
// to a batch that inserts it in the transaction of the change. The handler
// must call Publish after the transaction commits, and then
// markAuditRecorded.
func (s *Server) addRouteEvent(ctx context.Context, c fiber.Ctx, b *audit.Batch, status int) error {
	ev, err := s.stagedRouteEvent(c, status)
	if err != nil {
		return err
	}
	return b.Add(ctx, ev)
}

// recordRouteEventOrFail stores the route's event before the action it
// describes runs, for an action that must not happen without a stored event.
// On success the middleware records nothing more.
func (s *Server) recordRouteEventOrFail(c fiber.Ctx, status int) error {
	ev, err := s.stagedRouteEvent(c, status)
	if err != nil {
		return err
	}
	if err := s.audit.RecordOrFail(c.Context(), ev); err != nil {
		return err
	}
	markAuditRecorded(c)
	return nil
}

func (s *Server) stagedRouteEvent(c fiber.Ctx, status int) (audit.Event, error) {
	st := stagedAudit(c)
	if st == nil {
		st = &auditStage{}
	}
	ev, ok := s.routeEvent(c, st, status)
	if !ok {
		return audit.Event{}, missingEvent(c, status)
	}
	return ev, nil
}

// missingEvent is the audit failure of a route that must store an event and
// has none to store, such as a request with no actor.
func missingEvent(c fiber.Ctx, status int) error {
	return &audit.Error{Action: audit.Action(c.Route().Name), Err: errors.New("route " + c.Route().Name + " has no event for status " + strconv.Itoa(status))}
}

// markAuditRecorded tells the middleware that the handler stored the event.
func markAuditRecorded(c fiber.Ctx) {
	auditStageFor(c).skip = true
}

// auditNoChange tells the middleware that the request changed nothing, such
// as removing a member who is not one, so it records no event.
func auditNoChange(c fiber.Ctx) {
	auditStageFor(c).skip = true
}

// routeEvent builds the event of the request's route. ok is false when the
// route records nothing: no registered action, a 4xx status, or no actor.
func (s *Server) routeEvent(c fiber.Ctx, st *auditStage, status int) (ev audit.Event, ok bool) {
	spec, ok := audit.Lookup(c.Route().Name)
	if !ok {
		return audit.Event{}, false
	}

	outcome, reason := st.outcome, st.reason
	switch {
	case outcome != "":
	case status < fiber.StatusBadRequest:
		outcome = models.AuditOutcomeSuccess
	case status >= fiber.StatusInternalServerError:
		outcome = models.AuditOutcomeFailure
	default:
		return audit.Event{}, false
	}
	if outcome == models.AuditOutcomeFailure && reason == "" {
		reason = "internal_error"
	}

	var actor audit.Actor
	if st.actor != nil {
		actor = *st.actor
	} else if a, ok := requestActor(c); ok {
		actor = a
	} else {
		return audit.Event{}, false
	}

	action := spec.Action
	if st.action != "" {
		action = st.action
		spec, _ = audit.Lookup(string(action))
	}

	detail := st.detail
	var target audit.Target
	if st.target != nil {
		target = *st.target
	} else {
		target = routeTarget(c, spec.TargetType)
	}
	unstaged := st.target == nil || (spec.Staged && !st.fields)
	if unstaged && outcome == models.AuditOutcomeSuccess {
		metrics.RecordAuditUnstaged()
		if detail == nil {
			detail = audit.NewFields()
		}
		detail.Set("unstaged", true)
	}
	s.attachOAuthClientDetail(actor, &detail)

	return audit.Event{
		Action:  action,
		Outcome: outcome,
		Reason:  reason,
		Actor:   actor,
		Target:  target,
		Request: audit.Request{
			IP:        c.IP(),
			UserAgent: c.Get(fiber.HeaderUserAgent),
			Method:    c.Method(),
			Route:     c.Route().Path,
			Status:    status,
		},
		Before: st.before,
		After:  st.after,
		Detail: detail,
	}, true
}

// attachOAuthClientDetail records the OAuth client's display name (and
// client_kind for dynamically registered clients) in detail so the Audit Log
// UI and CLI can render "via <client> sign-in" even if a client is later
// removed from config.
func (s *Server) attachOAuthClientDetail(actor audit.Actor, detail **audit.Fields) {
	if (actor.AuthMethod != models.AuditAuthOAuthAPI && actor.AuthMethod != models.AuditAuthOAuthMCP) || actor.ClientID == "" || s.oauth == nil {
		return
	}
	info := s.oauth.ClientInfo(models.OAuthClientID(actor.ClientID))
	if *detail == nil {
		*detail = audit.NewFields()
	} else {
		*detail = (*detail).Clone()
	}
	if info.Name != "" {
		(*detail).Set("client_name", info.Name)
	}
	if info.IsDynamic() {
		(*detail).Set("client_kind", string(info.Kind))
	}
}

// routeTarget builds a target from the route parameters when the handler
// staged none: the last parameter is the ID, and teamID and sourceID fill
// their envelope fields.
func routeTarget(c fiber.Ctx, targetType string) audit.Target {
	t := audit.Target{Type: targetType}
	if id, err := strconv.Atoi(c.Params("teamID")); err == nil {
		teamID := models.TeamID(id)
		t.TeamID = &teamID
	}
	if id, err := strconv.Atoi(c.Params("sourceID")); err == nil {
		sourceID := models.SourceID(id)
		t.SourceID = &sourceID
	}
	if names := c.Route().Params; len(names) > 0 {
		last := names[len(names)-1]
		t.ID = c.Params(last)
		if last == "token" {
			t.ID = models.RedactShareToken(t.ID)
		}
	}
	return t
}
