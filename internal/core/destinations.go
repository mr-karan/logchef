package core

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/mr-karan/logchef/internal/core/access"
	"github.com/mr-karan/logchef/internal/notify"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

var (
	// ErrDestinationNotFound is returned for a missing destination.
	ErrDestinationNotFound = errors.New("notification destination not found")
	// ErrInvalidDestination wraps a validation failure; the message names the field.
	ErrInvalidDestination = errors.New("invalid notification destination")
	// ErrDestinationForbidden is returned when the caller may not create,
	// change or use the destination.
	ErrDestinationForbidden = errors.New("not allowed for this notification destination")
	// ErrDestinationInUse is returned on delete while rules use the destination.
	ErrDestinationInUse = errors.New("notification destination is in use")
)

const (
	// MaxDestinationsPerRule bounds the destinations of one alert rule.
	MaxDestinationsPerRule = 10
	// MaxTeamDestinations bounds the destinations of one team.
	MaxTeamDestinations      = 100
	maxDestinationNameLength = 200
)

// teamRole returns the user's role in the team, or "" for a non-member.
func teamRole(ctx context.Context, db store.StoreOps, teamID models.TeamID, userID models.UserID) (models.TeamRole, error) {
	member, err := db.GetTeamMember(ctx, teamID, userID)
	if err != nil {
		return "", fmt.Errorf("failed to check team membership: %w", err)
	}
	if member == nil {
		return "", nil
	}
	return member.Role, nil
}

// CanUseDestination reports whether the user may put the destination on a
// rule: the creator of a private one, the members of a team one, everyone
// for a global one.
func CanUseDestination(ctx context.Context, db store.StoreOps, user *models.User, d *models.NotificationDestination) (bool, error) {
	switch d.Scope {
	case models.DestinationScopeGlobal:
		return true, nil
	case models.DestinationScopePrivate:
		return d.CreatedBy != nil && *d.CreatedBy == user.ID, nil
	case models.DestinationScopeTeam:
		role, err := teamRole(ctx, db, *d.TeamID, user.ID)
		return role != "", err
	}
	return false, nil
}

// canEditDestination: global admins edit everything (not through OAuth,
// Ask Chef, or a scheduled report); the creator edits a private or team
// destination; team owners and admins edit a team one.
func canEditDestination(ctx context.Context, db store.StoreOps, p access.Principal, d *models.NotificationDestination) (bool, error) {
	if p.User == nil {
		return false, nil
	}
	if p.RequireGlobalAdmin() == nil {
		return true, nil
	}
	if d.Scope == models.DestinationScopeGlobal {
		return false, nil
	}
	if d.CreatedBy != nil && *d.CreatedBy == p.User.ID {
		return true, nil
	}
	if d.Scope == models.DestinationScopeTeam {
		role, err := teamRole(ctx, db, *d.TeamID, p.User.ID)
		return role == models.TeamRoleOwner || role == models.TeamRoleAdmin, err
	}
	return false, nil
}

// canCreateInScope: anyone creates a private destination, a team owner, admin
// or editor a team one, a global admin (not through OAuth, Ask Chef, or a
// scheduled report) a global one.
func canCreateInScope(ctx context.Context, db store.StoreOps, p access.Principal, scope models.DestinationScope, teamID *models.TeamID) (bool, error) {
	if p.User == nil {
		return false, nil
	}
	if p.RequireGlobalAdmin() == nil {
		return true, nil
	}
	switch scope {
	case models.DestinationScopePrivate:
		return true, nil
	case models.DestinationScopeTeam:
		role, err := teamRole(ctx, db, *teamID, p.User.ID)
		return role == models.TeamRoleOwner || role == models.TeamRoleAdmin || role == models.TeamRoleEditor, err
	case models.DestinationScopeGlobal:
		return false, nil
	}
	return false, nil
}

func invalidDestination(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidDestination, fmt.Sprintf(format, args...))
}

