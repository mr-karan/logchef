package server

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

func (s *Server) handleCreateQueryShare(c fiber.Ctx) error {
	src, ok := s.authorizedSource(c)
	if !ok {
		return nil
	}
	sourceID, teamID := src.SourceID(), src.TeamID()
	user := currentUser(c)
	if user == nil {
		return sendMissingUser(c)
	}

	var req models.CreateQueryShareRequest
	if err := c.Bind().Body(&req); err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, "Invalid request body", models.ValidationErrorType)
	}
	payloadBytes := []byte(req.Payload)
	if len(payloadBytes) == 0 {
		return SendErrorWithType(c, fiber.StatusBadRequest, "payload is required", models.ValidationErrorType)
	}
	if len(payloadBytes) > s.config.Shares.MaxQueryTextBytes {
		return SendErrorWithType(c, fiber.StatusBadRequest,
			fmt.Sprintf("Shared query payload cannot exceed %d bytes", s.config.Shares.MaxQueryTextBytes),
			models.ValidationErrorType)
	}
	if problem := querySharePayloadProblem(payloadBytes, s.config.Shares.MaxQueryTextBytes); problem != "" {
		return SendErrorWithType(c, fiber.StatusBadRequest, problem, models.ValidationErrorType)
	}

	ttl := s.config.Shares.DefaultTTL
	if req.ExpiresInSeconds > 0 {
		requested := time.Duration(req.ExpiresInSeconds) * time.Second
		if requested > s.config.Shares.DefaultTTL {
			return SendErrorWithType(c, fiber.StatusBadRequest,
				fmt.Sprintf("expires_in_seconds cannot exceed %d", int(s.config.Shares.DefaultTTL.Seconds())),
				models.ValidationErrorType)
		}
		ttl = requested
	}

	token, err := newShareToken()
	if err != nil {
		s.log.Error("failed to generate query share token", "error", err)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to create share link", models.GeneralErrorType)
	}

	now := time.Now().UTC()
	share := &models.QueryShare{
		Token:     token,
		SourceID:  sourceID,
		TeamID:    &teamID,
		CreatedBy: user.ID,
		Payload:   append([]byte(nil), payloadBytes...),
		ExpiresAt: now.Add(ttl),
		CreatedAt: now,
	}
	err = s.auditedTx(c, fiber.StatusCreated, func(tx store.StoreOps) error {
		if err := tx.CreateQueryShare(c.Context(), share); err != nil {
			return err
		}
		auditSet(c, audit.QueryShareTarget(share), nil, audit.QueryShareFields(share))
		return nil
	})
	if err != nil {
		s.log.Error("failed to create query share", "error", err, "team_id", teamID, "source_id", sourceID)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to create share link", models.GeneralErrorType)
	}
	return SendSuccess(c, fiber.StatusCreated, queryShareResponse(share, buildQueryShareURL(c, s.config.Server.FrontendURL, token)))
}

func (s *Server) handleGetQueryShare(c fiber.Ctx) error {
	token := strings.TrimSpace(c.Params("token"))
	if token == "" {
		return SendErrorWithType(c, fiber.StatusBadRequest, "Share token is required", models.ValidationErrorType)
	}
	user := currentUser(c)
	if user == nil {
		return sendMissingUser(c)
	}

	tokenPrefix := models.RedactShareToken(token)
	share, err := s.store.GetQueryShare(c.Context(), token)
	if err != nil {
		if models.IsNotFound(err) {
			return SendErrorWithType(c, fiber.StatusNotFound, "Share link not found", models.NotFoundErrorType)
		}
		s.log.Error("failed to get query share", "error", err, "token_prefix", tokenPrefix)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to get share link", models.GeneralErrorType)
	}
	if time.Now().UTC().After(share.ExpiresAt) {
		_ = s.store.DeleteQueryShare(c.Context(), token)
		return SendErrorWithType(c, fiber.StatusGone, "Share link has expired", models.NotFoundErrorType)
	}

	// Admins do not get a free pass on share visibility — they must be a
	// member of a team that has the source.
	hasAccess, err := s.store.UserHasSourceAccess(c.Context(), user.ID, share.SourceID)
	if err != nil {
		s.log.Error("failed to check query share access", "error", err, "token_prefix", tokenPrefix, "user_id", user.ID)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to check share access", models.GeneralErrorType)
	}
	if !hasAccess {
		return SendErrorWithType(c, fiber.StatusForbidden, "You do not have access to this shared query", models.AuthorizationErrorType)
	}

	if err := s.store.TouchQueryShare(c.Context(), token, time.Now().UTC()); err != nil {
		s.log.Warn("failed to touch query share", "error", err, "token_prefix", tokenPrefix)
	}

	// Resolve a team the recipient actually belongs to for this source, so
	// the client can issue team-scoped API calls without hitting auth failures
	// (the creator's stored team may differ from the recipient's team).
	recipientTeam, err := s.store.GetUserTeamForSource(c.Context(), user.ID, share.SourceID)
	if err != nil {
		if models.IsNotFound(err) {
			// The recipient belongs to no team with access to this source, so they
			// can't act on the shared query — an authorization outcome, not a 500.
			return SendErrorWithType(c, fiber.StatusForbidden,
				"You don't have access to this source through any team", models.AuthorizationErrorType)
		}
		s.log.Error("failed to resolve team for share recipient", "error", err, "token_prefix", tokenPrefix, "user_id", user.ID)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to resolve team context", models.GeneralErrorType)
	}
	share.TeamID = &recipientTeam

	return SendSuccess(c, fiber.StatusOK, queryShareResponse(share, buildQueryShareURL(c, s.config.Server.FrontendURL, token)))
}

