package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"unicode/utf8"

	"github.com/mr-karan/logchef/internal/core/access"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

var (
	// ErrDashboardNotFound is returned when a dashboard cannot be located.
	ErrDashboardNotFound = errors.New("dashboard not found")
	// ErrInvalidDashboard indicates the request payload failed validation.
	ErrInvalidDashboard = errors.New("invalid dashboard configuration")
	// ErrDashboardForbidden indicates the caller is not authorized to view or
	// mutate the dashboard (or a team/source its panels reference).
	ErrDashboardForbidden = errors.New("not authorized for this dashboard")
	// ErrDashboardConflict means another save moved the dashboard past the
	// revision the client loaded, so this save was not applied.
	ErrDashboardConflict = errors.New("dashboard was modified by someone else")
	// ErrDashboardRevisionRequired means the update body carries no revision,
	// so the server cannot tell which copy the client edited.
	ErrDashboardRevisionRequired = errors.New("dashboard revision is required")
	// ErrDashboardClientStale means a newer client saved the row: a schema 2
	// row got a schema 1 body, or the row uses a feature the writer did not
	// declare. The save would drop state the writer does not know.
	// DashboardClientStaleError carries the detail.
	ErrDashboardClientStale = errors.New("dashboard was saved by a newer client")
	// ErrDashboardListUnavailable means stale list summaries could not be
	// repaired in three passes because saves kept landing; retry shortly.
	ErrDashboardListUnavailable = errors.New("dashboard list is being repaired")
)

// DashboardClientStaleError refuses a save that would drop state its client
// does not know. Detail completes the sentence "A newer Logchef saved this
// dashboard, and <Detail>."
type DashboardClientStaleError struct {
	Detail string
}

func (e *DashboardClientStaleError) Error() string {
	return ErrDashboardClientStale.Error() + ": " + e.Detail
}

func (e *DashboardClientStaleError) Is(target error) bool {
	return target == ErrDashboardClientStale
}

const (
	// dashboardSummaryPageSize is the id-ordered batch of the stale scan.
	dashboardSummaryPageSize = 50
	// dashboardListRepairPasses bounds the repair-then-list loop.
	dashboardListRepairPasses = 3
)

// dashboardText trims and bounds a dashboard's name and description.
func dashboardText(rawName, rawDescription string) (name, description string, err error) {
	name = strings.TrimSpace(rawName)
	description = strings.TrimSpace(rawDescription)
	if name == "" {
		return "", "", fmt.Errorf("%w: name is required", ErrInvalidDashboard)
	}
	if n := utf8.RuneCountInString(name); n > models.MaxDashboardNameRunes {
		return "", "", fmt.Errorf("%w: name is %d characters, exceeds the %d character limit", ErrInvalidDashboard, n, models.MaxDashboardNameRunes)
	}
	if n := utf8.RuneCountInString(description); n > models.MaxDashboardDescriptionRunes {
		return "", "", fmt.Errorf("%w: description is %d characters, exceeds the %d character limit", ErrInvalidDashboard, n, models.MaxDashboardDescriptionRunes)
	}
	return name, description, nil
}

// prepareDashboardPanels validates a request blob and returns the bytes to
// store.
func prepareDashboardPanels(raw json.RawMessage) (json.RawMessage, error) {
	stored, err := models.CanonicalDashboardPanels(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidDashboard, err)
	}
	return stored, nil
}

// CreateDashboard validates and persists a new dashboard owned by the caller.
// It rejects panels that reference nonexistent teams/sources (B4) and, for
// callers without global admin rights, teams the caller does not belong to (B2).
func CreateDashboard(ctx context.Context, db store.StoreOps, log *slog.Logger, p access.Principal, req *models.CreateDashboardRequest) (*models.Dashboard, error) {
	if req == nil || p.User == nil {
		return nil, ErrInvalidDashboard
	}
	name, description, err := dashboardText(req.Name, req.Description)
	if err != nil {
		return nil, err
	}
	stored, err := prepareDashboardPanels(req.Panels)
	if err != nil {
		return nil, err
	}
	roles, err := dashboardTeamRoles(ctx, db, p)
	if err != nil {
		return nil, err
	}
	if err := verifyDashboardPanelRefs(ctx, db, p, roles, stored); err != nil {
		return nil, err
	}

	owner := p.User.ID
	dashboard := &models.Dashboard{
		Name:        name,
		Description: description,
		PanelsJSON:  stored,
		CreatedBy:   &owner,
	}
	if err := db.CreateDashboard(ctx, dashboard); err != nil {
		log.Error("failed to create dashboard", "error", err, "created_by", owner)
		return nil, fmt.Errorf("failed to create dashboard: %w", err)
	}
	log.Info("dashboard created", "dashboard_id", dashboard.ID, "created_by", owner)
	return dashboard, nil
}

