package server

import (
	"errors"
	"strconv"

	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/core"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"

	"github.com/gofiber/fiber/v3"
)

func parseCollectionID(c fiber.Ctx) (int, error) {
	id, err := parsePositiveIntParam(c, "collectionID")
	return int(id), err
}

func mapCollectionError(c fiber.Ctx, err error) (handled bool, sendErr error) {
	switch {
	case errors.Is(err, core.ErrCollectionNotFound):
		return true, SendErrorWithType(c, fiber.StatusNotFound, "Collection not found", models.NotFoundErrorType)
	case errors.Is(err, core.ErrCollectionForbidden):
		return true, SendErrorWithType(c, fiber.StatusForbidden, "Only collection owners can perform this action", models.AuthorizationErrorType)
	case errors.Is(err, core.ErrPersonalCollectionImmutable):
		return true, SendErrorWithType(c, fiber.StatusBadRequest, "Personal collections cannot be modified or deleted", models.ValidationErrorType)
	case errors.Is(err, core.ErrInvalidCollectionRole):
		return true, SendErrorWithType(c, fiber.StatusBadRequest, "Role must be 'owner', 'editor', or 'member'", models.ValidationErrorType)
	case errors.Is(err, core.ErrCollectionTeamNotMember):
		return true, SendErrorWithType(c, fiber.StatusForbidden, err.Error(), models.AuthorizationErrorType)
	case errors.Is(err, core.ErrCollectionMemberNotFound):
		return true, SendErrorWithType(c, fiber.StatusNotFound, err.Error(), models.NotFoundErrorType)
	case errors.Is(err, core.ErrTeamNotFound):
		return true, SendErrorWithType(c, fiber.StatusNotFound, "Team not found", models.NotFoundErrorType)
	case errors.Is(err, core.ErrLastOwnerRemoval), errors.Is(err, core.ErrLastOwnerDemotion):
		return true, SendErrorWithType(c, fiber.StatusConflict, err.Error(), models.ValidationErrorType)
	case errors.Is(err, core.ErrQueryNotFound):
		return true, SendErrorWithType(c, fiber.StatusNotFound, "Saved query not found", models.NotFoundErrorType)
	case errors.Is(err, core.ErrCollectionNotParticipant), errors.Is(err, core.ErrCollectionNotCurator):
		return true, SendErrorWithType(c, fiber.StatusForbidden, err.Error(), models.AuthorizationErrorType)
	case errors.Is(err, core.ErrInvalidCollectionLinkKind), errors.Is(err, core.ErrManagedLinkInPersonalCollection):
		return true, SendErrorWithType(c, fiber.StatusBadRequest, err.Error(), models.ValidationErrorType)
	case errors.Is(err, core.ErrCollectionLinkAuthority), errors.Is(err, core.ErrSourceAccessDenied):
		return true, SendErrorWithType(c, fiber.StatusForbidden, err.Error(), models.AuthorizationErrorType)
	case errors.Is(err, core.ErrCollectionLinkNotFound):
		return true, SendErrorWithType(c, fiber.StatusNotFound, err.Error(), models.NotFoundErrorType)
	case errors.Is(err, core.ErrCollectionLinkKindConflict):
		return true, SendErrorWithType(c, fiber.StatusConflict, err.Error(), models.ConflictErrorType)
	case models.IsDatabaseBusy(err):
		// Nothing was written. The caller retries the whole request.
		c.Set(fiber.HeaderRetryAfter, "1")
		return true, SendErrorWithType(c, fiber.StatusServiceUnavailable, "The database is busy, retry the request", models.DatabaseErrorType)
	}
	return false, nil
}

// handleListCollections returns the caller's collections (auto-creates personal).
func (s *Server) handleListCollections(c fiber.Ctx) error {
	user := currentUser(c)
	collections, err := core.ListCollectionsForUser(c.Context(), s.store, s.log, user)
	if err != nil {
		s.log.Error("failed to list collections", "error", err, "user_id", user.ID)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to list collections", models.GeneralErrorType)
	}
	return SendSuccess(c, fiber.StatusOK, collections)
}

