package server

import (
	"github.com/gofiber/fiber/v3"

	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/metrics"
	"github.com/mr-karan/logchef/internal/store"
)

// msgAuditUnavailable answers a change that rolled back because its audit
// event could not be stored.
const msgAuditUnavailable = "Audit log unavailable: the change was not saved"

// mandatoryAuditRoutes lists the routes whose success event is stored in the
// transaction of the change, so the change rolls back without it. Each
// handler runs its write through auditedTx or an auditedWrite hook; the
// middleware records no success event for these routes. Keys are
// "METHOD path".
var mandatoryAuditRoutes = map[string]bool{
	"POST /api/v1/admin/users":                                                     true,
	"POST /api/v1/admin/users/:userID/password":                                    true,
	"PUT /api/v1/me/password":                                                      true,
	"POST /api/v1/me/tokens":                                                       true,
	"POST /api/v1/admin/service-accounts/:userID/tokens":                           true,
	"PUT /api/v1/admin/settings/:key":                                              true,
	"DELETE /api/v1/admin/settings/:key":                                           true,
	"PUT /api/v1/admin/sources/:sourceID/advisor/schedule":                         true,
	"PUT /api/v1/admin/sources/:sourceID/advisor/findings/:findingID/dismissal":    true,
	"DELETE /api/v1/admin/sources/:sourceID/advisor/findings/:findingID/dismissal": true,
}

func mandatoryAuditRoute(method, path string) bool {
	return mandatoryAuditRoutes[method+" "+path]
}

// auditedWrite stores a route's success event in the transaction of the
// change it describes. Call record as the last step inside the transaction
// and pass the transaction's error to done.
type auditedWrite struct {
	s        *Server
	c        fiber.Ctx
	status   int
	batch    *audit.Batch
	recorded bool
	// requestTarget and requestDetail are what the handler staged before
	// the write began. They describe the request, not the write, so a
	// failure event keeps them.
	requestTarget *audit.Target
	requestDetail *audit.Fields
}

// beginAuditedWrite starts the audited write of the request. status is the
// response status of a success. A target and detail staged before this call
// stay on a failure event; what is staged after it describes the write and
// leaves with a rollback.
func (s *Server) beginAuditedWrite(c fiber.Ctx, status int) *auditedWrite {
	st := auditStageFor(c)
	st.write = true
	return &auditedWrite{s: s, c: c, status: status, requestTarget: st.target, requestDetail: st.detail.Clone()}
}

// record inserts the event built from what the handler staged through tx.
// A request that staged auditNoChange inserts nothing.
func (w *auditedWrite) record(tx store.AuditStore) error {
	w.recorded = true
	if st := stagedAudit(w.c); st != nil && st.skip {
		return nil
	}
	w.batch = w.s.audit.Batch(tx)
	return w.s.addRouteEvent(w.c.Context(), w.c, w.batch, w.status)
}

// done ends the write with the transaction's error and returns that error.
// After a commit it writes the log lines and tells the middleware the event
// is stored. After a rollback it drops what the handler staged, so the
// failure event does not claim the change, and an audit failure makes the
// middleware answer 503.
func (w *auditedWrite) done(err error) error {
	st := auditStageFor(w.c)
	st.write = false
	if err != nil {
		clearAuditStage(w.c)
		st.target, st.detail, st.skip = w.requestTarget, w.requestDetail, false
		if audit.IsError(err) {
			st.auditErr = err
			w.s.log.Error("change rolled back: audit event not stored", "route", w.c.Route().Path, "method", w.c.Method(), "error", err)
		}
		return err
	}
	if !w.recorded {
		return nil
	}
	if w.batch != nil {
		w.batch.Publish(w.c.Context())
	}
	markAuditRecorded(w.c)
	return nil
}

// auditedTx runs fn and the route's success event in one transaction. fn
// stages the event from what it wrote.
func (s *Server) auditedTx(c fiber.Ctx, status int, fn func(tx store.StoreOps) error) error {
	w := s.beginAuditedWrite(c, status)
	return w.done(s.store.WithTx(c.Context(), func(tx store.StoreOps) error {
		if err := fn(tx); err != nil {
			return err
		}
		return w.record(tx)
	}))
}

// sendAuditFailure answers a change that rolled back for its audit event
// with a route's own message.
func sendAuditFailure(c fiber.Ctx, msg string) error {
	auditStageFor(c).auditAnswered = true
	return SendError(c, fiber.StatusServiceUnavailable, msg)
}

// answerAuditFailure replaces the response of a request whose change rolled
// back for its audit event with a 503, unless the handler already answered
// with sendAuditFailure. A busy database under the audit insert still
// answers this 503, without Retry-After. It reports whether it answered.
func answerAuditFailure(c fiber.Ctx, st *auditStage) bool {
	if st == nil || st.auditErr == nil {
		return false
	}
	if st.auditAnswered {
		return true
	}
	c.Response().Header.Del(fiber.HeaderRetryAfter)
	_ = SendError(c, fiber.StatusServiceUnavailable, msgAuditUnavailable)
	return true
}

// reportMissingAuditEvent logs a success on a mandatory route whose handler
// stored no event in its transaction. The middleware does not store one
// after the fact: that event would not prove the change.
func (s *Server) reportMissingAuditEvent(c fiber.Ctx, status int) {
	metrics.RecordAuditInvariantViolation()
	s.log.Error("audit invariant violation: mandatory route succeeded without a stored event",
		"method", c.Method(), "route", c.Route().Path, "status", status)
}
