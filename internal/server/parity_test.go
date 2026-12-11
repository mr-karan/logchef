package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"

	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/core"
	"github.com/mr-karan/logchef/internal/oauth"
	"github.com/mr-karan/logchef/internal/parity"
	"github.com/mr-karan/logchef/pkg/models"
)

// tierCAuthLifecycleRoutes are the public/cookie sign-in and sign-out protocol
// endpoints. They belong to Tier C (human-only), but they establish or clear a
// browser session rather than requiring an existing authenticated session + Origin.
var tierCAuthLifecycleRoutes = map[oauth.RouteKey]bool{
	"GET /api/v1/auth/login":        true,
	"POST /api/v1/auth/local/login": true,
	"GET /api/v1/auth/callback":     true,
	"POST /api/v1/auth/logout":      true,
}

// auditedReadExportRoutes are mutating-method routes that stream data without
// persisting state, yet still record an audit event for exfiltration visibility.
var auditedReadExportRoutes = map[oauth.RouteKey]bool{
	"POST " + teamSourcePrefix + "/logs/export": true,
}

type normalizedFiberRoute struct {
	key    oauth.RouteKey
	method string
	path   string
	name   string
}

// normalizeFiberRoutes drops Fiber v3's auto-generated HEAD twins for GET
// routes and trims trailing slashes on group roots.
func normalizeFiberRoutes(routes []fiber.Route) []normalizedFiberRoute {
	getPaths := make(map[string]bool, len(routes))
	for i := range routes {
		if routes[i].Method == fiber.MethodGet {
			getPaths[oauth.NormalizeRoutePath(routes[i].Path)] = true
		}
	}

	out := make([]normalizedFiberRoute, 0, len(routes))
	for i := range routes {
		r := &routes[i]
		path := oauth.NormalizeRoutePath(r.Path)
		if r.Method == fiber.MethodHead && getPaths[path] {
			continue
		}
		out = append(out, normalizedFiberRoute{
			key:    oauth.NewRouteKey(r.Method, path),
			method: strings.ToUpper(r.Method),
			path:   path,
			name:   r.Name,
		})
	}
	return out
}

func pathSegments(p string) []string {
	trimmed := strings.Trim(p, "/")
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "/")
}

func isParamSegment(seg string) bool {
	return strings.HasPrefix(seg, ":") || strings.HasPrefix(seg, "*")
}

// routesCollideAtSameDepth reports whether two distinct paths of the same
// segment count can match the same concrete URL because at least one segment
// is a parameter/wildcard.
func routesCollideAtSameDepth(a, b string) bool {
	segsA := pathSegments(a)
	segsB := pathSegments(b)
	if len(segsA) != len(segsB) {
		return false
	}
	hasParamDiff := false
	for i := range segsA {
		if segsA[i] == segsB[i] {
			continue
		}
		if isParamSegment(segsA[i]) || isParamSegment(segsB[i]) {
			hasParamDiff = true
			continue
		}
		return false
	}
	return hasParamDiff
}

func isRouteCovered(e parity.Entry) bool {
	switch e.Tier {
	case parity.TierA:
		return len(e.CLI) > 0 && (len(e.MCP) > 0 || e.MCPExempt != "" || e.Class == parity.ClassPreview)
	case parity.TierB:
		return len(e.CLI) > 0
	default:
		return false
	}
}