// handleCreateCollection creates a shared collection owned by the authenticated caller.
func (s *Server) handleCreateCollection(c fiber.Ctx) error {
	user := currentUser(c)

	var req models.CreateCollectionRequest
	if err := c.Bind().Body(&req); err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, "Invalid request body", models.ValidationErrorType)
	}

	w := s.beginAuditedWrite(c, fiber.StatusCreated)
	collection, err := core.CreateCollection(c.Context(), s.store, s.log, req.Name, req.Description, user.ID, func(tx store.StoreOps, collection *models.Collection) error {
		auditSet(c, audit.CollectionTarget(collection.ID, collection.Name), nil, audit.CollectionFields(collection))
		return w.record(tx)
	})
	if err := w.done(err); err != nil {
		if handled, sendErr := mapCollectionError(c, err); handled {
			return sendErr
		}
		s.log.Error("failed to create collection", "error", err, "user_id", user.ID)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to create collection", models.GeneralErrorType)
	}
	return SendSuccess(c, fiber.StatusCreated, collection)
}

// handleGetCollection returns a single collection (member-only, admin bypass).
func (s *Server) handleGetCollection(c fiber.Ctx) error {
	user := currentUser(c)
	id, err := parseCollectionID(c)
	if err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, err.Error(), models.ValidationErrorType)
	}

	collection, _, err := core.GetCollectionForUser(c.Context(), s.store, s.log, id, user.ID)
	if err != nil {
		if handled, sendErr := mapCollectionError(c, err); handled {
			return sendErr
		}
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to load collection", models.GeneralErrorType)
	}
	return SendSuccess(c, fiber.StatusOK, collection)
}

// handleUpdateCollection updates a shared collection for its owner.
func (s *Server) handleUpdateCollection(c fiber.Ctx) error {
	user := currentUser(c)
	id, err := parseCollectionID(c)
	if err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, err.Error(), models.ValidationErrorType)
	}

	var req models.UpdateCollectionRequest
	if err := c.Bind().Body(&req); err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, "Invalid request body", models.ValidationErrorType)
	}

	w := s.beginAuditedWrite(c, fiber.StatusOK)
	_, updated, err := core.UpdateCollection(c.Context(), s.store, s.log, id, user.ID, req.Name, req.Description, func(tx store.StoreOps, before, updated *models.Collection) error {
		auditSet(c, audit.CollectionTarget(updated.ID, updated.Name), audit.CollectionFields(before), audit.CollectionFields(updated))
		return w.record(tx)
	})
	if err := w.done(err); err != nil {
		if handled, sendErr := mapCollectionError(c, err); handled {
			return sendErr
		}
		s.log.Error("failed to update collection", "error", err, "collection_id", id)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to update collection", models.GeneralErrorType)
	}
	return SendSuccess(c, fiber.StatusOK, updated)
}

// handleDeleteCollection removes a shared collection for its owner.
func (s *Server) handleDeleteCollection(c fiber.Ctx) error {
	user := currentUser(c)
	id, err := parseCollectionID(c)
	if err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, err.Error(), models.ValidationErrorType)
	}

	w := s.beginAuditedWrite(c, fiber.StatusOK)
	_, err = core.DeleteCollection(c.Context(), s.store, s.log, id, user.ID, func(tx store.StoreOps, deleted *models.Collection) error {
		auditSet(c, audit.CollectionTarget(deleted.ID, deleted.Name), audit.CollectionFields(deleted), nil)
		return w.record(tx)
	})
	if err := w.done(err); err != nil {
		if handled, sendErr := mapCollectionError(c, err); handled {
			return sendErr
		}
		s.log.Error("failed to delete collection", "error", err, "collection_id", id)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to delete collection", models.GeneralErrorType)
	}
	return SendSuccess(c, fiber.StatusOK, fiber.Map{"message": "Collection deleted"})
}

// handleListCollectionMembers returns members of a collection.
func (s *Server) handleListCollectionMembers(c fiber.Ctx) error {
	id, err := parseCollectionID(c)
	if err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, err.Error(), models.ValidationErrorType)
	}
	members, err := core.ListCollectionMembers(c.Context(), s.store, s.log, id, principalFromLocals(c))
	if err != nil {
		if handled, sendErr := mapCollectionError(c, err); handled {
			return sendErr
		}
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to list members", models.GeneralErrorType)
	}
	return SendSuccess(c, fiber.StatusOK, members)
}

