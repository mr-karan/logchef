package server

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/core"
	"github.com/mr-karan/logchef/internal/core/access"
	"github.com/mr-karan/logchef/internal/datasource"
	"github.com/mr-karan/logchef/internal/metrics"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"

	"github.com/gofiber/fiber/v3"
)

// TestAlertTimeout is the maximum time to wait for an ad-hoc "test alert
// query" run against the configured datasource before aborting. This is
// separate from the 90s deadline the scheduled alert evaluator applies to
// EvaluateAlert.
const TestAlertTimeout = 30 * time.Second

// requireAlertsEnabled is route-group middleware that short-circuits with 503
// when the alerts subsystem is disabled in config, and otherwise passes the
// request through. The flag is read from the config snapshot at request time;
// toggling alerts.enabled requires a server restart. Mounted once on the
// /alerts group so every alert endpoint is gated in a single place rather than
// each handler re-checking the flag.
func (s *Server) requireAlertsEnabled(c fiber.Ctx) error {
	if !s.config.Alerts.Enabled {
		return SendErrorWithType(c, http.StatusServiceUnavailable,
			"Alerting is disabled on this server. Set alerts.enabled = true (or LOGCHEF_ALERTS__ENABLED=true) and restart to enable.",
			models.GeneralErrorType)
	}
	return c.Next()
}

func parseAlertID(c fiber.Ctx) (models.AlertID, error) {
	id, err := parsePositiveIntParam(c, "alertID")
	return models.AlertID(id), err
}

// loadAlertWithVisibility fetches an alert and verifies the caller has source
// access via any team. On failure it writes the error response and returns
// false; the caller must then return nil.
func (s *Server) loadAlertWithVisibility(c fiber.Ctx) (*models.Alert, bool) {
	user := currentUser(c)
	if user == nil {
		s.sendLoadFailure(c, fiber.StatusUnauthorized, "Authentication context missing", models.AuthenticationErrorType)
		return nil, false
	}

	alertID, err := parseAlertID(c)
	if err != nil {
		s.sendLoadFailure(c, fiber.StatusBadRequest, err.Error(), models.ValidationErrorType)
		return nil, false
	}

	alert, err := core.GetAlertForPrincipal(c.Context(), s.store, s.log, principalFromLocals(c), alertID)
	if err != nil {
		if errors.Is(err, core.ErrAlertNotFound) {
			s.sendLoadFailure(c, fiber.StatusNotFound, "Alert not found", models.NotFoundErrorType)
			return nil, false
		}
		if errors.Is(err, core.ErrAccessCheck) {
			s.log.Error("failed to check source access for alert", "error", err, "user_id", user.ID, "alert_id", alertID)
			s.sendLoadFailure(c, fiber.StatusInternalServerError, "Failed to verify access", models.GeneralErrorType)
			return nil, false
		}
		s.log.Error("failed to load alert", "error", err, "alert_id", alertID)
		s.sendLoadFailure(c, fiber.StatusInternalServerError, "Failed to load alert", models.GeneralErrorType)
		return nil, false
	}

	return alert, true
}

// handleListAlerts lists alerts the caller can see. Optional ?source_id filter.
func (s *Server) handleListAlerts(c fiber.Ctx) error {
	user := currentUser(c)

	if sourceParam := c.Query("source_id"); sourceParam != "" {
		sourceID, err := core.ParseSourceID(sourceParam)
		if err != nil {
			return SendErrorWithType(c, fiber.StatusBadRequest, "Invalid source_id parameter", models.ValidationErrorType)
		}
		alerts, err := core.ListAlertsBySourceForPrincipal(c.Context(), s.store, principalFromLocals(c), sourceID)
		if err != nil {
			if errors.Is(err, core.ErrSourceAccessDenied) {
				return SendErrorWithType(c, fiber.StatusForbidden, "No team you belong to has access to this source", models.AuthorizationErrorType)
			}
			if errors.Is(err, core.ErrAccessCheck) {
				return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to verify access", models.GeneralErrorType)
			}
			return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to list alerts", models.GeneralErrorType)
		}
		return SendSuccess(c, fiber.StatusOK, alerts)
	}

	alerts, err := core.ListAlertsForUser(c.Context(), s.store, user.ID)
	if err != nil {
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to list alerts", models.GeneralErrorType)
	}
	return SendSuccess(c, fiber.StatusOK, alerts)
}

