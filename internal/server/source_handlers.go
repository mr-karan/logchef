package server

import (
	"context"
	"errors"

	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/core"
	"github.com/mr-karan/logchef/internal/core/access"
	"github.com/mr-karan/logchef/internal/datasource"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"

	"github.com/gofiber/fiber/v3"
)

// --- Admin Source Management Handlers ---

// handleListSources is an admin-only endpoint to list all configured sources.
// URL: GET /api/v1/admin/sources
// Requires: Admin privileges
func (s *Server) handleListSources(c fiber.Ctx) error {
	sources, err := core.ListSources(c.Context(), s.store, s.datasources)
	if err != nil {
		s.log.Error("failed to list sources", "error", err)
		return SendError(c, fiber.StatusInternalServerError, "Error listing sources")
	}

	// Convert sources to response objects to avoid exposing sensitive information.
	sourceResponses := make([]*models.SourceResponse, len(sources))
	for i, src := range sources {
		sourceResponses[i] = src.ToResponse()
	}

	return SendSuccess(c, fiber.StatusOK, sourceResponses)
}

// handleCreateSource creates a new data source.
// URL: POST /api/v1/admin/sources
// Requires: Admin privileges
func (s *Server) handleCreateSource(c fiber.Ctx) error {
	var req models.CreateSourceRequest
	if err := c.Bind().Body(&req); err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, "Invalid request body", models.ValidationErrorType)
	}

	w := s.beginAuditedWrite(c, fiber.StatusCreated)
	createdSource, err := core.CreateSourceFromRequest(c.Context(), s.datasources, &req, func(tx store.StoreOps, created *models.Source) error {
		auditSet(c, audit.SourceTarget(created), nil, audit.SourceFields(created))
		return w.record(tx)
	})
	if err := w.done(err); err != nil {
		if validationErr, ok := errors.AsType[*core.ValidationError](err); ok {
			s.log.Warn("source validation failed", "error", err, "field", validationErr.Field)
			return SendErrorWithType(c, fiber.StatusBadRequest, validationErr.Message, models.ValidationErrorType)
		}
		if errors.Is(err, core.ErrSourceAlreadyExists) {
			return SendErrorWithType(c, fiber.StatusConflict, err.Error(), models.ConflictErrorType)
		}

		s.log.Error("failed to create source", "error", err)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Error creating source", models.DatabaseErrorType)
	}

	if actor := currentUser(c); actor != nil {
		attrs := []any{
			"actor", actor.Email,
			"source_name", createdSource.Name,
			"source_id", createdSource.ID,
			"source_type", createdSource.SourceType,
			"identity_key", createdSource.IdentityKey,
		}
		s.log.Info("source.create", attrs...)
	}
	return SendSuccess(c, fiber.StatusCreated, createdSource.ToResponse())
}

// handleDeleteSource deletes a data source.
// URL: DELETE /api/v1/admin/sources/:sourceID
// Requires: Admin privileges
func (s *Server) handleDeleteSource(c fiber.Ctx) error {
	sourceIDStr := c.Params("sourceID")
	if sourceIDStr == "" {
		return SendError(c, fiber.StatusBadRequest, "Source ID is required")
	}
	sourceID, err := core.ParseSourceID(sourceIDStr)
	if err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, err.Error(), models.ValidationErrorType)
	}

	// Call core function to remove from manager and delete from DB.
	w := s.beginAuditedWrite(c, fiber.StatusOK)
	_, err = core.DeleteSource(c.Context(), s.datasources, sourceID, func(tx store.StoreOps, deleted *models.Source) error {
		auditSet(c, audit.SourceTarget(deleted), audit.SourceFields(deleted), nil)
		return w.record(tx)
	})
	if err := w.done(err); err != nil {
		if errors.Is(err, core.ErrSourceNotFound) {
			return SendError(c, fiber.StatusNotFound, "Source not found")
		}
		s.log.Error("failed to delete source", "error", err, "source_id", sourceID)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Error deleting source", models.DatabaseErrorType)
	}
	return SendSuccess(c, fiber.StatusOK, fiber.Map{"message": "Source deleted successfully"})
}

