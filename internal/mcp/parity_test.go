package mcp

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/core/access"
	"github.com/mr-karan/logchef/internal/oauth"
	"github.com/mr-karan/logchef/internal/parity"
	"github.com/mr-karan/logchef/pkg/models"
)

// mcpOnlyTools are composite or UI-extension MCP tools that have no dedicated
// 1:1 HTTP route in internal/parity/manifest.json (RFC 0012).
var mcpOnlyTools = []string{
	"compare_windows",
	"top_values",
	"open_investigation",
}

// isMutatingNonReadRoute reports whether e is a mutating HTTP route (POST, PUT,
// PATCH, DELETE) with a non-read effect. GET /api/v1/collections is excluded:
// its HTTP handler lazily creates a personal collection on first call, while
// MCP list_collections reads DB.ListCollectionsForUser directly and never writes.
func isMutatingNonReadRoute(e parity.Entry) bool {
	method, _, ok := parity.SplitRouteKey(e.Route)
	return ok && oauth.IsMutatingMethod(method) && e.Effect != parity.EffectRead
}

func isReadOnlyTool(tool mcp.Tool) bool {
	return tool.Annotations.ReadOnlyHint != nil && *tool.Annotations.ReadOnlyHint
}

func listedToolsWithAnnotations(t *testing.T, s *server.MCPServer, p *access.Principal) []mcp.Tool {
	t.Helper()
	var listed mcp.ListToolsResult
	if err := json.Unmarshal(rpc(t, s, p, "tools/list", map[string]any{}), &listed); err != nil {
		t.Fatalf("unmarshal tools/list: %v", err)
	}
	return listed.Tools
}

func registeredToolsMap(s *server.MCPServer) map[string]mcp.Tool {
	raw := s.ListTools()
	out := make(map[string]mcp.Tool, len(raw))
	for name, st := range raw {
		out[name] = st.Tool
	}
	return out
}