func (s *Server) handleDeleteQueryShare(c fiber.Ctx) error {
	token := strings.TrimSpace(c.Params("token"))
	if token == "" {
		return SendErrorWithType(c, fiber.StatusBadRequest, "Share token is required", models.ValidationErrorType)
	}
	user := currentUser(c)
	if user == nil {
		return sendMissingUser(c)
	}

	share, err := s.store.GetQueryShare(c.Context(), token)
	if err != nil {
		if models.IsNotFound(err) {
			return SendErrorWithType(c, fiber.StatusNotFound, "Share link not found", models.NotFoundErrorType)
		}
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to get share link", models.GeneralErrorType)
	}
	if !hasGlobalAdminBypass(c) && share.CreatedBy != user.ID {
		return SendErrorWithType(c, fiber.StatusForbidden, "Only the creator or an admin can delete this share link", models.AuthorizationErrorType)
	}
	err = s.auditedTx(c, fiber.StatusNoContent, func(tx store.StoreOps) error {
		if err := tx.DeleteQueryShare(c.Context(), token); err != nil {
			return err
		}
		// A share has no update, so the row read before the delete is the
		// row that the delete removed.
		auditSet(c, audit.QueryShareTarget(share), audit.QueryShareFields(share), nil)
		return nil
	})
	if err != nil {
		if models.IsNotFound(err) {
			return SendErrorWithType(c, fiber.StatusNotFound, "Share link not found", models.NotFoundErrorType)
		}
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to delete share link", models.GeneralErrorType)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// querySharePayloadProblem checks a share payload and returns the message for
// a 400 response, or "" when the payload is valid.
func querySharePayloadProblem(payloadBytes []byte, maxQueryBytes int) string {
	if !json.Valid(payloadBytes) {
		return "payload must be valid JSON"
	}
	var payload models.QuerySharePayload
	if err := json.Unmarshal(payloadBytes, &payload); err != nil {
		return "Invalid share payload"
	}
	if payload.Mode != "logchefql" && payload.Mode != "sql" {
		return "payload.mode must be logchefql or sql"
	}
	if payload.Mode == "sql" && strings.TrimSpace(payload.Query) == "" {
		return "payload.query is required"
	}
	if len(payload.Query) > maxQueryBytes {
		return fmt.Sprintf("Shared query text cannot exceed %d bytes", maxQueryBytes)
	}
	if payload.Limit < 0 {
		return "payload.limit cannot be negative"
	}
	// The layout parses strictly, so a stored share never holds a layout key
	// that the server did not validate.
	var rawLayout struct {
		Layout json.RawMessage `json:"layout"`
	}
	if err := json.Unmarshal(payloadBytes, &rawLayout); err != nil {
		return "Invalid share payload"
	}
	if len(rawLayout.Layout) > 0 && string(rawLayout.Layout) != "null" {
		if _, err := models.ParseQueryShareLayout(rawLayout.Layout); err != nil {
			return "payload.layout: " + err.Error()
		}
	}
	return ""
}

func newShareToken() (string, error) {
	var b [18]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

func queryShareResponse(share *models.QueryShare, shareURL string) models.QueryShareResponse {
	return models.QueryShareResponse{
		Token:     share.Token,
		ShareURL:  shareURL,
		SourceID:  share.SourceID,
		TeamID:    share.TeamID,
		Payload:   share.Payload,
		ExpiresAt: share.ExpiresAt,
		CreatedAt: share.CreatedAt,
		CreatedBy: share.CreatedBy,
	}
}

func buildQueryShareURL(c fiber.Ctx, frontendURL, token string) string {
	base := strings.TrimRight(frontendURL, "/")
	if base == "" {
		base = strings.TrimRight(c.BaseURL(), "/")
	}
	if base == "" {
		return "/logs/explore?share=" + url.QueryEscape(token)
	}
	return base + "/logs/explore?share=" + url.QueryEscape(token)
}