// handleAddCollectionMember invites a user on behalf of the collection owner.
func (s *Server) handleAddCollectionMember(c fiber.Ctx) error {
	user := currentUser(c)
	id, err := parseCollectionID(c)
	if err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, err.Error(), models.ValidationErrorType)
	}
	var req models.AddCollectionMemberRequest
	if err := c.Bind().Body(&req); err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, "Invalid request body", models.ValidationErrorType)
	}
	w := s.beginAuditedWrite(c, fiber.StatusCreated)
	_, err = core.AddCollectionMember(c.Context(), s.store, s.log, id, user.ID, req.UserID, req.Role, func(tx store.StoreOps, added *models.CollectionMember) error {
		if added == nil {
			auditNoChange(c)
		} else {
			auditSet(c, audit.CollectionMemberTarget(id, req.UserID), nil, audit.CollectionMemberFields(added))
		}
		return w.record(tx)
	})
	if err := w.done(err); err != nil {
		if handled, sendErr := mapCollectionError(c, err); handled {
			return sendErr
		}
		if valErr, ok := errors.AsType[*core.ValidationError](err); ok {
			return SendErrorWithType(c, fiber.StatusBadRequest, valErr.Message, models.ValidationErrorType)
		}
		s.log.Error("failed to add collection member", "error", err, "collection_id", id, "user_id", req.UserID)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to add member", models.GeneralErrorType)
	}
	return SendSuccess(c, fiber.StatusCreated, fiber.Map{"message": "Member added"})
}

// handleUpdateCollectionMember changes a direct member's role.
func (s *Server) handleUpdateCollectionMember(c fiber.Ctx) error {
	user := currentUser(c)
	id, err := parseCollectionID(c)
	if err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, err.Error(), models.ValidationErrorType)
	}
	userIDNum, err := strconv.Atoi(c.Params("userID"))
	if err != nil || userIDNum <= 0 {
		return SendErrorWithType(c, fiber.StatusBadRequest, "Invalid user id", models.ValidationErrorType)
	}
	var req struct {
		Role models.CollectionRole `json:"role"`
	}
	if err := c.Bind().Body(&req); err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, "Invalid request body", models.ValidationErrorType)
	}
	target := models.UserID(userIDNum)
	w := s.beginAuditedWrite(c, fiber.StatusOK)
	_, _, err = core.UpdateCollectionMemberRole(c.Context(), s.store, s.log, id, user.ID, target, req.Role, func(tx store.StoreOps, before, after *models.CollectionMember) error {
		if before.Role == after.Role {
			auditNoChange(c)
		} else {
			auditSet(c, audit.CollectionMemberTarget(id, target), audit.CollectionMemberFields(before), audit.CollectionMemberFields(after))
		}
		return w.record(tx)
	})
	if err := w.done(err); err != nil {
		if handled, sendErr := mapCollectionError(c, err); handled {
			return sendErr
		}
		s.log.Error("failed to update collection member role", "error", err, "collection_id", id, "user_id", target)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to update member role", models.GeneralErrorType)
	}
	return SendSuccess(c, fiber.StatusOK, fiber.Map{"message": "Member role updated"})
}

// handleRemoveCollectionMember drops a member.
func (s *Server) handleRemoveCollectionMember(c fiber.Ctx) error {
	user := currentUser(c)
	id, err := parseCollectionID(c)
	if err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, err.Error(), models.ValidationErrorType)
	}
	userIDStr := c.Params("userID")
	userIDNum, err := strconv.Atoi(userIDStr)
	if err != nil || userIDNum <= 0 {
		return SendErrorWithType(c, fiber.StatusBadRequest, "Invalid user id", models.ValidationErrorType)
	}
	w := s.beginAuditedWrite(c, fiber.StatusOK)
	_, err = core.RemoveCollectionMember(c.Context(), s.store, s.log, id, user.ID, models.UserID(userIDNum), func(tx store.StoreOps, removed *models.CollectionMember) error {
		if removed == nil {
			auditNoChange(c)
		} else {
			auditSet(c, audit.CollectionMemberTarget(id, removed.UserID), audit.CollectionMemberFields(removed), nil)
		}
		return w.record(tx)
	})
	if err := w.done(err); err != nil {
		if handled, sendErr := mapCollectionError(c, err); handled {
			return sendErr
		}
		s.log.Error("failed to remove collection member", "error", err, "collection_id", id, "user_id", userIDNum)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to remove member", models.GeneralErrorType)
	}
	return SendSuccess(c, fiber.StatusOK, fiber.Map{"message": "Member removed"})
}

// handleListCollectionTeams returns the teams a collection is shared with.
func (s *Server) handleListCollectionTeams(c fiber.Ctx) error {
	id, err := parseCollectionID(c)
	if err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, err.Error(), models.ValidationErrorType)
	}
	teams, err := core.ListCollectionTeams(c.Context(), s.store, s.log, id, principalFromLocals(c))
	if err != nil {
		if handled, sendErr := mapCollectionError(c, err); handled {
			return sendErr
		}
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to list teams", models.GeneralErrorType)
	}
	return SendSuccess(c, fiber.StatusOK, teams)
}

