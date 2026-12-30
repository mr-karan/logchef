package models

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The logchef-setup skill tells an agent to create a dashboard with an exact
// body through the CLI. The body must pass the schema 2 validator that
// POST /dashboards runs, and the CLI must declare every feature the body uses,
// or the agent gets back a dashboard it cannot edit.
func TestSetupSkillDashboardExample(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", ".agents", "skills", "logchef-setup", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	skill := string(raw)

	var req CreateDashboardRequest
	dec := json.NewDecoder(strings.NewReader(fencedBlockAfter(t, skill, "(`dashboard.json`):", "json")))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		t.Fatalf("the dashboard body does not decode as a create request: %v", err)
	}
	if req.Name == "" || len(req.Panels) == 0 {
		t.Fatalf("the dashboard body has no name or no panels: %+v", req)
	}
	if _, err := CanonicalDashboardPanels(req.Panels); err != nil {
		t.Fatalf("the dashboard body fails the schema 2 validator: %v", err)
	}

	features := cliDashboardFeatures(t)
	client, err := ParseDashboardClient(new("2"), features)
	if err != nil {
		t.Fatal(err)
	}
	for name := range strings.SplitSeq(features, ",") {
		if !KnownDashboardFeature(strings.TrimSpace(name)) {
			t.Errorf("the CLI declares %q, which this server does not know", name)
		}
	}
	canonical, err := CanonicalDashboardPanels(req.Panels)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range DashboardPanelsStoredFeatures(canonical) {
		if !client.Supports(name) {
			t.Errorf("the dashboard body uses %q, which the CLI does not declare: %q", name, features)
		}
	}
}

// fencedBlockAfter returns the body of the first fenced block of lang that
// follows marker.
func fencedBlockAfter(t *testing.T, doc, marker, lang string) string {
	t.Helper()
	_, rest, ok := strings.Cut(doc, marker)
	if !ok {
		t.Fatalf("the skill has no %q", marker)
	}
	_, rest, ok = strings.Cut(rest, "```"+lang+"\n")
	if !ok {
		t.Fatalf("no ```%s block follows %q", lang, marker)
	}
	block, _, ok := strings.Cut(rest, "\n```")
	if !ok {
		t.Fatalf("the ```%s block after %q is not closed", lang, marker)
	}
	return block
}

// cliDashboardFeatures returns the features that the CLI sends to the server.
func cliDashboardFeatures(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "cli", "crates", "logchef-core", "src", "api", "dashboards.rs"))
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`DASHBOARD_FEATURES: &str = "([^"]+)"`).FindSubmatch(raw)
	if match == nil {
		t.Fatal("the CLI has no DASHBOARD_FEATURES")
	}
	return string(match[1])
}