// verifyDashboardPanelRefs enforces the panel team/source authorization and
// integrity rules shared by create and update:
//
//   - B4 (dangling refs): every panel's team_id and source_id must exist, and
//     the source must be linked to the team.
//   - B2 (cross-team access): a non-admin caller must be a member of every team
//     a panel references (membership + the team↔source link together imply the
//     caller can reach the source).
//
// Global admins (not through OAuth, Ask Chef, or a scheduled report) bypass
// the membership check (B2) but not the existence check (B4) — a dangling
// reference is a data-integrity problem regardless of role.
func verifyDashboardPanelRefs(ctx context.Context, db store.StoreOps, p access.Principal, roles teamRoles, raw json.RawMessage) error {
	refs, err := models.DashboardPanelRefs(raw)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidDashboard, err)
	}
	if len(refs) == 0 {
		return nil
	}

	admin := p.RequireGlobalAdmin() == nil
	for _, ref := range refs {
		teamID := models.TeamID(ref.TeamID)
		sourceID := models.SourceID(ref.SourceID)

		if _, err := db.GetTeam(ctx, teamID); err != nil {
			if models.IsNotFound(err) {
				return fmt.Errorf("%w: panel %q references team %d which does not exist", ErrInvalidDashboard, ref.PanelID, ref.TeamID)
			}
			return fmt.Errorf("failed to verify team %d: %w", ref.TeamID, err)
		}
		if _, err := db.GetSource(ctx, sourceID); err != nil {
			if models.IsNotFound(err) {
				return fmt.Errorf("%w: panel %q references source %d which does not exist", ErrInvalidDashboard, ref.PanelID, ref.SourceID)
			}
			return fmt.Errorf("failed to verify source %d: %w", ref.SourceID, err)
		}
		linked, err := db.TeamHasSource(ctx, teamID, sourceID)
		if err != nil {
			return fmt.Errorf("failed to verify team/source link: %w", err)
		}
		if !linked {
			return fmt.Errorf("%w: panel %q references source %d which is not linked to team %d", ErrInvalidDashboard, ref.PanelID, ref.SourceID, ref.TeamID)
		}
		if !admin {
			if _, ok := roles[teamID]; !ok {
				return fmt.Errorf("%w: you are not a member of team %d referenced by panel %q", ErrDashboardForbidden, ref.TeamID, ref.PanelID)
			}
		}
	}
	return nil
}

// teamRoles maps each team the caller belongs to onto their role in it.
type teamRoles map[models.TeamID]models.TeamRole

// dashboardTeamRoles loads the caller's current team roles in one read. A
// global admin passes every team check without one, so it is nil for them.
func dashboardTeamRoles(ctx context.Context, db store.StoreOps, p access.Principal) (teamRoles, error) {
	if p.RequireGlobalAdmin() == nil {
		return nil, nil
	}
	teams, err := db.ListTeamsForUser(ctx, p.User.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to load caller teams: %w", err)
	}
	roles := make(teamRoles, len(teams))
	for _, t := range teams {
		roles[t.ID] = t.Role
	}
	return roles, nil
}

// memberOfAny reports whether the caller belongs to any of teamIDs.
func (r teamRoles) memberOfAny(teamIDs []int) bool {
	for _, id := range teamIDs {
		if _, ok := r[models.TeamID(id)]; ok {
			return true
		}
	}
	return false
}