// mcpParityProblems asserts RFC 0012's MCP parity invariants:
//   - exact set equality across registered tools, tools/list under a full-capability
//     principal, toolScopes keys, and manifest mcp names plus mcpOnlyTools;
//   - every tool mapped to a mutating non-read route has an S2 action in
//     internal/oauth/actions.go, a registered fail-closed audit action, at least
//     one write scope in toolScopes, and ReadOnlyHint != true;
//   - every tool whose ReadOnlyHint != true is mapped to a mutating non-read route.
func mcpParityProblems(
	registered map[string]mcp.Tool,
	listed []mcp.Tool,
	scopes map[string][]models.TokenScope,
	entries []parity.Entry,
	actions map[oauth.RouteKey]oauth.Action,
) []string {
	var problems []string

	listedByName := make(map[string]mcp.Tool, len(listed))
	for i := range listed {
		listedByName[listed[i].Name] = listed[i]
	}

	mcpOnlySet := make(map[string]bool, len(mcpOnlyTools))
	for _, name := range mcpOnlyTools {
		mcpOnlySet[name] = true
	}

	manifestToolRoutes := make(map[string][]parity.Entry)
	expectedSet := make(map[string]bool, len(mcpOnlyTools))
	for _, name := range mcpOnlyTools {
		expectedSet[name] = true
	}
	for i := range entries {
		e := &entries[i]
		for _, toolName := range e.MCP {
			if mcpOnlySet[toolName] {
				problems = append(problems, fmt.Sprintf(
					"MCP tool %q is listed both in internal/parity/manifest.json (%s) and in mcpOnlyTools; remove it from mcpOnlyTools or manifest.json",
					toolName, e.Route,
				))
			}
			manifestToolRoutes[toolName] = append(manifestToolRoutes[toolName], *e)
			expectedSet[toolName] = true
		}
	}

	// 1. Exact set equality across registered, listed, toolScopes, and manifest+mcp_only.
	for name := range registered {
		if _, ok := scopes[name]; !ok {
			problems = append(problems, fmt.Sprintf(
				"registered MCP tool %q has no entry in toolScopes (internal/mcp/server.go); add its required scopes",
				name,
			))
		}
		if _, ok := listedByName[name]; !ok {
			problems = append(problems, fmt.Sprintf(
				"registered MCP tool %q was omitted from tools/list under a full-capability principal; check toolScopes and tool filtering in internal/mcp/server.go",
				name,
			))
		}
		if !expectedSet[name] {
			problems = append(problems, fmt.Sprintf(
				"registered MCP tool %q is not mapped in internal/parity/manifest.json (and not in mcpOnlyTools); map it to its route in manifest.json",
				name,
			))
		}
	}
	for name := range scopes {
		if _, ok := registered[name]; !ok {
			problems = append(problems, fmt.Sprintf(
				"stale toolScopes entry %q in internal/mcp/server.go matches no registered MCP tool; remove it from toolScopes",
				name,
			))
		}
	}
	for name := range listedByName {
		if _, ok := registered[name]; !ok {
			problems = append(problems, fmt.Sprintf(
				"tools/list returned %q which is not in registered tools",
				name,
			))
		}
	}
	for name := range expectedSet {
		if _, ok := registered[name]; !ok {
			if mcpOnlySet[name] {
				problems = append(problems, fmt.Sprintf(
					"mcpOnlyTools entry %q is not registered on newMCPServer; register it or remove it from mcpOnlyTools",
					name,
				))
			} else {
				problems = append(problems, fmt.Sprintf(
					"internal/parity/manifest.json maps MCP tool %q which is not registered on newMCPServer; register the tool or mark the route planned",
					name,
				))
			}
		}
	}

	// 2. Write-tool contracts (holds vacuously until P11 adds MCP write tools).
	writeTools := make(map[string]bool)
	for i := range entries {
		e := &entries[i]
		if !isMutatingNonReadRoute(*e) || len(e.MCP) == 0 {
			continue
		}
		key := oauth.RouteKey(e.Route)
		act, hasAction := actions[key]
		for _, toolName := range e.MCP {
			writeTools[toolName] = true

			if !hasAction {
				problems = append(problems, fmt.Sprintf(
					"MCP write tool %q (%s) has no S2 action in internal/oauth/actions.go; register its route action and disposition",
					toolName, e.Route,
				))
			} else {
				if act.Disposition == oauth.GrantDenied {
					problems = append(problems, fmt.Sprintf(
						"MCP write tool %q (%s) has S2 disposition GrantDenied in internal/oauth/actions.go; Tier B/C actions must not expose MCP tools",
						toolName, e.Route,
					))
				}
				// Once P11 adds MCP-side toolActions/toolAuditActions maps, P11 extends
				// this check to cross-check those maps against act.ID as well.
				if _, audited := audit.Lookup(string(act.ID)); !audited && act.ID != oauth.ActionReportRun {
					problems = append(problems, fmt.Sprintf(
						"MCP write tool %q (%s) action %q has no fail-closed audit action in internal/audit/actions.go",
						toolName, e.Route, act.ID,
					))
				}
			}

			if tool, ok := registered[toolName]; ok && isReadOnlyTool(tool) {
				problems = append(problems, fmt.Sprintf(
					"MCP write tool %q (%s) sets ReadOnlyHint=true; write tools must set ReadOnlyHint=false",
					toolName, e.Route,
				))
			}
			if tool, ok := listedByName[toolName]; ok && isReadOnlyTool(tool) {
				problems = append(problems, fmt.Sprintf(
					"MCP write tool %q (%s) advertises ReadOnlyHint=true in tools/list; write tools must set ReadOnlyHint=false",
					toolName, e.Route,
				))
			}

			if reqScopes, ok := scopes[toolName]; ok && !slices.ContainsFunc(reqScopes, oauth.IsWriteScope) {
				problems = append(problems, fmt.Sprintf(
					"MCP write tool %q (%s) requires no OAuth write scope in toolScopes (%v); require its area's write scope",
					toolName, e.Route, reqScopes,
				))
			}
		}
	}

	// 3. No unregistered or read-route tool may silently omit ReadOnlyHint=true.
	for name := range registered {
		tool := registered[name]
		if !isReadOnlyTool(tool) && !writeTools[name] {
			problems = append(problems, fmt.Sprintf(
				"MCP tool %q does not set ReadOnlyHint=true yet is not mapped to a mutating non-read route in internal/parity/manifest.json; apply readOnlyTool or map its write route",
				name,
			))
		}
	}

	slices.Sort(problems)
	return problems
}