type alertDryRunResponse struct {
	DryRun         bool          `json:"dry_run"`
	Alert          *models.Alert `json:"alert"`
	GroupByChanged bool          `json:"group_by_changed"`
}

func (s *Server) sendCreateAlertError(c fiber.Ctx, sourceID models.SourceID, err error) error {
	if errors.Is(err, core.ErrInvalidAlertConfiguration) {
		return SendErrorWithType(c, fiber.StatusBadRequest, err.Error(), models.ValidationErrorType)
	}
	if errors.Is(err, core.ErrOutboundApprovalRequired) {
		return SendErrorWithType(c, fiber.StatusForbidden, err.Error(), models.OutboundApprovalRequiredErrorType)
	}
	if errors.Is(err, core.ErrDestinationForbidden) {
		return SendErrorWithType(c, fiber.StatusForbidden, err.Error(), models.AuthorizationErrorType)
	}
	s.log.Error("failed to create alert", "source_id", sourceID, "error", err)
	return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to create alert", models.GeneralErrorType)
}

func (s *Server) sendUpdateAlertError(c fiber.Ctx, alertID models.AlertID, err error) error {
	switch {
	case errors.Is(err, core.ErrInvalidAlertConfiguration):
		return SendErrorWithType(c, fiber.StatusBadRequest, err.Error(), models.ValidationErrorType)
	case errors.Is(err, core.ErrOutboundApprovalRequired):
		return SendErrorWithType(c, fiber.StatusForbidden, err.Error(), models.OutboundApprovalRequiredErrorType)
	case errors.Is(err, core.ErrDestinationForbidden):
		return SendErrorWithType(c, fiber.StatusForbidden, err.Error(), models.AuthorizationErrorType)
	case errors.Is(err, core.ErrAlertNotFound):
		return SendErrorWithType(c, fiber.StatusNotFound, "Alert not found", models.NotFoundErrorType)
	default:
		s.log.Error("failed to update alert", "alert_id", alertID, "error", err)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to update alert", models.GeneralErrorType)
	}
}

// bindCreateAlertRequest parses and authorizes a create or create-preview alert
// request. On failure it writes the error response and returns ok == false.
func (s *Server) bindCreateAlertRequest(c fiber.Ctx) (*models.CreateAlertRequest, bool) {
	user := currentUser(c)

	if key := legacyAlertTargetKey(c.Body()); key != "" {
		_ = sendLegacyAlertTargetError(c, key)
		return nil, false
	}
	var req models.CreateAlertRequest
	if err := c.Bind().Body(&req); err != nil {
		_ = SendErrorWithType(c, fiber.StatusBadRequest, "Invalid request body", models.ValidationErrorType)
		return nil, false
	}

	if req.SourceID == 0 {
		_ = SendErrorWithType(c, fiber.StatusBadRequest, "source_id is required", models.ValidationErrorType)
		return nil, false
	}
	if req.LookbackSeconds <= 0 {
		req.LookbackSeconds = int(s.config.Alerts.DefaultLookback.Seconds())
	}

	hasAccess, err := s.store.UserHasSourceAccess(c.Context(), user.ID, req.SourceID)
	if err != nil {
		_ = SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to verify access", models.GeneralErrorType)
		return nil, false
	}
	if !hasAccess {
		_ = SendErrorWithType(c, fiber.StatusForbidden, "No team you belong to has access to this source", models.AuthorizationErrorType)
		return nil, false
	}

	return &req, true
}