// editsEvery reports whether the caller is a team owner, admin or editor of
// every one of teamIDs, and there is at least one. A dashboard with no query
// panel belongs to no team, so only its creator and global admins edit it.
func (r teamRoles) editsEvery(teamIDs []int) bool {
	if len(teamIDs) == 0 {
		return false
	}
	for _, id := range teamIDs {
		switch r[models.TeamID(id)] {
		case models.TeamRoleOwner, models.TeamRoleAdmin, models.TeamRoleEditor:
		default:
			return false
		}
	}
	return true
}

func panelRefTeamIDs(refs []models.DashboardPanelRef) []int {
	ids := make([]int, len(refs))
	for i, ref := range refs {
		ids[i] = ref.TeamID
	}
	return ids
}

// GetDashboard retrieves a single stored dashboard row by id.
func GetDashboard(ctx context.Context, db store.StoreOps, log *slog.Logger, id int) (*models.Dashboard, error) {
	dashboard, err := db.GetDashboard(ctx, id)
	if err != nil {
		if models.IsNotFound(err) {
			return nil, ErrDashboardNotFound
		}
		log.Error("failed to get dashboard", "dashboard_id", id, "error", err)
		return nil, fmt.Errorf("failed to get dashboard: %w", err)
	}
	return dashboard, nil
}

// ListDashboards returns the summaries of the dashboards visible to user,
// newest-updated first, from the derived columns and never from a blob.
//
// Visibility (finding B1): a dashboard is visible to its creator, to global
// admins, and to members of any team its query panels reference. A corrupt
// row has no team ids, so only its creator and admins see it.
//
// A stale summary (an older writer, or an older derivation) is repaired before
// visibility applies. Saves that keep landing between the repair and the list
// query bound the loop; after three passes the list is unavailable.
func ListDashboards(ctx context.Context, db store.StoreOps, log *slog.Logger, p access.Principal) ([]*models.DashboardSummary, error) {
	if p.User == nil {
		return nil, ErrDashboardForbidden
	}
	var rows []*models.DashboardSummary
	for range dashboardListRepairPasses {
		if _, err := BackfillDashboardSummaries(ctx, db, log); err != nil {
			return nil, err
		}
		listed, err := db.ListDashboardSummaries(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to list dashboards: %w", err)
		}
		if !anySummaryStale(listed) {
			rows = listed
			break
		}
	}
	if rows == nil {
		return nil, ErrDashboardListUnavailable
	}

	roles, err := dashboardTeamRoles(ctx, db, p)
	if err != nil {
		return nil, err
	}

	visible := make([]*models.DashboardSummary, 0, len(rows))
	for _, s := range rows {
		s.CanDelete = DashboardCreatorOrAdmin(s.CreatedBy, p)
		if !s.CanDelete && !roles.memberOfAny(s.PanelTeamIDs) {
			continue
		}
		// The list reads no blob, so it cannot see a panel locked by an
		// unlinked source; the detail and the save check that.
		s.CanEdit = s.CanDelete || roles.editsEvery(s.PanelTeamIDs)
		// A report is visible to its owner, admins and its recipients, so
		// a viewer who cannot delete the dashboard does not learn how many
		// reports it has.
		if !s.CanDelete {
			s.ReportCount = 0
		}
		visible = append(visible, s)
	}
	return visible, nil
}

func anySummaryStale(rows []*models.DashboardSummary) bool {
	for _, s := range rows {
		if s.Stale() {
			return true
		}
	}
	return false
}

// BackfillDashboardSummaries recomputes the derived columns of every stale
// dashboard row in id-ordered batches, conditionally on the revision read.
// It runs at startup after the migrations and before the list, is idempotent
// (a second run writes nothing) and reports how many rows it wrote. A row
// that fails its schema validator is marked corrupt and the run goes on.
func BackfillDashboardSummaries(ctx context.Context, db store.StoreOps, log *slog.Logger) (int, error) {
	repaired := 0
	afterID := 0
	for {
		page, err := db.ListStaleDashboardSummaryInputs(ctx, afterID, dashboardSummaryPageSize)
		if err != nil {
			return repaired, fmt.Errorf("failed to scan stale dashboard summaries: %w", err)
		}
		if len(page) == 0 {
			return repaired, nil
		}
		for _, row := range page {
			summary := models.SummarizeDashboardPanels(row.PanelsJSON)
			if summary.Corrupt {
				log.Warn("dashboard panel blob fails validation; marking it corrupt", "dashboard_id", row.ID, "revision", row.Revision)
			}
			n, err := db.RepairDashboardSummary(ctx, row.ID, row.Revision, summary)
			if err != nil {
				return repaired, fmt.Errorf("failed to repair dashboard %d summary: %w", row.ID, err)
			}
			repaired += int(n)
		}
		afterID = page[len(page)-1].ID
	}
}