func TestMCPToolParity(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	s := w.server()

	entries, err := parity.LoadManifest()
	if err != nil {
		t.Fatalf("parity.LoadManifest: %v", err)
	}

	registered := registeredToolsMap(s)
	listed := listedToolsWithAnnotations(t, s, session(w.admin))
	for _, p := range mcpParityProblems(registered, listed, toolScopes, entries, oauth.RouteActions()) {
		t.Error(p)
	}
}

// TestMCPAssistantPrincipalSeesZeroWriteTools verifies RFC 0012's Ask Chef
// invariant: access.AssistantPrincipal sees zero write tools in tools/list,
// holds zero write scopes, and is denied on tools/call for any write tool.
func TestMCPAssistantPrincipalSeesZeroWriteTools(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	s := w.server()

	entries, err := parity.LoadManifest()
	if err != nil {
		t.Fatalf("parity.LoadManifest: %v", err)
	}

	writeTools := make(map[string]bool)
	for i := range entries {
		e := &entries[i]
		if isMutatingNonReadRoute(*e) {
			for _, name := range e.MCP {
				writeTools[name] = true
			}
		}
	}
	registered := registeredToolsMap(s)
	for name := range registered {
		if !isReadOnlyTool(registered[name]) {
			writeTools[name] = true
		}
	}

	// Use a global admin user to prove Ask Chef never inherits admin write power.
	assistant := access.AssistantPrincipal(w.admin)

	for _, writeScope := range oauth.WriteScopes {
		if err := assistant.Require(writeScope); err == nil {
			t.Errorf("access.AssistantPrincipal unexpectedly holds write scope %q; Ask Chef must stay strictly read-only", writeScope)
		}
	}

	listed := listedToolsWithAnnotations(t, s, &assistant)
	if len(listed) == 0 {
		t.Fatal("access.AssistantPrincipal saw 0 tools in tools/list; expected read-only investigation tools")
	}
	for i := range listed {
		tool := &listed[i]
		if !isReadOnlyTool(*tool) {
			t.Errorf("Ask Chef (AssistantPrincipal) saw non-read-only tool %q in tools/list", tool.Name)
		}
		if writeTools[tool.Name] {
			t.Errorf("Ask Chef (AssistantPrincipal) saw write tool %q in tools/list", tool.Name)
		}
		if slices.ContainsFunc(toolScopes[tool.Name], oauth.IsWriteScope) {
			t.Errorf("Ask Chef (AssistantPrincipal) saw tool %q requiring write scope %v", tool.Name, toolScopes[tool.Name])
		}
	}

	// Every registered write tool (vacuous today, active once P11 registers write
	// tools) must be denied on tools/call for AssistantPrincipal.
	for name := range writeTools {
		result, rpcErr := rpcRaw(t, s, &assistant, "tools/call", map[string]any{"name": name, "arguments": map[string]any{}})
		if len(rpcErr) > 0 {
			continue
		}
		var callRes toolResult
		if err := json.Unmarshal(result, &callRes); err != nil || !callRes.IsError {
			t.Errorf("Ask Chef (AssistantPrincipal) tools/call %q succeeded (%s); write tools must be denied", name, result)
		}
	}

	// Also prove tools/call denial is live today for tools outside assistantScopes
	// (e.g. list_dashboards) and for unexposed write tool names.
	for _, denied := range []string{"list_dashboards", "create_alert"} {
		result, rpcErr := rpcRaw(t, s, &assistant, "tools/call", map[string]any{"name": denied, "arguments": map[string]any{}})
		if len(rpcErr) == 0 {
			var callRes toolResult
			if err := json.Unmarshal(result, &callRes); err != nil || !callRes.IsError {
				t.Errorf("Ask Chef (AssistantPrincipal) tools/call %q was not denied: result=%s", denied, result)
			}
		}
	}
}