// handleCreateAlert creates a new alert against the source in the request body.
// The caller must have source access; the resulting alert is owned by the caller.
func (s *Server) handleCreateAlert(c fiber.Ctx) error {
	req, ok := s.bindCreateAlertRequest(c)
	if !ok {
		return nil
	}
	p := principalFromLocals(c)

	w := s.beginAuditedWrite(c, fiber.StatusCreated)
	alert, err := core.CreateAlertForPrincipal(c.Context(), s.store, s.datasources, s.log, req.SourceID, p, req, func(tx store.StoreOps, alert *models.Alert) error {
		auditSet(c, audit.AlertTarget(alert), nil, audit.AlertFields(alert))
		return w.record(tx)
	})
	if err := w.done(err); err != nil {
		return s.sendCreateAlertError(c, req.SourceID, err)
	}
	return SendSuccess(c, fiber.StatusCreated, alert)
}

// handlePreviewCreateAlert runs the create validation, normalization and
// destination checks without storing the rule or recording an audit event.
func (s *Server) handlePreviewCreateAlert(c fiber.Ctx) error {
	req, ok := s.bindCreateAlertRequest(c)
	if !ok {
		return nil
	}
	p := principalFromLocals(c)

	alert, err := core.PreviewCreateAlertForPrincipal(c.Context(), s.store, s.datasources, s.log, req.SourceID, p, req)
	if err != nil {
		return s.sendCreateAlertError(c, req.SourceID, err)
	}
	return SendSuccess(c, fiber.StatusOK, alertDryRunResponse{
		DryRun:         true,
		Alert:          alert,
		GroupByChanged: false,
	})
}

// handleGetAlert returns a single alert.
func (s *Server) handleGetAlert(c fiber.Ctx) error {
	alert, ok := s.loadAlertWithVisibility(c)
	if !ok {
		return nil
	}
	if err := core.AttachAlertInstanceCounts(c.Context(), s.store, []*models.Alert{alert}); err != nil {
		s.log.Error("failed to count alert instances", "alert_id", alert.ID, "error", err)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to load alert", models.GeneralErrorType)
	}
	return SendSuccess(c, fiber.StatusOK, alert)
}

// handleListAlertInstances returns the alert's groups, firing first.
func (s *Server) handleListAlertInstances(c fiber.Ctx) error {
	alert, ok := s.loadAlertWithVisibility(c)
	if !ok {
		return nil
	}
	instances, err := core.ListAlertInstances(c.Context(), s.store, alert.ID)
	if err != nil {
		s.log.Error("failed to list alert instances", "alert_id", alert.ID, "error", err)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to list alert instances", models.GeneralErrorType)
	}
	return SendSuccess(c, fiber.StatusOK, instances)
}

// bindUpdateAlertRequest loads the alert, verifies edit permissions, and parses
// the patch body for update and update-preview handlers.
func (s *Server) bindUpdateAlertRequest(c fiber.Ctx) (*models.Alert, *models.UpdateAlertRequest, bool) {
	alert, ok := s.loadAlertWithVisibility(c)
	if !ok {
		return nil, nil, false
	}
	if !core.UserCanEditAlert(alert, principalFromLocals(c)) {
		_ = SendErrorWithType(c, fiber.StatusForbidden, "Only the creator or a global admin can edit this alert", models.AuthorizationErrorType)
		return nil, nil, false
	}

	if key := legacyAlertTargetKey(c.Body()); key != "" {
		_ = sendLegacyAlertTargetError(c, key)
		return nil, nil, false
	}
	var req models.UpdateAlertRequest
	if err := c.Bind().Body(&req); err != nil {
		_ = SendErrorWithType(c, fiber.StatusBadRequest, "Invalid request body", models.ValidationErrorType)
		return nil, nil, false
	}
	return alert, &req, true
}