// lockedDashboardPanels returns the ids of the query panels in panels whose
// source the viewer cannot reach.
func lockedDashboardPanels(ctx context.Context, db store.StoreOps, p access.Principal, roles teamRoles, refs []models.DashboardPanelRef) (map[string]struct{}, error) {
	if p.RequireGlobalAdmin() == nil {
		return nil, nil
	}
	type teamSource struct {
		team   models.TeamID
		source models.SourceID
	}
	linked := make(map[teamSource]bool)
	locked := make(map[string]struct{})
	for _, ref := range refs {
		pair := teamSource{models.TeamID(ref.TeamID), models.SourceID(ref.SourceID)}
		if _, member := roles[pair.team]; !member {
			locked[ref.PanelID] = struct{}{}
			continue
		}
		hasAccess, checked := linked[pair]
		if !checked {
			var err error
			if hasAccess, err = db.TeamHasSource(ctx, pair.team, pair.source); err != nil {
				return nil, fmt.Errorf("failed to check panel source access: %w", err)
			}
			linked[pair] = hasAccess
		}
		if !hasAccess {
			locked[ref.PanelID] = struct{}{}
		}
	}
	return locked, nil
}

// ViewDashboard is UserCanViewDashboard and BuildDashboardResponse on one read
// of the caller's team roles. A caller who may not view the dashboard gets
// ErrDashboardForbidden.
func ViewDashboard(ctx context.Context, db store.StoreOps, p access.Principal, client models.DashboardClient, dashboard *models.Dashboard) (*models.DashboardResponse, error) {
	canView, roles, err := dashboardVisibility(ctx, db, p, dashboard)
	if err != nil {
		return nil, err
	}
	if !canView {
		return nil, ErrDashboardForbidden
	}
	return buildDashboardResponse(ctx, db, p, roles, client, dashboard)
}

// BuildDashboardResponse shapes a stored row for one caller and one client. It
// is the only path from a stored blob to a response: it serves the stub for a
// stored feature this server does not know, reports a corrupt blob with its
// raw bytes, upgrades a schema 1 blob for a schema 2 client, serves the stub
// to a schema 1 client on a schema 2 row, computes the caller's locked panels
// from their current source access, redacts them and sets can_edit. The
// caller has already passed UserCanViewDashboard.
func BuildDashboardResponse(ctx context.Context, db store.StoreOps, log *slog.Logger, p access.Principal, client models.DashboardClient, dashboard *models.Dashboard) (*models.DashboardResponse, error) {
	return buildDashboardResponse(ctx, db, p, nil, client, dashboard)
}