// parityProblems checks all RFC 0012 manifest, enum, tier, preview, S2, audit,
// and planned.txt invariants against a live Fiber route list.
func parityProblems(
	routes []fiber.Route,
	entries []parity.Entry,
	planned []string,
	actions map[oauth.RouteKey]oauth.Action,
	auditExempt []auditExemption,
) []string {
	var problems []string

	liveList := normalizeFiberRoutes(routes)
	liveByKey := make(map[oauth.RouteKey]normalizedFiberRoute, len(liveList))
	for _, r := range liveList {
		if _, dup := liveByKey[r.key]; dup {
			problems = append(problems, fmt.Sprintf("duplicate live route %s after normalization", r.key))
			continue
		}
		liveByKey[r.key] = r
	}

	auditExemptSet := make(map[oauth.RouteKey]bool, len(auditExempt))
	for _, ex := range auditExempt {
		auditExemptSet[oauth.NewRouteKey(ex.method, ex.path)] = true
	}

	entryByKey := make(map[oauth.RouteKey]parity.Entry, len(entries))
	for i := range entries {
		e := &entries[i]
		method, path, ok := parity.SplitRouteKey(e.Route)
		if !ok {
			problems = append(problems, fmt.Sprintf("manifest entry %q has invalid route key; expected \"METHOD /path\"", e.Route))
			continue
		}
		key := oauth.NewRouteKey(method, path)
		if string(key) != e.Route {
			problems = append(problems, fmt.Sprintf("manifest route %q is not normalized; use %q", e.Route, key))
		}
		if _, dup := entryByKey[key]; dup {
			problems = append(problems, fmt.Sprintf("duplicate manifest entry for %s; remove the duplicate from internal/parity/manifest.json", key))
			continue
		}
		entryByKey[key] = *e
	}

	// 1. Live routes vs manifest bijection.
	for _, r := range liveList {
		if _, ok := entryByKey[r.key]; !ok {
			problems = append(problems, fmt.Sprintf(
				"live route %s has no entry in internal/parity/manifest.json; add a manifest entry (and add it to internal/parity/planned.txt if planned)",
				r.key,
			))
		}
	}
	for i := range entries {
		e := &entries[i]
		key := oauth.RouteKey(e.Route)
		if _, ok := liveByKey[key]; !ok {
			problems = append(problems, fmt.Sprintf(
				"manifest entry %s matches no live Fiber route; remove it from internal/parity/manifest.json (and planned.txt if listed)",
				e.Route,
			))
		}
	}

	// 2. Per-entry schema, closed-enum, tier, preview, variant, S2, and audit checks.
	manifestPlanned := make(map[oauth.RouteKey]bool)
	for i := range entries {
		e := &entries[i]
		key := oauth.RouteKey(e.Route)
		method, path, ok := parity.SplitRouteKey(e.Route)
		if !ok {
			continue
		}

		if !e.Tier.Valid() {
			problems = append(problems, fmt.Sprintf("%s: invalid tier %q; must be one of A, B, C, D", e.Route, e.Tier))
		}
		if !e.Effect.Valid() {
			problems = append(problems, fmt.Sprintf("%s: invalid effect %q; must be one of read, write, send, destructive, access, credential", e.Route, e.Effect))
		}
		if e.Exempt != "" && !e.Exempt.Valid() {
			problems = append(problems, fmt.Sprintf("%s: invalid exempt value %q; must be one of human_only, protocol, infra, ui_only, ai_assistant", e.Route, e.Exempt))
		}
		if e.MCPExempt != "" && !e.MCPExempt.Valid() {
			problems = append(problems, fmt.Sprintf("%s: invalid mcp_exempt value %q; must be one of stream, file_export, sync_call, cli_team_helper", e.Route, e.MCPExempt))
		}
		if !e.Class.Valid() {
			problems = append(problems, fmt.Sprintf("%s: invalid class %q; only \"preview\" is allowed", e.Route, e.Class))
		}

		if method == http.MethodGet && e.Effect != parity.EffectRead && strings.TrimSpace(e.Note) == "" {
			problems = append(problems, fmt.Sprintf("%s: GET route with non-read effect %q must set a non-empty \"note\" explaining its side effect", e.Route, e.Effect))
		}

		if e.Planned {
			manifestPlanned[key] = true
		}

		switch e.Tier {
		case parity.TierA:
			if e.Exempt != "" || e.VariantOf != "" {
				problems = append(problems, fmt.Sprintf("%s: Tier A route must not set exempt or variant_of", e.Route))
			}
			if len(e.MCP) > 0 && e.MCPExempt != "" {
				problems = append(problems, fmt.Sprintf("%s: Tier A route cannot set both mcp and mcp_exempt", e.Route))
			}
			if len(e.CLI) == 0 && !e.Planned {
				problems = append(problems, fmt.Sprintf("%s: Tier A route lacks cli; map a CLI command or mark \"planned\": true and add to internal/parity/planned.txt", e.Route))
			}
			if len(e.MCP) == 0 && e.MCPExempt == "" && e.Class != parity.ClassPreview && !e.Planned {
				problems = append(problems, fmt.Sprintf("%s: Tier A route lacks mcp, mcp_exempt, or class:\"preview\"; map an MCP tool, exempt it, or mark \"planned\": true", e.Route))
			}
			if e.Planned && isRouteCovered(*e) {
				problems = append(problems, fmt.Sprintf("%s: Tier A route is already fully covered (cli + mcp/mcp_exempt/preview); remove \"planned\": true and delete it from planned.txt", e.Route))
			}
		case parity.TierB:
			if e.Exempt != "" || e.VariantOf != "" {
				problems = append(problems, fmt.Sprintf("%s: Tier B route must not set exempt or variant_of", e.Route))
			}
			if len(e.MCP) > 0 || e.MCPExempt != "" {
				problems = append(problems, fmt.Sprintf("%s: Tier B route must not carry any MCP field (mcp or mcp_exempt); remove it from manifest.json", e.Route))
			}
			if len(e.CLI) == 0 && !e.Planned {
				problems = append(problems, fmt.Sprintf("%s: Tier B route lacks cli; map a CLI command or mark \"planned\": true and add to internal/parity/planned.txt", e.Route))
			}
			if e.Planned && isRouteCovered(*e) {
				problems = append(problems, fmt.Sprintf("%s: Tier B route already has cli coverage; remove \"planned\": true and delete it from planned.txt", e.Route))
			}
		case parity.TierC:
			if len(e.CLI) > 0 || len(e.MCP) > 0 || e.MCPExempt != "" || e.Class != "" || e.PreviewOf != "" || e.VariantOf != "" || e.Planned {
				problems = append(problems, fmt.Sprintf("%s: Tier C route must not set cli, mcp, mcp_exempt, class, preview_of, variant_of, or planned", e.Route))
			}
			if e.Exempt != parity.ExemptHumanOnly {
				problems = append(problems, fmt.Sprintf("%s: Tier C route must set exempt:\"human_only\" (got %q)", e.Route, e.Exempt))
			}
		case parity.TierD:
			if len(e.CLI) > 0 || len(e.MCP) > 0 || e.MCPExempt != "" || e.Class != "" || e.PreviewOf != "" || e.Planned {
				problems = append(problems, fmt.Sprintf("%s: Tier D route must not set cli, mcp, mcp_exempt, class, preview_of, or planned", e.Route))
			}
			if (e.Exempt == "") == (e.VariantOf == "") {
				problems = append(problems, fmt.Sprintf("%s: Tier D route must set exactly one of exempt or variant_of", e.Route))
			}
			if e.Exempt == parity.ExemptHumanOnly {
				problems = append(problems, fmt.Sprintf("%s: exempt:\"human_only\" belongs on Tier C, not Tier D", e.Route))
			}
			if e.VariantOf != "" {
				target, exists := entryByKey[oauth.RouteKey(e.VariantOf)]
				switch {
				case !exists:
					problems = append(problems, fmt.Sprintf("%s: variant_of %q does not exist in manifest.json", e.Route, e.VariantOf))
				case e.VariantOf == e.Route:
					problems = append(problems, fmt.Sprintf("%s: variant_of cannot reference itself", e.Route))
				case !isRouteCovered(target):
					problems = append(problems, fmt.Sprintf("%s: variant_of target %q must be a covered Tier A or B route", e.Route, e.VariantOf))
				}
			}
		}

		// Preview rules.
		if e.Class == parity.ClassPreview {
			if e.PreviewOf == "" {
				problems = append(problems, fmt.Sprintf("%s: class:\"preview\" requires preview_of pointing to its write route", e.Route))
			}
			if e.Effect != parity.EffectRead {
				problems = append(problems, fmt.Sprintf("%s: class:\"preview\" route must have effect:\"read\" (got %q)", e.Route, e.Effect))
			}
			if len(e.MCP) > 0 || e.MCPExempt != "" {
				problems = append(problems, fmt.Sprintf("%s: class:\"preview\" route must not set mcp or mcp_exempt (preview rides on the write tool's dry_run parameter)", e.Route))
			}
			if e.PreviewOf != "" {
				target, exists := entryByKey[oauth.RouteKey(e.PreviewOf)]
				if !exists {
					problems = append(problems, fmt.Sprintf("%s: preview_of %q does not exist in manifest.json", e.Route, e.PreviewOf))
				} else if target.Effect == parity.EffectRead || target.Class == parity.ClassPreview {
					problems = append(problems, fmt.Sprintf("%s: preview_of %q must reference a non-read write route (got effect=%q class=%q)", e.Route, e.PreviewOf, target.Effect, target.Class))
				}
			}
			if !auditExemptSet[key] {
				problems = append(problems, fmt.Sprintf("%s: class:\"preview\" route must be listed in auditExemptRoutes in internal/server/audit_routes_test.go", e.Route))
			}
			if live, ok := liveByKey[key]; ok {
				if _, audited := audit.Lookup(live.name); audited {
					problems = append(problems, fmt.Sprintf("%s: class:\"preview\" route must not record an audit action (name=%q)", e.Route, live.name))
				}
			}
			// Shadow check: no other live route of the same method and depth may match
			// this preview path through a :param or * segment.
			for _, other := range liveList {
				if other.key == key || other.method != method {
					continue
				}
				if routesCollideAtSameDepth(path, other.path) {
					problems = append(problems, fmt.Sprintf(
						"%s: preview route collides with parameterized route %s at the same method and depth; rename or restructure the colliding route",
						e.Route, other.key,
					))
				}
			}
		} else if e.PreviewOf != "" {
			problems = append(problems, fmt.Sprintf("%s: preview_of is only allowed when class:\"preview\" is set", e.Route))
		}

		// S2 grant-action and RFC 0009 audit consistency checks on /api/v1 mutating routes.
		if (strings.HasPrefix(path, "/api/v1/") || path == "/api/v1") && oauth.IsMutatingMethod(method) {
			act, hasAction := actions[key]
			if !hasAction {
				problems = append(problems, fmt.Sprintf("%s: mutating /api/v1 route is missing from internal/oauth/actions.go; add an explicit S2 disposition", e.Route))
			} else {
				switch e.Tier {
				case parity.TierA:
					if act.Disposition == oauth.GrantDenied {
						problems = append(problems, fmt.Sprintf("%s: Tier A route has S2 disposition GrantDenied in internal/oauth/actions.go; move to Tier B or update actions.go", e.Route))
					}
				case parity.TierB, parity.TierC:
					if act.Disposition != oauth.GrantDenied {
						problems = append(problems, fmt.Sprintf("%s: Tier %s route has S2 disposition %s in internal/oauth/actions.go; Tier B/C routes must be GrantDenied", e.Route, e.Tier, act.Disposition))
					}
				case parity.TierD:
				default:
				}
				if e.Effect == parity.EffectCredential && act.Disposition != oauth.GrantDenied {
					problems = append(problems, fmt.Sprintf("%s: credential route must have S2 disposition GrantDenied (got %s)", e.Route, act.Disposition))
				}
				if e.Effect == parity.EffectAccess && act.Disposition == oauth.GrantDirect {
					problems = append(problems, fmt.Sprintf("%s: access route must not have S2 disposition GrantDirect (use GrantWithApproval or GrantDenied)", e.Route))
				}
				if e.Class == parity.ClassPreview && e.PreviewOf != "" {
					if targetAct, ok := actions[oauth.RouteKey(e.PreviewOf)]; ok && act.ID != targetAct.ID {
						problems = append(problems, fmt.Sprintf("%s: preview route S2 action ID %q does not match preview_of %s action ID %q", e.Route, act.ID, e.PreviewOf, targetAct.ID))
					}
				}
			}

			if live, ok := liveByKey[key]; ok {
				_, audited := audit.Lookup(live.name)
				switch e.Effect {
				case parity.EffectDestructive, parity.EffectAccess, parity.EffectCredential:
					if !audited {
						problems = append(problems, fmt.Sprintf("%s: /api/v1 route with effect %q must carry a registered audit action name (got %q)", e.Route, e.Effect, live.name))
					}
				case parity.EffectRead:
					if audited && !auditedReadExportRoutes[key] {
						problems = append(problems, fmt.Sprintf("%s: audited mutating route (%q) cannot claim effect:\"read\" in manifest.json", e.Route, live.name))
					}
				case parity.EffectWrite, parity.EffectSend:
				default:
				}
			}
		}
	}

	// 3. Frozen backlog set (internal/parity/planned.txt).
	plannedSet := make(map[oauth.RouteKey]bool, len(planned))
	for _, raw := range planned {
		key := oauth.RouteKey(raw)
		if plannedSet[key] {
			problems = append(problems, fmt.Sprintf("duplicate route %s in internal/parity/planned.txt; remove the duplicate line", raw))
			continue
		}
		plannedSet[key] = true
		if !manifestPlanned[key] {
			problems = append(problems, fmt.Sprintf(
				"stale entry %s in internal/parity/planned.txt is no longer marked \"planned\": true in manifest.json; delete this line from planned.txt",
				raw,
			))
		}
	}
	for key := range manifestPlanned {
		if !plannedSet[key] {
			problems = append(problems, fmt.Sprintf(
				"route %s has \"planned\": true in internal/parity/manifest.json but is missing from internal/parity/planned.txt; implement CLI/MCP coverage or add it explicitly in review",
				key,
			))
		}
	}

	slices.Sort(problems)
	return problems
}