// handleUpdateAlert updates an alert. Allowed only for the creator or a global admin.
func (s *Server) handleUpdateAlert(c fiber.Ctx) error {
	alert, req, ok := s.bindUpdateAlertRequest(c)
	if !ok {
		return nil
	}
	p := principalFromLocals(c)

	w := s.beginAuditedWrite(c, fiber.StatusOK)
	_, updated, updateErr := core.UpdateAlertForPrincipal(c.Context(), s.store, s.datasources, s.log, p, alert.ID, req, func(tx store.StoreOps, before, updated *models.Alert) error {
		auditSet(c, audit.AlertTarget(updated), audit.AlertFields(before), audit.AlertFields(updated))
		return w.record(tx)
	})
	if updateErr := w.done(updateErr); updateErr != nil {
		return s.sendUpdateAlertError(c, alert.ID, updateErr)
	}
	return SendSuccess(c, fiber.StatusOK, updated)
}

// handlePreviewUpdateAlert runs update validation, normalization, regrouping
// projection and destination checks without writing or recording an audit event.
func (s *Server) handlePreviewUpdateAlert(c fiber.Ctx) error {
	alert, req, ok := s.bindUpdateAlertRequest(c)
	if !ok {
		return nil
	}
	p := principalFromLocals(c)

	updated, groupByChanged, updateErr := core.PreviewUpdateAlertForPrincipal(c.Context(), s.store, s.datasources, s.log, p, alert.ID, req)
	if updateErr != nil {
		return s.sendUpdateAlertError(c, alert.ID, updateErr)
	}
	return SendSuccess(c, fiber.StatusOK, alertDryRunResponse{
		DryRun:         true,
		Alert:          updated,
		GroupByChanged: groupByChanged,
	})
}

// handleDeleteAlert removes an alert (creator + global admin only).
func (s *Server) handleDeleteAlert(c fiber.Ctx) error {
	alert, ok := s.loadAlertWithVisibility(c)
	if !ok {
		return nil
	}
	if !core.UserCanEditAlert(alert, principalFromLocals(c)) {
		return SendErrorWithType(c, fiber.StatusForbidden, "Only the creator or a global admin can delete this alert", models.AuthorizationErrorType)
	}

	w := s.beginAuditedWrite(c, fiber.StatusOK)
	_, delErr := core.DeleteAlert(c.Context(), s.store, s.log, alert.ID, func(tx store.StoreOps, deleted *models.Alert) error {
		auditSet(c, audit.AlertTarget(deleted), audit.AlertFields(deleted), nil)
		return w.record(tx)
	})
	if delErr := w.done(delErr); delErr != nil {
		if errors.Is(delErr, core.ErrAlertNotFound) {
			return SendErrorWithType(c, fiber.StatusNotFound, "Alert not found", models.NotFoundErrorType)
		}
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to delete alert", models.GeneralErrorType)
	}
	return SendSuccess(c, fiber.StatusOK, fiber.Map{"message": "Alert deleted"})
}

// handleResolveAlert manually resolves one group, named by group_key, or every
// group of the alert.
func (s *Server) handleResolveAlert(c fiber.Ctx) error {
	alert, ok := s.loadAlertWithVisibility(c)
	if !ok {
		return nil
	}
	if !core.UserCanEditAlert(alert, principalFromLocals(c)) {
		return SendErrorWithType(c, fiber.StatusForbidden, "Only the creator or a global admin can resolve this alert", models.AuthorizationErrorType)
	}

	var req models.ResolveAlertRequest
	if err := c.Bind().Body(&req); err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, "Invalid request body", models.ValidationErrorType)
	}

	w := s.beginAuditedWrite(c, fiber.StatusOK)
	record := func(tx store.StoreOps) error {
		auditTarget(c, audit.AlertTarget(alert))
		if req.GroupKey != nil {
			auditDetail(c, "group_key", *req.GroupKey)
		}
		return w.record(tx)
	}
	if s.alertsManager != nil {
		if err := w.done(s.alertsManager.ManualResolve(c.Context(), alert.ID, req.GroupKey, strings.TrimSpace(req.Message), record)); err != nil {
			if models.IsNotFound(err) {
				return SendErrorWithType(c, fiber.StatusNotFound, "Alert is not active", models.NotFoundErrorType)
			}
			s.log.Error("failed to manually resolve alert", "alert_id", alert.ID, "error", err)
			return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to resolve alert", models.GeneralErrorType)
		}
	} else {
		err := w.done(s.store.WithTx(c.Context(), func(tx store.StoreOps) error {
			if err := core.ResolveAlert(c.Context(), tx, s.log, alert.ID, req.GroupKey, strings.TrimSpace(req.Message)); err != nil {
				return err
			}
			return record(tx)
		}))
		if err != nil {
			if errors.Is(err, core.ErrAlertNotFound) {
				return SendErrorWithType(c, fiber.StatusNotFound, "Alert is not active", models.NotFoundErrorType)
			}
			return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to resolve alert", models.GeneralErrorType)
		}
	}
	return SendSuccess(c, fiber.StatusOK, fiber.Map{"message": "Alert resolved"})
}

