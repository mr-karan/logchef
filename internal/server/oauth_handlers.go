package server

import (
	"encoding/json"
	"errors"

	"github.com/gofiber/fiber/v3"

	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/oauth"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

// handleOAuthMetadata serves the RFC 8414 authorization server metadata.
func (s *Server) handleOAuthMetadata(c fiber.Ctx) error {
	return sendPublicJSON(c, s.oauth.Metadata(c.Context()))
}

// handleMCPResourceMetadata serves the RFC 9728 metadata for /mcp.
func (s *Server) handleMCPResourceMetadata(c fiber.Ctx) error {
	return sendPublicJSON(c, s.oauth.MCPResourceMetadata(c.Context()))
}

// sendPublicJSON writes a bare JSON document (no API envelope) that any origin
// may read, as browser-based OAuth clients fetch metadata cross-origin.
func sendPublicJSON(c fiber.Ctx, body any) error {
	c.Set(fiber.HeaderAccessControlAllowOrigin, "*")
	c.Set(fiber.HeaderCacheControl, "public, max-age=300")
	return c.JSON(body)
}

// handleGetOAuthRequest returns a pending authorization request for the
// consent screen. Session only.
func (s *Server) handleGetOAuthRequest(c fiber.Ctx) error {
	req, err := s.oauth.ConsentRequest(c.Context(), models.OAuthAuthRequestID(c.Params("requestID")))
	if errors.Is(err, oauth.ErrRequestNotFound) || errors.Is(err, oauth.ErrRequestDecided) {
		return SendErrorWithType(c, fiber.StatusNotFound, oauth.ErrRequestNotFound.Error(), models.NotFoundErrorType)
	}
	if err != nil {
		s.log.Error("failed to load OAuth authorization request", "error", err)
		return SendError(c, fiber.StatusInternalServerError, "Failed to load authorization request")
	}
	user := currentUser(c)
	return SendSuccess(c, fiber.StatusOK, fiber.Map{
		"id":                      req.ID,
		"client":                  req.Client,
		"instance":                req.Instance,
		"resource":                req.Resource,
		"resource_kind":           req.ResourceKind,
		"scopes":                  req.Scopes,
		"write_scopes":            req.WriteScopes,
		"write_grant_ttl_seconds": req.WriteGrantTTLSeconds,
		"offline_access":          req.OfflineAccess,
		"redirect_uri":            req.RedirectURI,
		"redirect_origin":         req.RedirectOrigin,
		"expires_at":              req.ExpiresAt,
		"user":                    fiber.Map{"id": user.ID, "email": user.Email, "full_name": user.FullName},
	})
}

type oauthDecisionRequest struct {
	Approve             *bool               `json:"approve"`
	ApprovedWriteScopes []models.TokenScope `json:"approved_write_scopes"`
}

// handleOAuthDecision records the session user's approval or denial and
// returns the client redirect. Session only, same origin, JSON body.
func (s *Server) handleOAuthDecision(c fiber.Ctx) error {
	var body oauthDecisionRequest
	if err := json.Unmarshal(c.Body(), &body); err != nil || body.Approve == nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, `Body must be {"approve": true} or {"approve": false}`, models.ValidationErrorType)
	}
	requestID := models.OAuthAuthRequestID(c.Params("requestID"))
	auditTarget(c, audit.OAuthConsentTarget(requestID))
	if !*body.Approve {
		auditAction(c, audit.OAuthConsentDeny)
	}
	user := currentUser(c)
	w := s.beginAuditedWrite(c, fiber.StatusOK)
	decision, err := s.oauth.Decide(c.Context(), requestID, user, *body.Approve, body.ApprovedWriteScopes, func(tx store.StoreOps, decision *oauth.Decision) error {
		var grantID *models.OAuthGrantID
		if decision.Grant != nil {
			grantID = &decision.Grant.ID
			if len(decision.Grant.WriteScopes) > 0 {
				auditDetail(c, "write_scopes", decision.Grant.WriteScopes)
				if decision.Grant.WriteExpiresAt != nil {
					auditDetail(c, "write_expires_at", decision.Grant.WriteExpiresAt)
				}
			}
		}
		auditSet(c, audit.OAuthConsentTarget(requestID), nil,
			audit.OAuthConsentFields(decision.Request, s.oauth.ResourceKind(decision.Request.Resource), grantID))
		return w.record(tx)
	})
	err = w.done(err)
	switch {
	case errors.Is(err, oauth.ErrRequestNotFound):
		return SendErrorWithType(c, fiber.StatusNotFound, err.Error(), models.NotFoundErrorType)
	case errors.Is(err, oauth.ErrRequestDecided):
		return SendErrorWithType(c, fiber.StatusConflict, err.Error(), models.ConflictErrorType)
	case errors.Is(err, oauth.ErrWritesDisabled):
		return SendErrorWithType(c, fiber.StatusForbidden, err.Error(), models.AuthorizationErrorType)
	case err != nil:
		s.log.Error("failed to record OAuth decision", "error", err, "user_id", user.ID)
		return SendError(c, fiber.StatusInternalServerError, "Failed to record decision")
	}
	s.log.Info("OAuth authorization decided", "user_id", user.ID, "approved", *body.Approve)
	return SendSuccess(c, fiber.StatusOK, fiber.Map{"redirect_url": decision.RedirectURL})
}