// tierCGuardProblems behaviorally probes every authenticated Tier C route on
// app to verify RFC 0012 S5 without fragile reflection on middleware closures:
//   - every authenticated Tier C route rejects a '*' API token with 401 session_required;
//   - every authenticated mutating Tier C route rejects a valid admin browser
//     session carrying a foreign Origin with 403 ("Request origin is not allowed").
func tierCGuardProblems(app *fiber.App, wildcardPAT, adminSessionCookie string, entries []parity.Entry) []string {
	var problems []string
	for i := range entries {
		e := &entries[i]
		if e.Tier != parity.TierC {
			continue
		}
		key := oauth.RouteKey(e.Route)
		if tierCAuthLifecycleRoutes[key] {
			continue
		}
		method, routePath, ok := parity.SplitRouteKey(e.Route)
		if !ok {
			continue
		}
		// Passing probes stop in middleware, so any IDs will do.
		target := fillRouteParams(routePath, 1, 1)

		// Probe 1: wildcard '*' API token must be refused with 401 session_required.
		var patBody io.Reader = http.NoBody
		if method != http.MethodGet && method != http.MethodDelete {
			patBody = strings.NewReader(`{}`)
		}
		patReq := httptest.NewRequest(method, testIssuer+target, patBody)
		if method != http.MethodGet && method != http.MethodDelete {
			patReq.Header.Set("Content-Type", "application/json")
		}
		patReq.Header.Set("Origin", testIssuer)
		patReq.Header.Set("Authorization", "Bearer "+wildcardPAT)
		patResp, err := doTest(app, patReq)
		if err != nil {
			problems = append(problems, fmt.Sprintf("Tier C probe %s failed: %v", e.Route, err))
			continue
		}
		patRaw, _ := io.ReadAll(patResp.Body)
		_ = patResp.Body.Close()
		var parsedPAT Response
		_ = json.Unmarshal(patRaw, &parsedPAT)
		if patResp.StatusCode != http.StatusUnauthorized || parsedPAT.ErrorType != string(models.SessionRequiredErrorType) {
			problems = append(problems, fmt.Sprintf(
				"Tier C route %s accepted or mis-rejected a '*' API token (status=%d error_type=%q); wrap it with requireSession / requireSessionForPage",
				e.Route, patResp.StatusCode, parsedPAT.ErrorType,
			))
		}

		// Probe 2: every mutating Tier C route must enforce requireBrowserOrigin.
		if !oauth.IsMutatingMethod(method) {
			continue
		}
		var sessBody io.Reader = http.NoBody
		if method != http.MethodDelete {
			sessBody = strings.NewReader(`{}`)
		}
		sessReq := httptest.NewRequest(method, testIssuer+target, sessBody)
		if method != http.MethodDelete {
			sessReq.Header.Set("Content-Type", "application/json")
		}
		sessReq.Header.Set("Origin", "https://evil.example")
		sessReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: adminSessionCookie})
		sessResp, err := doTest(app, sessReq)
		if err != nil {
			problems = append(problems, fmt.Sprintf("Tier C origin probe %s failed: %v", e.Route, err))
			continue
		}
		sessRaw, _ := io.ReadAll(sessResp.Body)
		_ = sessResp.Body.Close()
		var parsedSess Response
		_ = json.Unmarshal(sessRaw, &parsedSess)
		if sessResp.StatusCode != http.StatusForbidden || !strings.Contains(parsedSess.Message, "Request origin is not allowed") {
			problems = append(problems, fmt.Sprintf(
				"Tier C mutating route %s did not reject a foreign Origin with 403 (status=%d message=%q); add requireBrowserOrigin middleware",
				e.Route, sessResp.StatusCode, parsedSess.Message,
			))
		}
	}
	slices.Sort(problems)
	return problems
}