// buildDestination validates req into d. existing is nil on create. A blank
// secret on update keeps the stored one.
func buildDestination(ctx context.Context, db store.StoreOps, p access.Principal, req *models.DestinationRequest, existing *models.NotificationDestination) (*models.NotificationDestination, error) {
	if p.User == nil {
		return nil, ErrDestinationForbidden
	}
	d := &models.NotificationDestination{IsActive: true}
	if existing != nil {
		*d = *existing
		if req.Type != "" && req.Type != existing.Type {
			return nil, invalidDestination("type cannot change; create a new destination")
		}
	} else {
		d.Type = req.Type
		d.CreatedBy = &p.User.ID
	}
	if req.IsActive != nil {
		d.IsActive = *req.IsActive
	}
	d.Name = strings.TrimSpace(req.Name)
	if d.Name == "" || len(d.Name) > maxDestinationNameLength {
		return nil, invalidDestination("name is required and has at most %d characters", maxDestinationNameLength)
	}

	if err := applyDestinationScope(ctx, db, d, req); err != nil {
		return nil, err
	}
	if err := applyDestinationConfig(ctx, db, p, d, req, existing); err != nil {
		return nil, err
	}
	return d, nil
}

// applyDestinationScope sets and checks the scope and team of d.
func applyDestinationScope(ctx context.Context, db store.StoreOps, d *models.NotificationDestination, req *models.DestinationRequest) error {
	d.Scope, d.TeamID = req.Scope, req.TeamID
	switch d.Scope {
	case models.DestinationScopePrivate, models.DestinationScopeGlobal:
		if d.TeamID != nil {
			return invalidDestination("team_id is set only for scope team")
		}
	case models.DestinationScopeTeam:
		if d.TeamID == nil {
			return invalidDestination("team_id is required for scope team")
		}
		if _, err := db.GetTeam(ctx, *d.TeamID); err != nil {
			if models.IsNotFound(err) {
				return invalidDestination("team_id: team %d not found", *d.TeamID)
			}
			return fmt.Errorf("failed to load team: %w", err)
		}
	default:
		return invalidDestination("scope must be private, team or global")
	}

	return nil
}

// applyDestinationConfig sets and checks the config and secret of d for its
// type.
func applyDestinationConfig(ctx context.Context, db store.StoreOps, p access.Principal, d *models.NotificationDestination, req *models.DestinationRequest, existing *models.NotificationDestination) error {
	switch d.Type {
	case models.DestinationTypeEmail:
		return applyEmailConfig(ctx, db, p, d, req, existing)
	case models.DestinationTypeWebhook:
		if len(req.Config.UserIDs) > 0 || len(req.Config.Addresses) > 0 {
			return invalidDestination("config: a webhook destination has no recipients")
		}
		// An omitted version keeps the stored one; a new destination gets
		// version 2.
		version := req.Config.PayloadVersion
		switch {
		case version == 0 && existing != nil:
			version = existing.Config.PayloadVersion
		case version == 0:
			version = notify.WebhookPayloadV2
		case version != notify.WebhookPayloadV1 && version != notify.WebhookPayloadV2:
			return invalidDestination("config.payload_version must be 1 or 2")
		}
		d.Config = models.DestinationConfig{PayloadVersion: version}
		return applyDestinationSecret(d, req, "webhook URL", notify.ValidateWebhookURL)
	case models.DestinationTypeSlack:
		if len(req.Config.UserIDs) > 0 || len(req.Config.Addresses) > 0 || req.Config.PayloadVersion != 0 {
			return invalidDestination("config: a Slack destination has no settings besides its URL")
		}
		d.Config = models.DestinationConfig{}
		return applyDestinationSecret(d, req, "Slack webhook URL", notify.ValidateSlackWebhookURL)
	case models.DestinationTypePagerDuty:
		if len(req.Config.UserIDs) > 0 || len(req.Config.Addresses) > 0 || req.Config.PayloadVersion != 0 {
			return invalidDestination("config: a PagerDuty destination has no settings besides its routing key")
		}
		d.Config = models.DestinationConfig{}
		return applyDestinationSecret(d, req, "PagerDuty routing key", notify.ValidatePagerDutyRoutingKey)
	case models.DestinationTypeAlertmanager:
		return applyAlertmanagerConfig(d, req, existing)
	default:
		return invalidDestination("type must be email, webhook, slack, pagerduty or alertmanager")
	}
}

