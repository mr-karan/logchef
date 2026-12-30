package server

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/core"
	"github.com/mr-karan/logchef/internal/oauth"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

type reservationKey struct{}

func requestReservation(c fiber.Ctx) *core.Reservation {
	r, _ := c.Locals(reservationKey{}).(*core.Reservation)
	return r
}

// A sealed send runs to the provider's timeout even if the client disconnects.
func sendContext(c fiber.Ctx) context.Context {
	if requestReservation(c) != nil {
		return context.WithoutCancel(c.Context())
	}
	return c.Context()
}

func responseBuildContext(c fiber.Ctx) (context.Context, context.CancelFunc) {
	if requestReservation(c) == nil {
		return c.Context(), func() {}
	}
	return context.WithTimeout(context.WithoutCancel(c.Context()), 5*time.Second)
}

func sealReservation(c fiber.Ctx, db store.IdempotencyStore) error {
	if r := requestReservation(c); r != nil {
		return r.Seal(c.Context(), db)
	}
	return nil
}

func (s *Server) idempotency(c fiber.Ctx) error {
	keys := c.Request().Header.PeekAll("Idempotency-Key")
	if len(keys) == 0 {
		return c.Next()
	}
	if len(keys) != 1 {
		return sendIdempotencyError(c, core.ErrInvalidIdempotencyKey)
	}
	action, ok := oauth.LookupRouteAction(c.Method(), c.Route().Path)
	if !ok {
		return SendError(c, fiber.StatusInternalServerError, "Missing idempotency action")
	}
	target := strings.TrimRight(c.Path(), "/") + "?" + c.Request().URI().QueryArgs().String()
	if action.ID == oauth.ActionID(audit.DashboardCreate) {
		target += "\n" + c.Get(models.DashboardSchemaHeader) + "\n" + c.Get(models.DashboardFeaturesHeader)
	}
	req := core.IdempotencyRequest{Principal: principalFromLocals(c), Action: action.ID, Key: string(keys[0]), Target: target, Input: c.Body()}
	result, replayed, err := core.DoIdempotent(c.Context(), s.store, req, func(r *core.Reservation) (core.IdempotencyResult, error) {
		c.Locals(reservationKey{}, r)
		if err := c.Next(); err != nil {
			return core.IdempotencyResult{}, err
		}
		status := c.Response().StatusCode()
		return core.IdempotencyResult{
			StatusCode: status, Body: replayBody(action.ID, status, c.Response().Body()),
			ConfirmedFailure: action.ID == oauth.ActionID(audit.SettingTest) && status == fiber.StatusBadGateway,
		}, nil
	})
	if result.RecordErr != nil {
		s.log.Error("failed to store the outcome of a keyed request", "action", action.ID, "error", result.RecordErr)
	}
	if err != nil {
		return sendIdempotencyError(c, err)
	}
	if !replayed {
		return nil
	}
	auditNoChange(c)
	c.Set("Idempotency-Replayed", "true")
	if result.StatusCode >= 400 {
		return SendErrorWithType(c, result.StatusCode, "The previous operation failed after it started", "idempotency_failed")
	}
	if result.Body == "" {
		return SendErrorWithType(c, fiber.StatusConflict, "The operation succeeded but its response cannot be replayed", "idempotency_response_unavailable")
	}
	c.Set(fiber.HeaderContentType, fiber.MIMEApplicationJSON)
	return c.Status(result.StatusCode).SendString(result.Body)
}

func sendIdempotencyError(c fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, core.ErrInvalidIdempotencyKey):
		return SendErrorWithType(c, fiber.StatusBadRequest, err, models.ValidationErrorType)
	case errors.Is(err, core.ErrIdempotencyConflict):
		return SendErrorWithType(c, fiber.StatusConflict, err, "idempotency_conflict")
	case errors.Is(err, core.ErrIdempotencyInProgress):
		return SendErrorWithType(c, fiber.StatusConflict, err, "idempotency_in_progress")
	case errors.Is(err, core.ErrIdempotencyUnknown):
		return SendErrorWithType(c, fiber.StatusConflict, err, "idempotency_outcome_unknown")
	default:
		// The handler's own HTTP error, not a failure to record the outcome.
		if _, ok := errors.AsType[*fiber.Error](err); ok {
			return err
		}
		return SendErrorWithType(c, fiber.StatusServiceUnavailable, "Could not record the request outcome", "idempotency_unavailable")
	}
}

// Keep one-time tokens out of the replay cache. Retain only IDs for
// connection definitions and the aggregate outcome for destination tests:
// individual targets and provider messages can contain webhook URLs.
func replayBody(action oauth.ActionID, status int, body []byte) string {
	if status >= 400 {
		return ""
	}
	var safe struct {
		Data struct {
			ID int64 `json:"id,omitempty"`
			OK *bool `json:"ok,omitempty"`
		} `json:"data"`
	}
	switch audit.Action(action) {
	case audit.APITokenCreate, audit.QueryShareCreate:
		return ""
	case audit.SourceCreate, audit.NotificationDestinationCreate, audit.NotificationDestinationTest:
		if json.Unmarshal(body, &safe) != nil {
			return ""
		}
		raw, err := json.Marshal(NewSuccessResponse(safe.Data))
		if err != nil {
			return ""
		}
		return string(raw)
	default:
		return string(body)
	}
}