// handleUpdateSource updates a data source's configuration.
// URL: PUT /api/v1/admin/sources/:sourceID
// Requires: Admin privileges
func (s *Server) handleUpdateSource(c fiber.Ctx) error {
	sourceIDStr := c.Params("sourceID")
	if sourceIDStr == "" {
		return SendError(c, fiber.StatusBadRequest, "Source ID is required")
	}
	sourceID, err := core.ParseSourceID(sourceIDStr)
	if err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, err.Error(), models.ValidationErrorType)
	}

	var req models.UpdateSourceRequest
	if err := c.Bind().Body(&req); err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, "Invalid request body", models.ValidationErrorType)
	}

	w := s.beginAuditedWrite(c, fiber.StatusOK)
	_, updatedSource, err := core.UpdateSource(c.Context(), s.datasources, sourceID, &req, func(tx store.StoreOps, before, after *models.Source) error {
		auditSet(c, audit.SourceTarget(after), audit.SourceFields(before), audit.SourceFields(after))
		return w.record(tx)
	})
	if err := w.done(err); err != nil {
		if errors.Is(err, core.ErrSourceNotFound) {
			return SendError(c, fiber.StatusNotFound, "Source not found")
		}
		if errors.Is(err, datasource.ErrSourceChanged) {
			return SendErrorWithType(c, fiber.StatusConflict, datasource.ErrSourceChanged.Error(), models.ConflictErrorType)
		}
		if errors.Is(err, core.ErrSourceAlreadyExists) {
			return SendErrorWithType(c, fiber.StatusConflict, err.Error(), models.ConflictErrorType)
		}
		if validationErr, ok := errors.AsType[*core.ValidationError](err); ok {
			s.log.Warn("source validation failed", "error", err, "field", validationErr.Field)
			return SendErrorWithType(c, fiber.StatusBadRequest, validationErr.Message, models.ValidationErrorType)
		}
		s.log.Error("failed to update source", "error", err, "source_id", sourceID)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Error updating source", models.DatabaseErrorType)
	}
	return SendSuccess(c, fiber.StatusOK, updatedSource.ToResponse())
}

// handleValidateSourceConnection validates datasource connection details provided in the request body.
// URL: POST /api/v1/admin/sources/validate
// Requires: Admin privileges
func (s *Server) handleValidateSourceConnection(c fiber.Ctx) error {
	var req models.ValidateConnectionRequest
	if err := c.Bind().Body(&req); err != nil {
		s.log.Warn("invalid connection validation request", "error", err)
		return SendError(c, fiber.StatusBadRequest, "Invalid request body")
	}
	result, err := core.ValidateSourceConnection(c.Context(), s.datasources, &req)
	if err != nil {
		// Handle specific validation errors.
		if validationErr, ok := errors.AsType[*core.ValidationError](err); ok {
			s.log.Warn("connection validation failed", "error", err, "field", validationErr.Field)
			return SendErrorWithType(c, fiber.StatusBadRequest, validationErr.Message, models.ValidationErrorType)
		}
		s.log.Error("connection validation error", "error", err, "source_type", req.SourceType)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Error validating connection", models.ExternalServiceErrorType)
	}

	return SendSuccess(c, fiber.StatusOK, result)
}

// --- User Source Access Handlers ---