// applyAlertmanagerConfig sets the URLs, labels and auth of an Alertmanager
// destination. Its secret is the credential: none without auth, and on update
// a blank one keeps the stored credential while the auth stays the same and
// every URL keeps a scheme and host that a stored URL has, so an edit cannot
// send the stored credential to another host. Reordering or removing URLs, or
// changing a path, keeps it.
func applyAlertmanagerConfig(d *models.NotificationDestination, req *models.DestinationRequest, existing *models.NotificationDestination) error {
	if len(req.Config.UserIDs) > 0 || len(req.Config.Addresses) > 0 || req.Config.PayloadVersion != 0 {
		return invalidDestination("config: an Alertmanager destination has no recipients or payload version")
	}
	config, err := notify.NormalizeAlertmanagerConfig(req.Config)
	if err != nil {
		return invalidDestination("config: %v", err)
	}
	d.Config = config
	secret := strings.TrimSpace(req.Secret)
	switch {
	case config.Auth == models.AlertmanagerAuthNone:
		if secret != "" {
			return invalidDestination("secret: set config.auth to bearer or basic to send a credential")
		}
		d.Secret = ""
	case secret != "":
		if err := notify.ValidateAlertmanagerSecret(config.Auth, secret); err != nil {
			return invalidDestination("secret: %v", err)
		}
		d.Secret = secret
	case existing == nil || existing.Config.Auth != config.Auth || existing.Secret == "" || addsOrigin(existing.Config.URLs, config.URLs):
		return invalidDestination("secret: the %s credential is required", config.Auth)
	}
	return nil
}

// addsOrigin reports whether a URL of next has a scheme and host that no URL
// of prev has. A URL that does not parse counts as new.
func addsOrigin(prev, next []string) bool {
	origin := func(raw string) string {
		u, err := url.Parse(raw)
		if err != nil {
			return ""
		}
		return strings.ToLower(u.Scheme + "://" + u.Host)
	}
	known := make(map[string]bool, len(prev))
	for _, raw := range prev {
		if o := origin(raw); o != "" {
			known[o] = true
		}
	}
	for _, raw := range next {
		if o := origin(raw); o == "" || !known[o] {
			return true
		}
	}
	return false
}

func applyEmailConfig(ctx context.Context, db store.StoreOps, p access.Principal, d *models.NotificationDestination, req *models.DestinationRequest, existing *models.NotificationDestination) error {
	config, err := notify.NormalizeEmailConfig(req.Config)
	if err != nil {
		return invalidDestination("config: %v", err)
	}
	for _, id := range config.UserIDs {
		if _, err := db.GetUser(ctx, id); err != nil {
			if models.IsNotFound(err) {
				return invalidDestination("config.user_ids: user %d not found", id)
			}
			return fmt.Errorf("failed to load user: %w", err)
		}
	}
	addressesChanged := existing == nil || !slices.Equal(existing.Config.Addresses, config.Addresses)
	if len(config.Addresses) > 0 && addressesChanged && p.RequireGlobalAdmin() != nil {
		return fmt.Errorf("%w: only a global admin can add an email address that is not a Logchef user", ErrDestinationForbidden)
	}
	if req.Secret != "" {
		return invalidDestination("secret is not used by an email destination")
	}
	d.Config, d.Secret = config, ""
	return nil
}

// applyDestinationSecret checks and sets a new secret; a blank one keeps the
// stored secret, and a destination needs one.
func applyDestinationSecret(d *models.NotificationDestination, req *models.DestinationRequest, what string, validate func(string) error) error {
	if secret := strings.TrimSpace(req.Secret); secret != "" {
		if err := validate(secret); err != nil {
			return invalidDestination("secret: %v", err)
		}
		d.Secret = secret
	}
	if d.Secret == "" {
		return invalidDestination("secret: the %s is required", what)
	}
	return nil
}

// ListDestinationsForUser lists the destinations the principal can use. Only
// a global admin's session or API token sees every destination; an OAuth,
// assistant, or report principal never does.
func ListDestinationsForUser(ctx context.Context, db store.StoreOps, p access.Principal) ([]*models.NotificationDestination, error) {
	if p.User == nil {
		return nil, ErrDestinationForbidden
	}
	if p.RequireGlobalAdmin() == nil {
		return db.ListNotificationDestinations(ctx)
	}
	return db.ListUsableNotificationDestinations(ctx, p.User.ID)
}