func TestRouteParityManifest(t *testing.T) {
	t.Parallel()
	e := newFullOAuthEnv(t)
	entries, err := parity.LoadManifest()
	if err != nil {
		t.Fatalf("parity.LoadManifest: %v", err)
	}
	planned, err := parity.LoadPlanned()
	if err != nil {
		t.Fatalf("parity.LoadPlanned: %v", err)
	}

	routes := e.srv.app.GetRoutes(true)
	for _, p := range parityProblems(routes, entries, planned, oauth.RouteActions(), auditExemptRoutes) {
		t.Error(p)
	}

	// Verify Tier C S5 guards behaviorally against the live Fiber app.
	pat, err := core.CreateAPIToken(context.Background(), e.db, e.srv.log, &e.cfg.Auth, e.user.ID, "parity-wildcard", nil, []models.TokenScope{models.TokenScopeAll})
	if err != nil {
		t.Fatalf("CreateAPIToken: %v", err)
	}
	for _, p := range tierCGuardProblems(e.srv.app, pat.Token, e.session, entries) {
		t.Error(p)
	}
}

// TestParityManifestMutationChecks verifies that each RFC 0012 P5 parity gate
// actually fires when its invariant is broken.
func TestParityManifestMutationChecks(t *testing.T) {
	t.Parallel()
	e := newFullOAuthEnv(t)
	baseRoutes := e.srv.app.GetRoutes(true)
	baseEntries, err := parity.LoadManifest()
	if err != nil {
		t.Fatalf("parity.LoadManifest: %v", err)
	}
	basePlanned, err := parity.LoadPlanned()
	if err != nil {
		t.Fatalf("parity.LoadPlanned: %v", err)
	}
	baseActions := oauth.RouteActions()

	t.Run("stripping one manifest line fails", func(t *testing.T) {
		idx := slices.IndexFunc(baseEntries, func(en parity.Entry) bool { return en.Route == "GET /api/v1/alerts" })
		if idx < 0 {
			t.Fatal("GET /api/v1/alerts not in manifest")
		}
		stripped := append(slices.Clone(baseEntries[:idx]), baseEntries[idx+1:]...)
		got := parityProblems(baseRoutes, stripped, basePlanned, baseActions, auditExemptRoutes)
		if !slices.ContainsFunc(got, func(s string) bool { return strings.Contains(s, "GET /api/v1/alerts has no entry") }) {
			t.Errorf("problems after stripping manifest entry = %q, want missing GET /api/v1/alerts error", got)
		}
	})

	t.Run("adding an unlisted route fails", func(t *testing.T) {
		withExtra := append(slices.Clone(baseRoutes), fiber.Route{Method: fiber.MethodGet, Path: "/api/v1/unlisted-check"})
		got := parityProblems(withExtra, baseEntries, basePlanned, baseActions, auditExemptRoutes)
		if !slices.ContainsFunc(got, func(s string) bool { return strings.Contains(s, "GET /api/v1/unlisted-check has no entry") }) {
			t.Errorf("problems with unlisted route = %q, want missing GET /api/v1/unlisted-check error", got)
		}
	})

	t.Run("adding an undeclared planned route fails", func(t *testing.T) {
		withExtraRoute := append(slices.Clone(baseRoutes), fiber.Route{Method: fiber.MethodGet, Path: "/api/v1/future-feature"})
		withExtraEntry := append(slices.Clone(baseEntries), parity.Entry{
			Route:   "GET /api/v1/future-feature",
			Tier:    parity.TierA,
			Effect:  parity.EffectRead,
			Planned: true,
		})
		got := parityProblems(withExtraRoute, withExtraEntry, basePlanned, baseActions, auditExemptRoutes)
		if !slices.ContainsFunc(got, func(s string) bool {
			return strings.Contains(s, "GET /api/v1/future-feature") && strings.Contains(s, "planned.txt")
		}) {
			t.Errorf("problems with undeclared planned route = %q, want planned.txt failure", got)
		}

		// Removing planned from an entry still in planned.txt fails as stale.
		withStalePlanned := append(slices.Clone(basePlanned), "GET /api/v1/alerts")
		gotStale := parityProblems(baseRoutes, baseEntries, withStalePlanned, baseActions, auditExemptRoutes)
		if !slices.ContainsFunc(gotStale, func(s string) bool {
			return strings.Contains(s, "stale entry GET /api/v1/alerts")
		}) {
			t.Errorf("problems with stale planned.txt entry = %q, want stale entry failure", gotStale)
		}
	})

	t.Run("invalid exempt string fails", func(t *testing.T) {
		mutated := slices.Clone(baseEntries)
		idx := slices.IndexFunc(mutated, func(en parity.Entry) bool { return en.Route == "GET /metrics" })
		if idx < 0 {
			t.Fatal("GET /metrics not in manifest")
		}
		mutated[idx].Exempt = parity.ExemptReason("free_text_reason")
		got := parityProblems(baseRoutes, mutated, basePlanned, baseActions, auditExemptRoutes)
		if !slices.ContainsFunc(got, func(s string) bool {
			return strings.Contains(s, "GET /metrics") && strings.Contains(s, "invalid exempt value")
		}) {
			t.Errorf("problems with invalid exempt = %q, want invalid exempt value error", got)
		}
	})

	t.Run("MCP field on a Tier B route fails", func(t *testing.T) {
		mutated := slices.Clone(baseEntries)
		idx := slices.IndexFunc(mutated, func(en parity.Entry) bool { return en.Route == "POST /api/v1/reports/:reportID/preview" })
		if idx < 0 {
			t.Fatal("POST /api/v1/reports/:reportID/preview not in manifest")
		}
		mutated[idx].MCP = parity.StringList{"preview_report"}
		got := parityProblems(baseRoutes, mutated, basePlanned, baseActions, auditExemptRoutes)
		if !slices.ContainsFunc(got, func(s string) bool {
			return strings.Contains(s, "POST /api/v1/reports/:reportID/preview") && strings.Contains(s, "Tier B route must not carry any MCP field")
		}) {
			t.Errorf("problems with MCP on Tier B = %q, want Tier B MCP rejection", got)
		}
	})

	t.Run("removing requireSession or requireBrowserOrigin from a Tier C route fails", func(t *testing.T) {
		pat, err := core.CreateAPIToken(context.Background(), e.db, e.srv.log, &e.cfg.Auth, e.user.ID, "tierc-mut-pat", nil, []models.TokenScope{models.TokenScopeAll})
		if err != nil {
			t.Fatalf("CreateAPIToken: %v", err)
		}
		tierCEntry := []parity.Entry{{
			Route:  "POST /api/v1/me/tokens",
			Tier:   parity.TierC,
			Effect: parity.EffectCredential,
			Exempt: parity.ExemptHumanOnly,
		}}

		// App missing requireSession (uses requireAuth instead).
		noSessionApp := fiber.New()
		noSessionApp.Post("/api/v1/me/tokens", e.srv.requireAuth, e.srv.requireBrowserOrigin, func(c fiber.Ctx) error {
			return SendSuccess(c, fiber.StatusCreated, fiber.Map{"ok": true})
		})
		gotNoSession := tierCGuardProblems(noSessionApp, pat.Token, e.session, tierCEntry)
		if !slices.ContainsFunc(gotNoSession, func(s string) bool {
			return strings.Contains(s, "POST /api/v1/me/tokens") && strings.Contains(s, "requireSession")
		}) {
			t.Errorf("problems when requireSession removed = %q, want requireSession failure", gotNoSession)
		}

		// App missing requireBrowserOrigin (uses requireSessionForPage only).
		noOriginApp := fiber.New()
		noOriginApp.Post("/api/v1/me/tokens", e.srv.requireSessionForPage(uiPageProfile), func(c fiber.Ctx) error {
			return SendSuccess(c, fiber.StatusCreated, fiber.Map{"ok": true})
		})
		gotNoOrigin := tierCGuardProblems(noOriginApp, pat.Token, e.session, tierCEntry)
		if !slices.ContainsFunc(gotNoOrigin, func(s string) bool {
			return strings.Contains(s, "POST /api/v1/me/tokens") && strings.Contains(s, "requireBrowserOrigin")
		}) {
			t.Errorf("problems when requireBrowserOrigin removed = %q, want requireBrowserOrigin failure", gotNoOrigin)
		}
	})

	t.Run("colliding POST /api/v1/alerts/:id next to POST /api/v1/alerts/preview fails", func(t *testing.T) {
		collidingKey := oauth.RouteKey("POST /api/v1/alerts/:id")
		withCollidingRoute := append(slices.Clone(baseRoutes), fiber.Route{
			Method: fiber.MethodPost,
			Path:   "/api/v1/alerts/:id",
			Name:   string(audit.AlertUpdate),
		})
		withCollidingEntry := append(slices.Clone(baseEntries), parity.Entry{
			Route:   string(collidingKey),
			Tier:    parity.TierA,
			Effect:  parity.EffectWrite,
			Planned: true,
		})
		withCollidingPlanned := append(slices.Clone(basePlanned), string(collidingKey))
		withCollidingActions := maps.Clone(baseActions)
		withCollidingActions[collidingKey] = oauth.Action{ID: oauth.ActionID(audit.AlertUpdate), Disposition: oauth.GrantDirect}

		got := parityProblems(withCollidingRoute, withCollidingEntry, withCollidingPlanned, withCollidingActions, auditExemptRoutes)
		if !slices.ContainsFunc(got, func(s string) bool {
			return strings.Contains(s, "POST /api/v1/alerts/preview") && strings.Contains(s, "collides with parameterized route POST /api/v1/alerts/:id")
		}) {
			t.Errorf("problems with colliding preview route = %q, want preview collision failure", got)
		}
	})

	t.Run("GET route with non-read effect without note fails", func(t *testing.T) {
		mutated := slices.Clone(baseEntries)
		idx := slices.IndexFunc(mutated, func(en parity.Entry) bool { return en.Route == "GET /api/v1/collections" })
		if idx < 0 {
			t.Fatal("GET /api/v1/collections not in manifest")
		}
		mutated[idx].Note = ""
		got := parityProblems(baseRoutes, mutated, basePlanned, baseActions, auditExemptRoutes)
		if !slices.ContainsFunc(got, func(s string) bool {
			return strings.Contains(s, "GET /api/v1/collections") && strings.Contains(s, `non-empty "note"`)
		}) {
			t.Errorf("problems with GET non-read without note = %q, want missing note error", got)
		}
	})

	t.Run("preview route missing from auditExemptRoutes fails", func(t *testing.T) {
		withoutPreview := slices.DeleteFunc(slices.Clone(auditExemptRoutes), func(ex auditExemption) bool {
			return ex.method == http.MethodPost && ex.path == "/api/v1/alerts/preview"
		})
		got := parityProblems(baseRoutes, baseEntries, basePlanned, baseActions, withoutPreview)
		if !slices.ContainsFunc(got, func(s string) bool {
			return strings.Contains(s, "POST /api/v1/alerts/preview") && strings.Contains(s, "auditExemptRoutes")
		}) {
			t.Errorf("problems with preview missing from auditExemptRoutes = %q, want auditExemptRoutes error", got)
		}
	})
}