// handleListAlertHistory returns recent history entries for an alert.
func (s *Server) handleListAlertHistory(c fiber.Ctx) error {
	alert, ok := s.loadAlertWithVisibility(c)
	if !ok {
		return nil
	}

	limit := s.config.Alerts.HistoryLimit
	if limit <= 0 {
		limit = models.DefaultAlertHistoryLimit
	}
	if limitStr := c.Query("limit"); limitStr != "" {
		if parsed, err := strconv.Atoi(limitStr); err == nil && parsed > 0 {
			if parsed < limit {
				limit = parsed
			}
		}
	}

	history, err := core.ListAlertHistory(c.Context(), s.store, alert.ID, models.AlertHistoryFilter{Limit: limit})
	if err != nil {
		s.log.Error("failed to list alert history", "alert_id", alert.ID, "error", err)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to list alert history", models.GeneralErrorType)
	}
	return SendSuccess(c, fiber.StatusOK, history)
}

// handleTestAlertQuery executes a test query against the source in the request body.
func (s *Server) handleTestAlertQuery(c fiber.Ctx) error {
	var req struct {
		SourceID models.SourceID `json:"source_id"`
		models.TestAlertQueryRequest
	}
	if err := c.Bind().Body(&req); err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, "Invalid request body", models.ValidationErrorType)
	}
	if req.SourceID == 0 {
		return SendErrorWithType(c, fiber.StatusBadRequest, "source_id is required", models.ValidationErrorType)
	}
	if req.LookbackSeconds <= 0 {
		req.LookbackSeconds = int(s.config.Alerts.DefaultLookback.Seconds())
	}

	// Bound by TestAlertTimeout so a slow/misbehaving datasource can't hang
	// the request indefinitely.
	ctx, cancel := context.WithTimeout(c.Context(), TestAlertTimeout)
	defer cancel()

	p := principalFromLocals(c)
	result, err := core.TestAlertQueryForPrincipal(ctx, s.store, s.datasources, p, req.SourceID, &req.TestAlertQueryRequest)
	if err != nil {
		// The source check runs before the query, so its errors are mapped
		// before the timeout checks, exactly as when the handler did it.
		if errors.Is(err, core.ErrSourceAccessDenied) {
			return SendErrorWithType(c, fiber.StatusForbidden, "No team you belong to has access to this source", models.AuthorizationErrorType)
		}
		if errors.Is(err, core.ErrAccessCheck) {
			return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to verify access", models.GeneralErrorType)
		}
		if errors.Is(err, access.ErrInsufficientScope) {
			return s.sendInsufficientScope(c, p.User, err)
		}
		if errors.Is(err, core.ErrInvalidAlertConfiguration) {
			return SendErrorWithType(c, fiber.StatusBadRequest, err.Error(), models.ValidationErrorType)
		}
		return s.sendQueryError(c, req.SourceID, err, "Failed to test alert query", "Alert evaluation")
	}

	return SendSuccess(c, fiber.StatusOK, result)
}