// ListDestinationSummariesForPrincipal lists the destinations the principal
// may use in a rule, without config or secret hints. Only a global admin's
// session or token lists every destination; an OAuth principal never does.
func ListDestinationSummariesForPrincipal(ctx context.Context, db store.StoreOps, p access.Principal) ([]models.DestinationSummary, error) {
	if err := p.Require(models.TokenScopeDestinationsRead); err != nil {
		return nil, err
	}
	list, err := ListDestinationsForUser(ctx, db, p)
	if err != nil {
		return nil, err
	}
	summaries := make([]models.DestinationSummary, len(list))
	for i, d := range list {
		summaries[i] = d.Summary()
	}
	return summaries, nil
}

// CreateDestination creates a destination owned by the caller.
// record, when set, runs last in the transaction with the result.
func CreateDestination(ctx context.Context, db store.Store, p access.Principal, req *models.DestinationRequest,
	record func(tx store.StoreOps, created *models.NotificationDestination) error,
) (*models.NotificationDestination, error) {
	if p.User == nil {
		return nil, ErrDestinationForbidden
	}
	var created *models.NotificationDestination
	err := db.WithTx(ctx, thenRecord(func(tx store.StoreOps) error {
		d, err := buildDestination(ctx, tx, p, req, nil)
		if err != nil {
			return err
		}
		if err := checkScopeChange(ctx, tx, p, d, nil); err != nil {
			return err
		}
		if err := tx.CreateNotificationDestination(ctx, d); err != nil {
			return err
		}
		created = d
		return nil
	}, func(tx store.StoreOps) error {
		if record == nil {
			return nil
		}
		return record(tx, created)
	}))
	return created, err
}

// UpdateDestination changes a destination the principal may edit.
// record, when set, runs last in the transaction with the result.
func UpdateDestination(ctx context.Context, db store.Store, p access.Principal, id models.DestinationID, req *models.DestinationRequest,
	record func(tx store.StoreOps, before, after *models.NotificationDestination) error,
) (before, after *models.NotificationDestination, err error) {
	if p.User == nil {
		return nil, nil, ErrDestinationForbidden
	}
	err = db.WithTx(ctx, thenRecord(func(tx store.StoreOps) error {
		existing, err := loadEditableDestination(ctx, tx, p, id)
		if err != nil {
			return err
		}
		d, err := buildDestination(ctx, tx, p, req, existing)
		if err != nil {
			return err
		}
		if err := checkScopeChange(ctx, tx, p, d, existing); err != nil {
			return err
		}
		if err := tx.UpdateNotificationDestination(ctx, d); err != nil {
			return err
		}
		before, after = existing, d
		return nil
	}, func(tx store.StoreOps) error {
		if record == nil {
			return nil
		}
		return record(tx, before, after)
	}))
	return before, after, err
}

// checkScopeChange applies the create rule to a new destination and to an
// update that moves it to another scope or team, and the per-team limit.
func checkScopeChange(ctx context.Context, db store.StoreOps, p access.Principal, d, existing *models.NotificationDestination) error {
	moved := existing == nil || existing.Scope != d.Scope || !sameTeam(existing.TeamID, d.TeamID)
	if !moved {
		return nil
	}
	ok, err := canCreateInScope(ctx, db, p, d.Scope, d.TeamID)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: you cannot create a %s destination here", ErrDestinationForbidden, d.Scope)
	}
	if d.TeamID != nil {
		n, err := db.CountTeamNotificationDestinations(ctx, *d.TeamID)
		if err != nil {
			return err
		}
		if n >= MaxTeamDestinations {
			return invalidDestination("a team has at most %d destinations", MaxTeamDestinations)
		}
	}
	return nil
}

func sameTeam(a, b *models.TeamID) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

// DeleteDestination deletes a destination the principal may edit and no rule uses.
// record, when set, runs last in the transaction with the result.
func DeleteDestination(ctx context.Context, db store.Store, p access.Principal, id models.DestinationID,
	record func(tx store.StoreOps, deleted *models.NotificationDestination) error,
) (*models.NotificationDestination, error) {
	if p.User == nil {
		return nil, ErrDestinationForbidden
	}
	var deleted *models.NotificationDestination
	err := db.WithTx(ctx, thenRecord(func(tx store.StoreOps) error {
		d, err := loadEditableDestination(ctx, tx, p, id)
		if err != nil {
			return err
		}
		n, err := tx.CountAlertsUsingDestination(ctx, id)
		if err != nil {
			return err
		}
		if n > 0 {
			return fmt.Errorf("%w: %d alert rules use it", ErrDestinationInUse, n)
		}
		if err := tx.DeleteNotificationDestination(ctx, id); err != nil {
			if models.IsConflict(err) {
				return fmt.Errorf("%w: an alert rule uses it", ErrDestinationInUse)
			}
			return err
		}
		deleted = d
		return nil
	}, func(tx store.StoreOps) error {
		if record == nil {
			return nil
		}
		return record(tx, deleted)
	}))
	return deleted, err
}

