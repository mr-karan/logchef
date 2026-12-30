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
	"POST /api/v1/admin/teams":                                                     true,
	"PUT /api/v1/teams/:teamID":                                                    true,
	"DELETE /api/v1/admin/teams/:teamID":                                           true,
	"POST /api/v1/teams/:teamID/members/":                                          true,
	"PUT /api/v1/teams/:teamID/members/:userID":                                    true,
	"DELETE /api/v1/teams/:teamID/members/:userID":                                 true,
	"POST /api/v1/teams/:teamID/sources/":                                          true,
	"DELETE /api/v1/teams/:teamID/sources/:sourceID":                               true,
	"POST /api/v1/admin/service-accounts/:userID/teams":                            true,
	"DELETE /api/v1/admin/service-accounts/:userID/teams/:teamID":                  true,
	"PUT /api/v1/admin/users/:userID":                                              true,
	"DELETE /api/v1/admin/users/:userID":                                           true,
	"POST /api/v1/admin/service-accounts":                                          true,
	"DELETE /api/v1/admin/service-accounts/:userID":                                true,
	"DELETE /api/v1/me/tokens/:tokenID":                                            true,
	"DELETE /api/v1/admin/service-accounts/:userID/tokens/:tokenID":                true,
	"POST /api/v1/collections/":                                                    true,
	"PUT /api/v1/collections/:collectionID":                                        true,
	"DELETE /api/v1/collections/:collectionID":                                     true,
	"POST /api/v1/collections/:collectionID/members":                               true,
	"PUT /api/v1/collections/:collectionID/members/:userID":                        true,
	"DELETE /api/v1/collections/:collectionID/members/:userID":                     true,
	"POST /api/v1/collections/:collectionID/teams":                                 true,
	"DELETE /api/v1/collections/:collectionID/teams/:teamID":                       true,
	"POST /api/v1/collections/:collectionID/items":                                 true,
	"PUT /api/v1/collections/:collectionID/items/:queryID":                         true,
	"DELETE /api/v1/collections/:collectionID/items/:queryID":                      true,
	"POST /api/v1/saved-queries/":                                                  true,
	"PUT /api/v1/saved-queries/:queryID":                                           true,
	"DELETE /api/v1/saved-queries/:queryID":                                        true,
	"POST /api/v1/teams/:teamID/sources/:sourceID/views":                           true,
	"PUT /api/v1/teams/:teamID/sources/:sourceID/views/:viewID":                    true,
	"DELETE /api/v1/teams/:teamID/sources/:sourceID/views/:viewID":                 true,
	"PUT /api/v1/teams/:teamID/sources/:sourceID/views/:viewID/default":            true,
	"DELETE /api/v1/teams/:teamID/sources/:sourceID/views/:viewID/default":         true,
	"POST /api/v1/teams/:teamID/sources/:sourceID/query-shares":                    true,
	"DELETE /api/v1/query-shares/:token":                                           true,
	"POST /api/v1/dashboards/":                                                     true,
	"PUT /api/v1/dashboards/:dashboardID":                                          true,
	"DELETE /api/v1/dashboards/:dashboardID":                                       true,
	"POST /api/v1/alerts/":                                                         true,
	"PUT /api/v1/alerts/:alertID":                                                  true,
	"DELETE /api/v1/alerts/:alertID":                                               true,
	"POST /api/v1/alerts/:alertID/resolve":                                         true,
	"POST /api/v1/alert-silences/":                                                 true,
	"PUT /api/v1/alert-silences/:silenceID":                                        true,
	"DELETE /api/v1/alert-silences/:silenceID":                                     true,
	"POST /api/v1/notification-destinations/":                                      true,
	"PUT /api/v1/notification-destinations/:destinationID":                         true,
	"DELETE /api/v1/notification-destinations/:destinationID":                      true,
	"POST /api/v1/reports/":                                                        true,
	"PUT /api/v1/reports/:reportID":                                                true,
	"DELETE /api/v1/reports/:reportID":                                             true,
	"POST /api/v1/reports/:reportID/pause":                                         true,
	"POST /api/v1/reports/:reportID/resume":                                        true,
	"POST /api/v1/reports/:reportID/claim":                                         true,
	"DELETE /api/v1/reports/:reportID/recipients/me":                               true,
	"POST /api/v1/admin/sources":                                                   true,
	"PUT /api/v1/admin/sources/:sourceID":                                          true,
	"DELETE /api/v1/admin/sources/:sourceID":                                       true,
	"POST /api/v1/oauth/requests/:requestID/decision":                              true,
	"DELETE /api/v1/me/connected-apps/:grantID":                                    true,
	"DELETE /api/v1/me/connected-apps/:grantID/writes":                             true,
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
	// auditErr is the failure of record. A core function may map the
	// transaction's error to one of its own, so done takes the audit
	// failure from here.
	auditErr error
}

// beginAuditedWrite starts the audited write of the request. status is the
// response status of a success. A target and detail staged before this call
// stay on a failure event; what is staged after it describes the write and
// leaves with a rollback.
func (s *Server) beginAuditedWrite(c fiber.Ctx, status int) *auditedWrite {
	st := auditStageFor(c)
	st.write, st.writeTarget, st.writeDetail = true, st.target, st.detail.Clone()
	return &auditedWrite{s: s, c: c, status: status}
}

// record inserts the event built from what the handler staged through tx.
// A request that staged auditNoChange inserts nothing, and so does a route
// that is neither mandatory nor named for a registered action, which has no
// event. Any other request that has no event to build, a mandatory route
// without an action included, fails with an *audit.Error.
func (w *auditedWrite) record(tx store.StoreOps) error {
	if err := sealReservation(w.c, tx); err != nil {
		return err
	}
	w.recorded = true
	st := auditStageFor(w.c)
	if st.skip {
		return nil
	}
	if _, named := audit.Lookup(w.c.Route().Name); !named && !mandatoryAuditRoute(w.c.Method(), w.c.Route().Path) {
		return nil
	}
	ev, ok := w.s.routeEvent(w.c, st, w.status)
	if !ok {
		w.auditErr = missingEvent(w.c, w.status)
		return w.auditErr
	}
	w.batch = w.s.audit.Batch(tx)
	if err := w.batch.Add(w.c.Context(), ev); err != nil {
		w.auditErr = err
		return err
	}
	return nil
}

// done ends the write with the transaction's error and returns that error,
// or the audit failure that caused it. After a commit it writes the log
// lines and tells the middleware the event is stored. After a rollback it
// drops what the write staged, so the failure event does not claim the
// change, and an audit failure makes the middleware answer 503.
func (w *auditedWrite) done(err error) error {
	st := auditStageFor(w.c)
	if err != nil {
		st.rollbackWrite()
		if w.auditErr != nil {
			err = w.auditErr
		}
		if audit.IsError(err) {
			st.auditErr = err
			w.s.log.Error("change rolled back: audit event not stored", "route", w.c.Route().Path, "method", w.c.Method(), "error", err)
		}
		return err
	}
	st.write = false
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
