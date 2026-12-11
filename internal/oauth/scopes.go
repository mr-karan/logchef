package oauth

import (
	"errors"
	"fmt"
	"slices"

	"github.com/mr-karan/logchef/pkg/models"
)

// ReadScopes occupy bits 0..15 in access token masks, in the order the consent
// screen shows them. Append-only: a new scope goes at the end and no entry moves.
var ReadScopes = []models.TokenScope{
	models.TokenScopeProfileRead,
	models.TokenScopeTeamsRead,
	models.TokenScopeSourcesRead,
	models.TokenScopeLogsRead,
	models.TokenScopeSavedQueriesRead,
	models.TokenScopeCollectionsRead,
	models.TokenScopeAlertsRead,
	models.TokenScopeSavedViewsRead,
	models.TokenScopeDestinationsRead,
	models.TokenScopeDashboardsRead,
}

// writeScopeBitOffset fixes WriteScopes at bits 16..31 of the uint64 token mask.
const writeScopeBitOffset = 16

// WriteScopes is the append-only list of OAuth write scopes in RFC 0012 table
// order (bits 16..31). Never reorder entries; future phases enable scopes by
// adding them to LiveWriteScopes.
var WriteScopes = []models.TokenScope{
	models.TokenScopeAlertsWrite,       // bit 16 — live in P3
	models.TokenScopeSavedQueriesWrite, // bit 17 — reserved
	models.TokenScopeSavedViewsWrite,   // bit 18 — reserved
	models.TokenScopeCollectionsWrite,  // bit 19 — reserved
	models.TokenScopeDashboardsWrite,   // bit 20 — reserved
	models.TokenScopeQuerySharesWrite,  // bit 21 — reserved
	models.TokenScopeReportsWrite,      // bit 22 — reserved
}

// LiveWriteScopes are the write scopes currently enabled for OAuth step-up
// consent. Scopes in WriteScopes but not in LiveWriteScopes have fixed bit
// positions but are refused at /oauth/authorize and consent until their phase
// ships.
var LiveWriteScopes = []models.TokenScope{
	models.TokenScopeAlertsWrite,
}

// scopeOfflineAccess requests a refresh token. It is not a resource scope.
const scopeOfflineAccess = "offline_access"

var scopeDescriptions = map[models.TokenScope]string{
	models.TokenScopeProfileRead:       "See your name and email address",
	models.TokenScopeTeamsRead:         "See the teams you belong to",
	models.TokenScopeSourcesRead:       "See the log sources you can access and their schemas",
	models.TokenScopeLogsRead:          "Search and read logs in sources you can access",
	models.TokenScopeSavedQueriesRead:  "Read saved queries in sources you can access",
	models.TokenScopeCollectionsRead:   "Read your collections",
	models.TokenScopeAlertsRead:        "Read alerts and alert history in sources you can access",
	models.TokenScopeSavedViewsRead:    "Read saved Explorer views in sources you can access",
	models.TokenScopeDestinationsRead:  "See the names and types of the notification destinations you can use",
	models.TokenScopeDashboardsRead:    "See the dashboards you can see and their panels",
	models.TokenScopeAlertsWrite:       "Create and edit inside-only alert rules (no silences, deletes, or outside destinations)",
	models.TokenScopeSavedQueriesWrite: "Create and edit saved queries",
	models.TokenScopeSavedViewsWrite:   "Create and edit saved Explorer views",
	models.TokenScopeCollectionsWrite:  "Create and curate collections",
	models.TokenScopeDashboardsWrite:   "Create and edit dashboards",
	models.TokenScopeQuerySharesWrite:  "Create and delete query share links",
	models.TokenScopeReportsWrite:      "Manage inside-only scheduled reports",
}

var writeAreaNames = map[models.TokenScope]string{
	models.TokenScopeAlertsWrite:       "alerts",
	models.TokenScopeSavedQueriesWrite: "saved_queries",
	models.TokenScopeSavedViewsWrite:   "saved_views",
	models.TokenScopeCollectionsWrite:  "collections",
	models.TokenScopeDashboardsWrite:   "dashboards",
	models.TokenScopeQuerySharesWrite:  "query_shares",
	models.TokenScopeReportsWrite:      "reports",
}

var (
	errInvalidScope        = errors.New("scope must name only supported Logchef OAuth scopes and offline_access")
	errWriteScopesDisabled = errors.New("OAuth write scopes are disabled for this server or client")
)

// IsWriteScope reports whether scope is one of the OAuth write scopes.
func IsWriteScope(scope models.TokenScope) bool {
	return slices.Contains(WriteScopes, scope)
}