func loadEditableDestination(ctx context.Context, db store.StoreOps, p access.Principal, id models.DestinationID) (*models.NotificationDestination, error) {
	d, err := db.GetNotificationDestination(ctx, id)
	if models.IsNotFound(err) {
		return nil, ErrDestinationNotFound
	}
	if err != nil {
		return nil, err
	}
	ok, err := canEditDestination(ctx, db, p, d)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%w: only its creator, a manager of its team or a global admin can change it", ErrDestinationForbidden)
	}
	return d, nil
}

// DestinationForTest returns the destination a test send goes to: a saved one
// the principal can use, or an unsaved definition the principal could create.
func DestinationForTest(ctx context.Context, db store.StoreOps, p access.Principal, req *models.TestDestinationRequest) (*models.NotificationDestination, error) {
	if p.User == nil {
		return nil, ErrDestinationForbidden
	}
	if req.ID != nil {
		d, err := db.GetNotificationDestination(ctx, *req.ID)
		if models.IsNotFound(err) {
			return nil, ErrDestinationNotFound
		}
		if err != nil {
			return nil, err
		}
		ok, err := CanUseDestination(ctx, db, p.User, d)
		if err != nil {
			return nil, err
		}
		if !ok && p.RequireGlobalAdmin() != nil {
			return nil, fmt.Errorf("%w: you cannot use this destination", ErrDestinationForbidden)
		}
		// The form tests a version change before it is saved.
		if version := req.Config.PayloadVersion; version != 0 {
			if d.Type != models.DestinationTypeWebhook || (version != notify.WebhookPayloadV1 && version != notify.WebhookPayloadV2) {
				return nil, invalidDestination("config.payload_version must be 1 or 2, for a webhook destination")
			}
			d.Config.PayloadVersion = version
		}
		// The form tests an edited Alertmanager destination with its stored
		// credential, which the edit's URLs must be allowed to keep.
		if len(req.Config.URLs) > 0 {
			if d.Type != models.DestinationTypeAlertmanager {
				return nil, invalidDestination("config.urls is for an Alertmanager destination")
			}
			edited := *d
			if err := applyAlertmanagerConfig(&edited, &req.DestinationRequest, d); err != nil {
				return nil, err
			}
			return &edited, nil
		}
		return d, nil
	}
	d, err := buildDestination(ctx, db, p, &req.DestinationRequest, nil)
	if err != nil {
		return nil, err
	}
	ok, err := canCreateInScope(ctx, db, p, d.Scope, d.TeamID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%w: you cannot create a %s destination here", ErrDestinationForbidden, d.Scope)
	}
	return d, nil
}

// resolveAlertDestinations checks the destinations requested for a rule.
// Each must exist; a destination the rule does not have yet must be usable
// by the editor; one it already has stays even when the editor cannot use it.
func resolveAlertDestinations(ctx context.Context, db store.StoreOps, user *models.User, requested, current []models.DestinationID) ([]models.DestinationID, error) {
	ids := make([]models.DestinationID, 0, len(requested))
	for _, id := range requested {
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if len(ids) > MaxDestinationsPerRule {
		return nil, fmt.Errorf("%w: destination_ids: a rule has at most %d destinations", ErrInvalidAlertConfiguration, MaxDestinationsPerRule)
	}
	for _, id := range ids {
		d, err := db.GetNotificationDestination(ctx, id)
		if models.IsNotFound(err) {
			return nil, fmt.Errorf("%w: destination_ids: destination %d not found", ErrInvalidAlertConfiguration, id)
		}
		if err != nil {
			return nil, err
		}
		if slices.Contains(current, id) {
			continue
		}
		ok, err := CanUseDestination(ctx, db, user, d)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("%w: you cannot use destination %d", ErrDestinationForbidden, id)
		}
	}
	slices.Sort(ids)
	return ids, nil
}