// TestMCPParityMutationChecks exercises the MCP write-tool and set-equality
// parity assertions directly so the vacuous write checks stay proven real code.
func TestMCPParityMutationChecks(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	s := w.server()
	baseEntries, err := parity.LoadManifest()
	if err != nil {
		t.Fatalf("parity.LoadManifest: %v", err)
	}
	baseRegistered := registeredToolsMap(s)
	baseListed := listedToolsWithAnnotations(t, s, session(w.admin))
	baseActions := oauth.RouteActions()

	t.Run("unmapped registered tool fails", func(t *testing.T) {
		reg := maps.Clone(baseRegistered)
		extra := mcp.NewTool("rogue_tool", readOnlyTool)
		reg["rogue_tool"] = extra
		listed := append(slices.Clone(baseListed), extra)
		scopes := maps.Clone(toolScopes)
		scopes["rogue_tool"] = []models.TokenScope{models.TokenScopeLogsRead}

		got := mcpParityProblems(reg, listed, scopes, baseEntries, baseActions)
		if !slices.ContainsFunc(got, func(msg string) bool {
			return strings.Contains(msg, `"rogue_tool"`) && strings.Contains(msg, "manifest.json")
		}) {
			t.Errorf("problems with unmapped tool = %q, want manifest mapping error", got)
		}
	})

	t.Run("write tool with ReadOnlyHint=true or missing write scope fails", func(t *testing.T) {
		entries := slices.Clone(baseEntries)
		idx := slices.IndexFunc(entries, func(e parity.Entry) bool { return e.Route == "POST /api/v1/alerts" })
		if idx < 0 {
			t.Fatal("POST /api/v1/alerts not in manifest")
		}
		entries[idx].MCP = parity.StringList{"create_alert"}
		entries[idx].Planned = false

		badWriteTool := mcp.NewTool("create_alert", readOnlyTool)
		reg := maps.Clone(baseRegistered)
		reg["create_alert"] = badWriteTool
		listed := append(slices.Clone(baseListed), badWriteTool)
		scopes := maps.Clone(toolScopes)
		scopes["create_alert"] = []models.TokenScope{models.TokenScopeAlertsRead}

		got := mcpParityProblems(reg, listed, scopes, entries, baseActions)
		if !slices.ContainsFunc(got, func(msg string) bool {
			return strings.Contains(msg, `"create_alert"`) && strings.Contains(msg, "ReadOnlyHint=true")
		}) {
			t.Errorf("problems with ReadOnlyHint=true write tool = %q, want ReadOnlyHint error", got)
		}
		if !slices.ContainsFunc(got, func(msg string) bool {
			return strings.Contains(msg, `"create_alert"`) && strings.Contains(msg, "write scope")
		}) {
			t.Errorf("problems with read-scoped write tool = %q, want write scope error", got)
		}

		// Fixing ReadOnlyHint=false and adding alerts:write makes the check pass cleanly.
		goodWriteTool := mcp.NewTool("create_alert")
		goodWriteTool.Annotations.ReadOnlyHint = new(false)
		reg["create_alert"] = goodWriteTool
		listed[len(listed)-1] = goodWriteTool
		scopes["create_alert"] = []models.TokenScope{models.TokenScopeAlertsWrite}
		if gotClean := mcpParityProblems(reg, listed, scopes, entries, baseActions); len(gotClean) != 0 {
			t.Errorf("valid write tool produced unexpected problems: %q", gotClean)
		}

		// Removing the S2 action from oauth.RouteActions makes the check fail.
		noAction := maps.Clone(baseActions)
		delete(noAction, "POST /api/v1/alerts")
		gotNoAction := mcpParityProblems(reg, listed, scopes, entries, noAction)
		if !slices.ContainsFunc(gotNoAction, func(msg string) bool {
			return strings.Contains(msg, `"create_alert"`) && strings.Contains(msg, "actions.go")
		}) {
			t.Errorf("problems without S2 action = %q, want actions.go error", gotNoAction)
		}
	})
}