// IsLiveWriteScope reports whether scope is a write scope enabled in this release.
func IsLiveWriteScope(scope models.TokenScope) bool {
	return slices.Contains(LiveWriteScopes, scope)
}

// WriteAreaName returns the CLI --allow-writes area name for a write scope
// (for example "alerts" for "alerts:write"), or the raw scope string if unknown.
func WriteAreaName(scope models.TokenScope) string {
	if area, ok := writeAreaNames[scope]; ok {
		return area
	}
	return string(scope)
}

// SplitScopes separates a scope slice into read scopes (in ReadScopes order)
// and write scopes (in WriteScopes order).
func SplitScopes(scopes []models.TokenScope) (read, write []models.TokenScope) {
	for _, s := range ReadScopes {
		if slices.Contains(scopes, s) {
			read = append(read, s)
		}
	}
	for _, s := range WriteScopes {
		if slices.Contains(scopes, s) {
			write = append(write, s)
		}
	}
	return read, write
}

func combineScopes(read, write []models.TokenScope) []models.TokenScope {
	out := make([]models.TokenScope, 0, len(read)+len(write))
	out = append(out, read...)
	out = append(out, write...)
	return out
}

func allSupportedScopes(writesEnabled bool) []models.TokenScope {
	if !writesEnabled {
		return slices.Clone(ReadScopes)
	}
	return combineScopes(ReadScopes, LiveWriteScopes)
}

// parseScopes validates the requested scopes. Every value must be a read
// scope, offline_access, or (when allowWrites is true) a live write scope. At
// least one read scope is required so declining all write checkboxes still
// yields a valid read-only grant. Results are deduplicated in canonical order.
func parseScopes(requested []string, allowWrites bool) (read, write []models.TokenScope, offline bool, err error) {
	wantedRead := make(map[models.TokenScope]bool, len(requested))
	wantedWrite := make(map[models.TokenScope]bool, len(requested))
	for _, raw := range requested {
		if raw == scopeOfflineAccess {
			offline = true
			continue
		}
		scope := models.TokenScope(raw)
		switch {
		case slices.Contains(ReadScopes, scope):
			wantedRead[scope] = true
		case slices.Contains(LiveWriteScopes, scope):
			if !allowWrites {
				return nil, nil, false, errWriteScopesDisabled
			}
			wantedWrite[scope] = true
		case slices.Contains(WriteScopes, scope):
			return nil, nil, false, fmt.Errorf("%w: %s is not available for OAuth sign-ins yet", errInvalidScope, scope)
		default:
			return nil, nil, false, errInvalidScope
		}
	}
	for _, scope := range ReadScopes {
		if wantedRead[scope] {
			read = append(read, scope)
		}
	}
	for _, scope := range WriteScopes {
		if wantedWrite[scope] {
			write = append(write, scope)
		}
	}
	if len(read) == 0 {
		return nil, nil, false, errInvalidScope
	}
	return read, write, offline, nil
}

// scopeStrings is the inverse of parseScopes, for the ZITADEL request types.
func scopeStrings(scopes []models.TokenScope, offline bool) []string {
	out := make([]string, 0, len(scopes)+1)
	for _, scope := range scopes {
		out = append(out, string(scope))
	}
	if offline {
		out = append(out, scopeOfflineAccess)
	}
	return out
}

// scopeMask encodes read scopes in bits 0..15 and write scopes in bits 16..31.
// Existing read-only tokens only set bits 0..15, so their decimal string stays
// wire-compatible. Keeping scopes numeric keeps the access-token ID free of
// ':' characters, which ZITADEL uses to separate the token ID from the subject.
func scopeMask(scopes []string) uint64 {
	var mask uint64
	for i, scope := range ReadScopes {
		if slices.Contains(scopes, string(scope)) {
			mask |= uint64(1) << i
		}
	}
	for i, scope := range WriteScopes {
		if slices.Contains(scopes, string(scope)) {
			mask |= uint64(1) << (writeScopeBitOffset + i)
		}
	}
	return mask
}

func scopesFromMask(mask uint64) []models.TokenScope {
	var scopes []models.TokenScope
	for i, scope := range ReadScopes {
		if mask&(uint64(1)<<i) != 0 {
			scopes = append(scopes, scope)
		}
	}
	for i, scope := range WriteScopes {
		if mask&(uint64(1)<<(writeScopeBitOffset+i)) != 0 {
			scopes = append(scopes, scope)
		}
	}
	return scopes
}