// handleAddCollectionTeam shares a collection with a team.
func (s *Server) handleAddCollectionTeam(c fiber.Ctx) error {
	id, err := parseCollectionID(c)
	if err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, err.Error(), models.ValidationErrorType)
	}
	var req models.AddCollectionTeamRequest
	if err := c.Bind().Body(&req); err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, "Invalid request body", models.ValidationErrorType)
	}
	if req.TeamID <= 0 {
		return SendErrorWithType(c, fiber.StatusBadRequest, "Invalid team id", models.ValidationErrorType)
	}
	w := s.beginAuditedWrite(c, fiber.StatusCreated)
	_, err = core.AddCollectionTeam(c.Context(), s.store, s.log, id, principalFromLocals(c), req.TeamID, func(tx store.StoreOps, added bool) error {
		if added {
			auditSet(c, audit.CollectionTeamTarget(id, req.TeamID), nil, audit.CollectionTeamFields(id, req.TeamID))
		} else {
			auditNoChange(c)
		}
		return w.record(tx)
	})
	if err := w.done(err); err != nil {
		if handled, sendErr := mapCollectionError(c, err); handled {
			return sendErr
		}
		s.log.Error("failed to add collection team", "error", err, "collection_id", id, "team_id", req.TeamID)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to share collection with team", models.GeneralErrorType)
	}
	return SendSuccess(c, fiber.StatusCreated, fiber.Map{"message": "Team added"})
}

// handleRemoveCollectionTeam removes a team share.
func (s *Server) handleRemoveCollectionTeam(c fiber.Ctx) error {
	user := currentUser(c)
	id, err := parseCollectionID(c)
	if err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, err.Error(), models.ValidationErrorType)
	}
	teamID, err := parsePositiveIntParam(c, "teamID")
	if err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, "Invalid team id", models.ValidationErrorType)
	}
	w := s.beginAuditedWrite(c, fiber.StatusOK)
	_, err = core.RemoveCollectionTeam(c.Context(), s.store, s.log, id, user.ID, models.TeamID(teamID), func(tx store.StoreOps, removed bool) error {
		if removed {
			auditSet(c, audit.CollectionTeamTarget(id, models.TeamID(teamID)), audit.CollectionTeamFields(id, models.TeamID(teamID)), nil)
		} else {
			auditNoChange(c)
		}
		return w.record(tx)
	})
	if err := w.done(err); err != nil {
		if handled, sendErr := mapCollectionError(c, err); handled {
			return sendErr
		}
		s.log.Error("failed to remove collection team", "error", err, "collection_id", id, "team_id", teamID)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to remove team", models.GeneralErrorType)
	}
	return SendSuccess(c, fiber.StatusOK, fiber.Map{"message": "Team removed"})
}

// handleListCollectionItems returns items with the runnable flag.
func (s *Server) handleListCollectionItems(c fiber.Ctx) error {
	user := currentUser(c)
	id, err := parseCollectionID(c)
	if err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, err.Error(), models.ValidationErrorType)
	}
	items, err := core.ListCollectionItems(c.Context(), s.store, s.log, id, user.ID)
	if err != nil {
		if handled, sendErr := mapCollectionError(c, err); handled {
			return sendErr
		}
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to list items", models.GeneralErrorType)
	}
	// Per-item edit/delete hints for the Library UI.
	p := principalFromLocals(c)
	for i := range items {
		s.enrichSavedQueryPermissions(c, &items[i].Query, p)
	}
	return SendSuccess(c, fiber.StatusOK, items)
}

// parseQueryIDParam reads the :queryID route parameter.
func parseQueryIDParam(c fiber.Ctx) (int, error) {
	id, err := strconv.Atoi(c.Params("queryID"))
	if err != nil || id <= 0 {
		return 0, errors.New("invalid query id")
	}
	return id, nil
}