// buildDashboardResponse loads the caller's team roles when roles is nil.
func buildDashboardResponse(ctx context.Context, db store.StoreOps, p access.Principal, roles teamRoles, client models.DashboardClient, dashboard *models.Dashboard) (*models.DashboardResponse, error) {
	resp := &models.DashboardResponse{
		ID:             dashboard.ID,
		Name:           dashboard.Name,
		Description:    dashboard.Description,
		CreatedBy:      dashboard.CreatedBy,
		CreatedByName:  dashboard.CreatedByName,
		CreatedByEmail: dashboard.CreatedByEmail,
		Revision:       dashboard.Revision,
		CanEdit:        DashboardCreatorOrAdmin(dashboard.CreatedBy, p),
		Timestamps:     dashboard.Timestamps,
	}
	if len(models.DashboardPanelsUnknownFeatures(dashboard.PanelsJSON)) > 0 {
		return dashboardStub(resp), nil
	}
	if err := models.ValidateDashboardPanels(dashboard.PanelsJSON); err != nil {
		resp.Corrupt = true
		resp.RawPanelsJSON = string(dashboard.PanelsJSON)
		return resp, nil //nolint:nilerr // a corrupt blob is a response, not a failure
	}
	stored, _ := models.DashboardPanelsSchema(dashboard.PanelsJSON)
	panels := dashboard.PanelsJSON
	switch {
	case client.Schema == models.DashboardPanelsVersion && stored == models.DashboardPanelsVersion2:
		return dashboardStub(resp), nil
	case client.Schema == models.DashboardPanelsVersion2 && stored == models.DashboardPanelsVersion:
		upgraded, err := models.UpgradeDashboardPanels(panels)
		if err != nil {
			return nil, fmt.Errorf("failed to upgrade dashboard panels: %w", err)
		}
		panels = upgraded
	}
	refs, err := models.DashboardPanelRefs(panels)
	if err != nil {
		return nil, fmt.Errorf("failed to read panel references: %w", err)
	}
	if roles == nil {
		if roles, err = dashboardTeamRoles(ctx, db, p); err != nil {
			return nil, err
		}
	}
	locked, err := lockedDashboardPanels(ctx, db, p, roles, refs)
	if err != nil {
		return nil, err
	}
	resp.CanEdit = resp.CanEdit || canEditSharedDashboard(roles, refs, locked)
	redacted, err := models.RedactDashboardPanels(panels, locked)
	if err != nil {
		return nil, fmt.Errorf("failed to redact dashboard panels: %w", err)
	}
	for _, feature := range models.DashboardPanelsStoredFeatures(panels) {
		if !client.Supports(feature) {
			resp.CanEdit = false
		}
	}
	resp.Panels = redacted
	return resp, nil
}

// dashboardStub fills the response a client gets for a blob it cannot read:
// the empty schema 1 blob, panels_corrupt, min_schema and no edit rights.
func dashboardStub(resp *models.DashboardResponse) *models.DashboardResponse {
	resp.Panels = models.EmptyDashboardPanelsJSON()
	resp.PanelsCorrupt = true
	resp.MinSchema = models.DashboardPanelsVersion2
	resp.CanEdit = false
	return resp
}

// UserCanViewDashboard reports whether p may view dashboard under the B1
// visibility model: creator, global admin (not through OAuth, Ask Chef, or a
// scheduled report), or a member of any team referenced by the panels. A
// corrupt row is visible only to its creator and admins.
func UserCanViewDashboard(ctx context.Context, db store.StoreOps, p access.Principal, dashboard *models.Dashboard) (bool, error) {
	canView, _, err := dashboardVisibility(ctx, db, p, dashboard)
	return canView, err
}

// dashboardVisibility decides UserCanViewDashboard and returns the caller's
// team roles, or nil when the decision did not need them.
func dashboardVisibility(ctx context.Context, db store.StoreOps, p access.Principal, dashboard *models.Dashboard) (bool, teamRoles, error) {
	if p.User == nil || dashboard == nil {
		return false, nil, nil
	}
	if DashboardCreatorOrAdmin(dashboard.CreatedBy, p) {
		return true, nil, nil
	}
	// A row with a feature this server does not know is readable enough for
	// visibility; any other row that fails validation is corrupt.
	if len(models.DashboardPanelsUnknownFeatures(dashboard.PanelsJSON)) == 0 {
		if err := models.ValidateDashboardPanels(dashboard.PanelsJSON); err != nil {
			return false, nil, nil //nolint:nilerr // a corrupt blob grants no team-based visibility
		}
	}
	refs, err := models.DashboardPanelRefs(dashboard.PanelsJSON)
	if err != nil || len(refs) == 0 {
		return false, nil, nil //nolint:nilerr // an unreadable blob grants no team-based visibility
	}
	roles, err := dashboardTeamRoles(ctx, db, p)
	if err != nil {
		return false, nil, err
	}
	return roles.memberOfAny(panelRefTeamIDs(refs)), roles, nil
}