// handleListConnectedApps lists the session user's active OAuth grants.
func (s *Server) handleListConnectedApps(c fiber.Ctx) error {
	user := currentUser(c)
	apps, err := s.oauth.ConnectedApps(c.Context(), user.ID)
	if err != nil {
		s.log.Error("failed to list connected apps", "error", err, "user_id", user.ID)
		return SendError(c, fiber.StatusInternalServerError, "Failed to list connected apps")
	}
	return SendSuccess(c, fiber.StatusOK, apps)
}

// handleRevokeConnectedApp revokes one of the session user's OAuth grants.
func (s *Server) handleRevokeConnectedApp(c fiber.Ctx) error {
	id, err := parsePositiveIntParam(c, "grantID")
	if err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, err.Error(), models.ValidationErrorType)
	}
	user := currentUser(c)
	w := s.beginAuditedWrite(c, fiber.StatusNoContent)
	_, err = s.oauth.RevokeConnectedApp(c.Context(), user.ID, models.OAuthGrantID(id), func(tx store.StoreOps, grant *models.OAuthGrant) error {
		auditSet(c, audit.OAuthGrantTarget(grant.ID), audit.OAuthGrantFields(grant, s.oauth.ResourceKind(grant.Resource)), nil)
		auditDetail(c, "cause", grant.RevokeReason)
		return w.record(tx)
	})
	err = w.done(err)
	if errors.Is(err, oauth.ErrGrantNotFound) {
		return SendErrorWithType(c, fiber.StatusNotFound, err.Error(), models.NotFoundErrorType)
	}
	if err != nil {
		s.log.Error("failed to revoke connected app", "error", err, "user_id", user.ID)
		return SendError(c, fiber.StatusInternalServerError, "Failed to revoke connected app")
	}
	s.log.Info("connected app revoked", "user_id", user.ID, "grant_id", id)
	return c.SendStatus(fiber.StatusNoContent)
}

// handleRevokeConnectedAppWrites clears temporary write access on one of the
// session user's active OAuth grants while keeping read access intact.
func (s *Server) handleRevokeConnectedAppWrites(c fiber.Ctx) error {
	id, err := parsePositiveIntParam(c, "grantID")
	if err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, err.Error(), models.ValidationErrorType)
	}
	user := currentUser(c)
	w := s.beginAuditedWrite(c, fiber.StatusNoContent)
	_, err = s.oauth.RevokeConnectedAppWrites(c.Context(), user.ID, models.OAuthGrantID(id), func(tx store.StoreOps, before, after *models.OAuthGrant) error {
		resourceKind := s.oauth.ResourceKind(before.Resource)
		auditSet(c, audit.OAuthGrantTarget(before.ID), audit.OAuthGrantFields(before, resourceKind), audit.OAuthGrantFields(after, resourceKind))
		return w.record(tx)
	})
	err = w.done(err)
	if errors.Is(err, oauth.ErrGrantNotFound) {
		return SendErrorWithType(c, fiber.StatusNotFound, err.Error(), models.NotFoundErrorType)
	}
	if err != nil {
		s.log.Error("failed to revoke connected app write access", "error", err, "user_id", user.ID, "grant_id", id)
		return SendError(c, fiber.StatusInternalServerError, "Failed to revoke write access")
	}
	s.log.Info("connected app write access revoked", "user_id", user.ID, "grant_id", id)
	return c.SendStatus(fiber.StatusNoContent)
}