// handleAddCollectionItem links a saved query. An omitted kind is a pin. 201
// carries a new link, 200 the stored link on a repeated POST of the same
// kind, and 409 means a link of the other kind exists.
func (s *Server) handleAddCollectionItem(c fiber.Ctx) error {
	id, err := parseCollectionID(c)
	if err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, err.Error(), models.ValidationErrorType)
	}
	req := models.AddCollectionItemRequest{Kind: models.CollectionLinkPin}
	if err := c.Bind().Body(&req); err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, "Invalid request body", models.ValidationErrorType)
	}
	w := s.beginAuditedWrite(c, fiber.StatusCreated)
	link, created, err := core.AddCollectionItem(c.Context(), s.store, s.log, id, principalFromLocals(c), req.SavedQueryID, req.SortOrder, req.Kind, func(tx store.StoreOps, link *models.CollectionItemLink, created bool) error {
		if created {
			auditSet(c, audit.CollectionItemTarget(id, req.SavedQueryID), nil, audit.CollectionItemFields(link))
		} else {
			auditNoChange(c)
		}
		return w.record(tx)
	})
	if err := w.done(err); err != nil {
		if handled, sendErr := mapCollectionError(c, err); handled {
			return sendErr
		}
		s.log.Error("failed to add collection item", "error", err, "collection_id", id, "saved_query_id", req.SavedQueryID)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to add item", models.GeneralErrorType)
	}
	status := fiber.StatusOK
	if created {
		status = fiber.StatusCreated
	}
	return SendSuccess(c, status, link)
}

// handleUpdateCollectionItem converts a link between pin and managed. The
// body must carry the kind.
func (s *Server) handleUpdateCollectionItem(c fiber.Ctx) error {
	id, err := parseCollectionID(c)
	if err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, err.Error(), models.ValidationErrorType)
	}
	queryID, err := parseQueryIDParam(c)
	if err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, "Invalid query id", models.ValidationErrorType)
	}
	var req models.UpdateCollectionItemRequest
	if err := c.Bind().Body(&req); err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, "Invalid request body", models.ValidationErrorType)
	}
	w := s.beginAuditedWrite(c, fiber.StatusOK)
	_, link, err := core.UpdateCollectionItem(c.Context(), s.store, s.log, id, principalFromLocals(c), queryID, req.Kind, func(tx store.StoreOps, before, link *models.CollectionItemLink) error {
		if before == nil {
			auditNoChange(c)
		} else {
			auditSet(c, audit.CollectionItemTarget(id, queryID), audit.CollectionItemFields(before), audit.CollectionItemFields(link))
		}
		return w.record(tx)
	})
	if err := w.done(err); err != nil {
		if handled, sendErr := mapCollectionError(c, err); handled {
			return sendErr
		}
		s.log.Error("failed to update collection item", "error", err, "collection_id", id, "saved_query_id", queryID)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to update item", models.GeneralErrorType)
	}
	return SendSuccess(c, fiber.StatusOK, link)
}

// handleRemoveCollectionItem unlinks a saved query. 404 means no link, 403 a
// managed link the caller may not remove.
func (s *Server) handleRemoveCollectionItem(c fiber.Ctx) error {
	id, err := parseCollectionID(c)
	if err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, err.Error(), models.ValidationErrorType)
	}
	queryID, err := parseQueryIDParam(c)
	if err != nil {
		return SendErrorWithType(c, fiber.StatusBadRequest, "Invalid query id", models.ValidationErrorType)
	}
	w := s.beginAuditedWrite(c, fiber.StatusOK)
	_, err = core.RemoveCollectionItem(c.Context(), s.store, s.log, id, principalFromLocals(c), queryID, func(tx store.StoreOps, removed *models.CollectionItemLink) error {
		auditSet(c, audit.CollectionItemTarget(id, queryID), audit.CollectionItemFields(removed), nil)
		return w.record(tx)
	})
	if err := w.done(err); err != nil {
		if handled, sendErr := mapCollectionError(c, err); handled {
			return sendErr
		}
		s.log.Error("failed to remove collection item", "error", err, "collection_id", id, "saved_query_id", queryID)
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to remove item", models.GeneralErrorType)
	}
	return SendSuccess(c, fiber.StatusOK, fiber.Map{"message": "Item removed"})
}

// handleCollectionLinkReport lists the pins in shared collections, with the
// owners and editors who would get edit when a pin is converted. Admin
// authorization is enforced at the route.
func (s *Server) handleCollectionLinkReport(c fiber.Ctx) error {
	rows, err := core.ListDemotedCollectionLinks(c.Context(), s.store, s.log)
	if err != nil {
		return SendErrorWithType(c, fiber.StatusInternalServerError, "Failed to list collection links", models.GeneralErrorType)
	}
	return SendSuccess(c, fiber.StatusOK, rows)
}