// handleGetSourceStats retrieves provider-neutral inspection data for a specific source.
// URL: GET /api/v1/sources/:sourceID/stats
// Requires: User must have access to the source via team membership (checked by requireTeamHasSource middleware).
func (s *Server) handleGetSourceStats(c fiber.Ctx) error {
	// Source ID access validated by middleware.
	sourceIDStr := c.Params("sourceID")
	if sourceIDStr == "" {
		return SendError(c, fiber.StatusBadRequest, "Source ID is required")
	}
	sourceID, err := core.ParseSourceID(sourceIDStr)
	if err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, err.Error(), models.ValidationErrorType)
	}

	var inspection *core.SourceInspection
	if c.Query("refresh") == "true" {
		inspection, err = core.RefreshSourceInspection(c.Context(), s.datasources, sourceID)
	} else {
		inspection, err = core.InspectSource(c.Context(), s.datasources, sourceID)
	}
	if err != nil {
		return s.sendSourceInspectionError(c, sourceID, err)
	}

	return SendSuccess(c, fiber.StatusOK, inspection)
}

func (s *Server) sendSourceInspectionError(c fiber.Ctx, sourceID models.SourceID, err error) error {
	if errors.Is(err, core.ErrSourceNotFound) {
		return SendErrorWithType(c, fiber.StatusNotFound, "Source not found when getting inspection", models.NotFoundErrorType)
	}
	if errors.Is(err, datasource.ErrOperationNotSupported) {
		return SendErrorWithType(c, fiber.StatusBadRequest, "Source inspection is not supported for this source type yet", models.ValidationErrorType)
	}
	s.log.Error("failed to get source inspection", "error", err, "source_id", sourceID)
	return SendErrorWithType(c, fiber.StatusInternalServerError, "Error getting source inspection", models.ExternalServiceErrorType)
}

func (s *Server) handleGetSourceActivity(c fiber.Ctx) error {
	sourceID, err := core.ParseSourceID(c.Params("sourceID"))
	if err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, "Invalid source ID", models.ValidationErrorType)
	}
	p := principalFromLocals(c)
	activity, err := core.InspectSourceActivityAsAdmin(c.Context(), s.datasources, p, sourceID, c.Query("refresh") == "true")
	if errors.Is(err, access.ErrGlobalAdminRequired) {
		return SendErrorWithType(c, fiber.StatusForbidden, "Admin access required", models.AuthorizationErrorType)
	}
	if errors.Is(err, access.ErrInsufficientScope) {
		return s.sendInsufficientScope(c, p.User, err)
	}
	return s.sendSourceActivity(c, sourceID, activity, err)
}

func (s *Server) handleGetTeamSourceActivity(c fiber.Ctx) error {
	src, ok := s.authorizedSource(c)
	if !ok {
		return nil
	}
	activity, err := core.InspectTeamSourceActivity(c.Context(), s.datasources, src, c.Query("refresh") == "true")
	return s.sendSourceActivity(c, src.SourceID(), activity, err)
}

func (s *Server) sendSourceActivity(c fiber.Ctx, sourceID models.SourceID, activity *datasource.SourceActivity, err error) error {
	if err == nil {
		return SendSuccess(c, fiber.StatusOK, activity)
	}
	if errors.Is(err, core.ErrSourceNotFound) {
		return SendErrorWithType(c, fiber.StatusNotFound, "Source not found", models.NotFoundErrorType)
	}
	if errors.Is(err, datasource.ErrSourceActivityLimitExceeded) {
		message := "Recent activity exceeded scan limits"
		if errors.Is(err, context.DeadlineExceeded) {
			message = "Recent activity query exceeded its time limit"
		}
		return SendErrorWithType(c, fiber.StatusUnprocessableEntity, message, models.ActivityLimitExceededErrorType)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return SendError(c, fiber.StatusGatewayTimeout, "Recent activity timed out")
	}
	if errors.Is(err, datasource.ErrSourceActivityUnavailable) || errors.Is(err, datasource.ErrOperationNotSupported) {
		return SendErrorWithType(c, fiber.StatusServiceUnavailable, "Recent activity unavailable", models.ActivityUnsupportedErrorType)
	}
	s.log.Error("failed to get source activity", "error", err, "source_id", sourceID)
	return SendError(c, fiber.StatusInternalServerError, "Error getting recent activity")
}