func canEditSharedDashboard(roles teamRoles, refs []models.DashboardPanelRef, locked map[string]struct{}) bool {
	return len(locked) == 0 && roles.editsEvery(panelRefTeamIDs(refs))
}

// dashboardWriteContract applies the client schema contract to a save: a
// schema 2 row refuses a schema 1 body, and a row whose stored features the
// writer did not declare refuses the write. It reads the stored row and the
// headers, never the body's features list. A schema 1 or unreadable row takes
// any valid body.
func dashboardWriteContract(existing *models.Dashboard, client models.DashboardClient, body json.RawMessage) error {
	stored, err := models.DashboardPanelsSchema(existing.PanelsJSON)
	if err != nil || stored != models.DashboardPanelsVersion2 {
		return nil //nolint:nilerr // an unreadable row is repaired by any valid body
	}
	if bodySchema, _ := models.DashboardPanelsSchema(body); bodySchema != models.DashboardPanelsVersion2 {
		return &DashboardClientStaleError{Detail: "it was saved as panel schema 2 while this save is schema 1"}
	}
	var missing []string
	for _, name := range models.DashboardPanelsStoredFeatures(existing.PanelsJSON) {
		if !client.Supports(name) {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return &DashboardClientStaleError{Detail: fmt.Sprintf("it uses %s, which this client does not declare", strings.Join(missing, ", "))}
	}
	return nil
}

// UpdateDashboard authorizes and saves against the client revision in one
// transaction, applying the client schema contract before the
// compare-and-swap so a stale write cannot slip in between a newer save and
// its commit. It returns the dashboard before and after the save; the
// compare-and-swap proves that before is the row the save replaced.
// record, when set, runs last in the transaction with the result.
func UpdateDashboard(ctx context.Context, db store.Store, log *slog.Logger, id int, p access.Principal, client models.DashboardClient, req *models.UpdateDashboardRequest,
	record func(tx store.StoreOps, before, updated *models.Dashboard) error,
) (before, updated *models.Dashboard, err error) {
	if req == nil || p.User == nil {
		return nil, nil, ErrInvalidDashboard
	}
	if req.Revision == nil {
		return nil, nil, ErrDashboardRevisionRequired
	}
	name, description, err := dashboardText(req.Name, req.Description)
	if err != nil {
		return nil, nil, err
	}
	stored, err := prepareDashboardPanels(req.Panels)
	if err != nil {
		return nil, nil, err
	}

	err = db.WithTx(ctx, thenRecord(func(tx store.StoreOps) error {
		existing, err := dashboardForSave(ctx, tx, p, id)
		if err != nil {
			return err
		}
		roles, err := dashboardTeamRoles(ctx, tx, p)
		if err != nil {
			return err
		}
		if err := authorizeDashboardSave(ctx, tx, p, roles, existing, stored); err != nil {
			return err
		}
		if err := dashboardWriteContract(existing, client, stored); err != nil {
			return err
		}
		// Bind authorization and the audit preimage to the revision used by the CAS.
		if existing.Revision != *req.Revision {
			return ErrDashboardConflict
		}
		if err := verifyDashboardPanelRefs(ctx, tx, p, roles, stored); err != nil {
			return err
		}

		if err := checkOutbound(ctx, tx, p, existing); err != nil {
			return err
		}
		prior := *existing
		before = &prior
		existing.Name = name
		existing.Description = description
		existing.PanelsJSON = stored
		existing.Revision = *req.Revision
		if err := tx.UpdateDashboard(ctx, existing); err != nil {
			switch {
			case models.IsConflict(err):
				return ErrDashboardConflict
			case models.IsNotFound(err):
				return ErrDashboardNotFound
			default:
				return fmt.Errorf("failed to update dashboard: %w", err)
			}
		}

		updated, err = tx.GetDashboard(ctx, id)
		if err != nil {
			return fmt.Errorf("failed to reload dashboard: %w", err)
		}
		return nil
	}, func(tx store.StoreOps) error {
		if record == nil {
			return nil
		}
		return record(tx, before, updated)
	}))
	if err != nil {
		return nil, nil, err
	}
	return before, updated, nil
}

func dashboardForSave(ctx context.Context, tx store.StoreOps, p access.Principal, id int) (*models.Dashboard, error) {
	// Lock the dashboard before reading its report dependencies. On Postgres
	// this waits for any report insert already holding a key share lock.
	load := tx.GetDashboard
	if p.Method == access.AuthOAuth {
		load = tx.GetDashboardForUpdate
	}
	d, err := load(ctx, id)
	if models.IsNotFound(err) {
		return nil, ErrDashboardNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("failed to load dashboard: %w", err)
	}
	return d, nil
}

func authorizeDashboardSave(ctx context.Context, tx store.StoreOps, p access.Principal, roles teamRoles, existing *models.Dashboard, proposed json.RawMessage) error {
	if p.RequireGlobalAdmin() == nil {
		return nil
	}
	creator := DashboardCreatorOrAdmin(existing.CreatedBy, p)
	if err := models.ValidateDashboardPanels(existing.PanelsJSON); err != nil {
		if creator {
			return nil
		}
		return ErrDashboardForbidden
	}
	storedRefs, err := models.DashboardPanelRefs(existing.PanelsJSON)
	if err != nil {
		return fmt.Errorf("failed to read stored panel references: %w", err)
	}
	locked, err := lockedDashboardPanels(ctx, tx, p, roles, storedRefs)
	if err != nil {
		return err
	}
	if !creator && !canEditSharedDashboard(roles, storedRefs, locked) {
		return ErrDashboardForbidden
	}
	proposedRefs, err := models.DashboardPanelRefs(proposed)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidDashboard, err)
	}
	if creator {
		for _, ref := range proposedRefs {
			if _, wasLocked := locked[ref.PanelID]; wasLocked {
				return fmt.Errorf("%w: remove locked panels before saving", ErrDashboardForbidden)
			}
		}
		return nil
	}
	if len(proposedRefs) == 0 {
		return fmt.Errorf("%w: keep at least one query panel so the dashboard stays shared with a team", ErrDashboardForbidden)
	}
	if !roles.editsEvery(panelRefTeamIDs(proposedRefs)) {
		return fmt.Errorf("%w: editing a dashboard you did not create needs the owner, admin or editor role in every team its query panels use", ErrDashboardForbidden)
	}
	return nil
}

