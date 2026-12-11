package parity

import (
	"strings"
	"testing"
)

func TestParityMatrixRender(t *testing.T) {
	t.Parallel()
	entries, err := LoadManifest()
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	var out strings.Builder
	if err := RenderMarkdownMatrix(&out, entries); err != nil {
		t.Fatalf("RenderMarkdownMatrix: %v", err)
	}
	md := out.String()
	for _, want := range []string{
		"# Logchef Agent Parity Matrix",
		"POST /api/v1/alerts/preview",
		"DELETE /api/v1/me/connected-apps/:grantID/writes",
		"POST /api/v1/reports/:reportID/preview",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("rendered matrix missing %q", want)
		}
	}
	if _, err := ParseManifest([]byte(`[{"route":"GET /x","tier":"A","effect":"read","unknown_key":1}]`)); err == nil {
		t.Error("ParseManifest accepted an unknown JSON field")
	}
}