// BacktestTimeout bounds one backtest. A replay that reaches it returns what
// it evaluated so far, marked partial.
const BacktestTimeout = 60 * time.Second

// handleBacktestAlert replays an unsaved rule over a past range. It writes no
// alert state and sends nothing.
func (s *Server) handleBacktestAlert(c fiber.Ctx) error {
	user := currentUser(c)
	if user == nil {
		return sendMissingUser(c)
	}
	var req struct {
		SourceID models.SourceID `json:"source_id"`
		models.BacktestAlertRequest
	}
	if err := c.Bind().Body(&req); err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, "Invalid request body", models.ValidationErrorType)
	}
	if req.SourceID == 0 {
		return SendErrorWithType(c, fiber.StatusBadRequest, "source_id is required", models.ValidationErrorType)
	}
	if req.LookbackSeconds <= 0 {
		req.LookbackSeconds = int(s.config.Alerts.DefaultLookback.Seconds())
	}

	ctx, cancel := context.WithTimeout(c.Context(), BacktestTimeout)
	defer cancel()
	maxPerUser, maxGlobal := s.admissionLimits(QueryClassBacktest)
	queryID, err := queryTracker.StartQuery(QueryClassBacktest, user.ID, req.SourceID, 0, req.Query, cancel, maxPerUser, maxGlobal)
	if err != nil {
		if _, ok := errors.AsType[*QueryAdmissionError](err); ok {
			metrics.RecordAlertBacktest("busy")
			return SendErrorWithType(c, fiber.StatusTooManyRequests, "A backtest is already running", models.ValidationErrorType)
		}
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to track query", models.GeneralErrorType)
	}
	defer queryTracker.RemoveQuery(queryID)

	p := principalFromLocals(c)
	result, err := core.BacktestAlertForPrincipal(ctx, s.store, s.datasources, p, req.SourceID, &req.BacktestAlertRequest)
	if err != nil {
		return s.sendBacktestError(c, p, req.SourceID, err)
	}
	if result.FirstErr != nil {
		result.FirstError = s.backtestErrorMessage(req.SourceID, result.FirstErr)
	}
	if result.Partial {
		metrics.RecordAlertBacktest("partial")
	} else {
		metrics.RecordAlertBacktest("ok")
	}
	return SendSuccess(c, fiber.StatusOK, result)
}

func (s *Server) sendBacktestError(c fiber.Ctx, p access.Principal, sourceID models.SourceID, err error) error {
	if replayErr, ok := errors.AsType[*datasource.ReplayError](err); ok {
		metrics.RecordAlertBacktest("not_replayable")
		return SendErrorWithType(c, fiber.StatusUnprocessableEntity, replayErr.Reason, models.ValidationErrorType)
	}
	switch {
	case errors.Is(err, core.ErrSourceAccessDenied):
		return SendErrorWithType(c, fiber.StatusForbidden, "No team you belong to has access to this source", models.AuthorizationErrorType)
	case errors.Is(err, core.ErrAccessCheck):
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to verify access", models.GeneralErrorType)
	case errors.Is(err, access.ErrInsufficientScope):
		return s.sendInsufficientScope(c, p.User, err)
	case errors.Is(err, core.ErrInvalidAlertConfiguration):
		metrics.RecordAlertBacktest("invalid")
		return SendErrorWithType(c, fiber.StatusBadRequest, err.Error(), models.ValidationErrorType)
	}
	metrics.RecordAlertBacktest("error")
	return s.sendQueryError(c, sourceID, err, "Failed to backtest alert", "Alert evaluation")
}

// backtestErrorMessage is the message a user may read for a failed replayed
// evaluation, as the query routes report it. A failure those routes hide is
// logged here instead.
func (s *Server) backtestErrorMessage(sourceID models.SourceID, err error) string {
	response := classifyQueryError(err, "The alert query failed", "Alert evaluation")
	if response.status >= fiber.StatusInternalServerError {
		s.log.Error("alert backtest evaluation failed", "error", err, "source_id", sourceID)
	}
	return response.message
}