// DeleteDashboard removes a dashboard by id. It returns the row it deleted,
// read under the row lock of the delete, and the number of reports the
// delete removed with it.
// record, when set, runs last in the transaction with the result.
func DeleteDashboard(ctx context.Context, db store.Store, log *slog.Logger, p access.Principal, id int,
	record func(tx store.StoreOps, deleted *models.Dashboard, reports int) error,
) (*models.Dashboard, int, error) {
	var deleted *models.Dashboard
	var reports int
	err := db.WithTx(ctx, thenRecord(func(tx store.StoreOps) error {
		var err error
		if deleted, err = tx.GetDashboardForUpdate(ctx, id); err != nil {
			return err
		}
		if err := checkOutbound(ctx, tx, p, deleted); err != nil {
			return err
		}
		if reports, err = tx.DeleteDashboardReports(ctx, id); err != nil {
			return err
		}
		return tx.DeleteDashboard(ctx, id)
	}, func(tx store.StoreOps) error {
		if record == nil {
			return nil
		}
		return record(tx, deleted, reports)
	}))
	if err != nil {
		if models.IsNotFound(err) {
			return nil, 0, ErrDashboardNotFound
		}
		log.Error("failed to delete dashboard", "dashboard_id", id, "error", err)
		return nil, 0, fmt.Errorf("failed to delete dashboard: %w", err)
	}
	return deleted, reports, nil
}

// DashboardCreatorOrAdmin grants delete access and permits editing without a
// team role. Delegated principals (OAuth, Ask Chef, scheduled reports) never
// pass as global admins.
func DashboardCreatorOrAdmin(createdBy *models.UserID, p access.Principal) bool {
	if p.User == nil {
		return false
	}
	if p.RequireGlobalAdmin() == nil {
		return true
	}
	return createdBy != nil && *createdBy == p.User.ID
}
