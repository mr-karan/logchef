package storetest

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

// AIModelUpgradeCase is a settings table at the schema version before
// move_ai_model_off_gpt4o, and the ai.model the migration must leave.
type AIModelUpgradeCase struct {
	Name string
	// Seed is portable SQL run before the migration.
	Seed []string
	// WantModel is the ai.model after the migration; empty means no row.
	WantModel string
}

func aiSetting(key, value string) string {
	return fmt.Sprintf(`INSERT INTO system_settings (key, value, value_type, category, description, is_sensitive)
		VALUES ('%s', '%s', 'string', 'ai', '', FALSE)`, key, value)
}

// AIModelUpgradeCases cover when the migration moves gpt-4o to gpt-6-luna:
// only the exact gpt-4o on OpenAI's API, regional endpoints included.
var AIModelUpgradeCases = append(baseURLCases(), []AIModelUpgradeCase{
	{
		Name:      "default OpenAI base URL",
		Seed:      []string{aiSetting("ai.model", "gpt-4o"), aiSetting("ai.base_url", "https://api.openai.com/v1")},
		WantModel: "gpt-6-luna",
	},
	{
		Name:      "OpenAI base URL with a trailing slash",
		Seed:      []string{aiSetting("ai.model", "gpt-4o"), aiSetting("ai.base_url", "https://api.openai.com/v1/")},
		WantModel: "gpt-6-luna",
	},
	{
		Name:      "empty base URL",
		Seed:      []string{aiSetting("ai.model", "gpt-4o"), aiSetting("ai.base_url", "")},
		WantModel: "gpt-6-luna",
	},
	{
		Name: "openai provider row",
		Seed: []string{
			aiSetting("ai.model", "gpt-4o"), aiSetting("ai.base_url", "https://api.openai.com/v1"), aiSetting("ai.provider", "openai"),
		},
		WantModel: "gpt-6-luna",
	},
	{
		Name:      "custom base URL",
		Seed:      []string{aiSetting("ai.model", "gpt-4o"), aiSetting("ai.base_url", "https://example.openai.azure.com/openai/v1")},
		WantModel: "gpt-4o",
	},
	{
		Name: "bedrock provider row",
		Seed: []string{
			aiSetting("ai.model", "gpt-4o"), aiSetting("ai.base_url", "https://api.openai.com/v1"), aiSetting("ai.provider", "bedrock"),
		},
		WantModel: "gpt-4o",
	},
	{
		Name:      "no base URL row",
		Seed:      []string{aiSetting("ai.model", "gpt-4o")},
		WantModel: "gpt-4o",
	},
	{
		Name:      "model already changed",
		Seed:      []string{aiSetting("ai.model", "gpt-4.1"), aiSetting("ai.base_url", "https://api.openai.com/v1")},
		WantModel: "gpt-4.1",
	},
	{
		Name:      "other gpt-4o snapshot",
		Seed:      []string{aiSetting("ai.model", "gpt-4o-mini"), aiSetting("ai.base_url", "https://api.openai.com/v1")},
		WantModel: "gpt-4o-mini",
	},
	{
		Name: "no ai settings",
		Seed: []string{`INSERT INTO system_settings (key, value, value_type, category, description, is_sensitive)
			VALUES ('server.frontend_url', 'https://logs.example.com', 'string', 'server', '', FALSE)`},
	},
	{
		Name: "empty table",
	},
}...)

// baseURLCases store gpt-4o beside each base URL. Those of OpenAI's API
// move it; every other one keeps it.
func baseURLCases() []AIModelUpgradeCase {
	var cases []AIModelUpgradeCase
	for _, c := range []struct {
		baseURL string
		openAI  bool
	}{
		{"https://eu.api.openai.com/v1", true},
		{"https://eu.api.openai.com/v1/", true},
		{"https://us.api.openai.com/v1", true},
		{"http://api.openai.com/v1", false},
		{"https://api.openai.com", false},
		{"https://api.openai.com/v1//", false},
		{"https://a.b.api.openai.com/v1", false},
		{"https://x/.api.openai.com/v1", false},
		{"https://user@eu.api.openai.com/v1", false},
		{"https://EU.api.openai.com/v1", false},
		{"https://api.openai.com:8443/v1", false},
		{"https://evil.example/api.openai.com/v1", false},
	} {
		want := "gpt-4o"
		if c.openAI {
			want = "gpt-6-luna"
		}
		cases = append(cases, AIModelUpgradeCase{
			Name:      "base URL " + c.baseURL,
			Seed:      []string{aiSetting("ai.model", "gpt-4o"), aiSetting("ai.base_url", c.baseURL)},
			WantModel: want,
		})
	}
	return cases
}

// CheckAIModelUpgrade asserts the ai.model that c expects.
func CheckAIModelUpgrade(t *testing.T, s store.Store, c AIModelUpgradeCase) {
	t.Helper()
	got, err := s.GetSetting(context.Background(), "ai.model")
	if c.WantModel == "" {
		if !errors.Is(err, models.ErrNotFound) {
			t.Errorf("ai.model = %q, %v; want no row", got, err)
		}
		return
	}
	if err != nil || got != c.WantModel {
		t.Errorf("ai.model = %q, %v; want %q", got, err, c.WantModel)
	}
}
