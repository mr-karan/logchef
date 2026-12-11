// Package parity loads and formats Logchef's checked-in route parity manifest
// (RFC 0012). Tests in internal/server, internal/mcp, and the Rust CLI validate
// live routes, MCP tools, and clap commands against manifest.json and
// planned.txt.
package parity

import (
	"bufio"
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

//go:embed manifest.json
var embeddedManifestJSON []byte

//go:embed planned.txt
var embeddedPlannedTxt []byte

// Tier classifies how an HTTP route is exposed across CLI, MCP, and sessions.
type Tier string

const (
	// TierA is an agent-facing route: covered by CLI and MCP (unless mcp_exempt
	// or class: preview).
	TierA Tier = "A"
	// TierB is an operator-facing route: covered by CLI only (never MCP).
	TierB Tier = "B"
	// TierC is a human-only route: browser session + Origin enforced by server.
	TierC Tier = "C"
	// TierD is an exempt route: protocol, infrastructure, UI-only, AI assistant,
	// or transport variant.
	TierD Tier = "D"
)

// Valid reports whether t is in the closed Tier enum.
func (t Tier) Valid() bool {
	switch t {
	case TierA, TierB, TierC, TierD:
		return true
	default:
		return false
	}
}

// Effect classifies the side effect of an HTTP route.
type Effect string

const (
	EffectRead        Effect = "read"
	EffectWrite       Effect = "write"
	EffectSend        Effect = "send"
	EffectDestructive Effect = "destructive"
	EffectAccess      Effect = "access"
	EffectCredential  Effect = "credential"
)

// Valid reports whether e is in the closed Effect enum.
func (e Effect) Valid() bool {
	switch e {
	case EffectRead, EffectWrite, EffectSend, EffectDestructive, EffectAccess, EffectCredential:
		return true
	default:
		return false
	}
}

// ExemptReason is the closed enum of reasons a Tier C or D route has no CLI or
// MCP surface.
type ExemptReason string

const (
	ExemptHumanOnly   ExemptReason = "human_only"
	ExemptProtocol    ExemptReason = "protocol"
	ExemptInfra       ExemptReason = "infra"
	ExemptUIOnly      ExemptReason = "ui_only"
	ExemptAIAssistant ExemptReason = "ai_assistant"
)

// Valid reports whether r is in the closed ExemptReason enum.
func (r ExemptReason) Valid() bool {
	switch r {
	case ExemptHumanOnly, ExemptProtocol, ExemptInfra, ExemptUIOnly, ExemptAIAssistant:
		return true
	default:
		return false
	}
}

// MCPExemptReason is the closed enum of reasons a Tier A route has no MCP tool.
type MCPExemptReason string

const (
	MCPExemptStream        MCPExemptReason = "stream"
	MCPExemptFileExport    MCPExemptReason = "file_export"
	MCPExemptSyncCall      MCPExemptReason = "sync_call"
	MCPExemptCLITeamHelper MCPExemptReason = "cli_team_helper"
)

// Valid reports whether r is in the closed MCPExemptReason enum.
func (r MCPExemptReason) Valid() bool {
	switch r {
	case MCPExemptStream, MCPExemptFileExport, MCPExemptSyncCall, MCPExemptCLITeamHelper:
		return true
	default:
		return false
	}
}

// RouteClass tags special route categories in manifest.json.
type RouteClass string

const (
	// ClassPreview marks a dedicated dry-run preview route (RFC 0012).
	ClassPreview RouteClass = "preview"
)

// Valid reports whether c is empty or in the closed RouteClass enum.
func (c RouteClass) Valid() bool {
	return c == "" || c == ClassPreview
}

// StringList unmarshals either a single JSON string ("alerts create") or a
// non-empty array of strings (["alerts update", "alerts pause", "alerts resume"]).
type StringList []string

// UnmarshalJSON parses a single non-empty string or an array of non-empty strings.
func (s *StringList) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*s = nil
		return nil
	}
	if trimmed[0] == '"' {
		var single string
		if err := json.Unmarshal(trimmed, &single); err != nil {
			return err
		}
		if strings.TrimSpace(single) == "" {
			return errors.New("parity string list contains an empty value")
		}
		*s = StringList{single}
		return nil
	}
	var many []string
	if err := json.Unmarshal(trimmed, &many); err != nil {
		return fmt.Errorf("expected string or array of strings: %w", err)
	}
	if len(many) == 0 {
		return errors.New("parity string list array must not be empty")
	}
	seen := make(map[string]bool, len(many))
	for _, v := range many {
		if strings.TrimSpace(v) == "" {
			return errors.New("parity string list contains an empty value")
		}
		if seen[v] {
			return fmt.Errorf("parity string list contains duplicate value %q", v)
		}
		seen[v] = true
	}
	*s = StringList(many)
	return nil
}

// Entry is one route record in internal/parity/manifest.json.
type Entry struct {
	Route     string          `json:"route"`
	Tier      Tier            `json:"tier"`
	Effect    Effect          `json:"effect"`
	CLI       StringList      `json:"cli,omitempty"`
	MCP       StringList      `json:"mcp,omitempty"`
	Exempt    ExemptReason    `json:"exempt,omitempty"`
	MCPExempt MCPExemptReason `json:"mcp_exempt,omitempty"`
	Class     RouteClass      `json:"class,omitempty"`
	PreviewOf string          `json:"preview_of,omitempty"`
	VariantOf string          `json:"variant_of,omitempty"`
	Planned   bool            `json:"planned,omitempty"`
	Note      string          `json:"note,omitempty"`
}

// LoadManifest parses the embedded internal/parity/manifest.json.
func LoadManifest() ([]Entry, error) {
	return ParseManifest(embeddedManifestJSON)
}

// ParseManifest decodes manifest JSON strictly, rejecting unknown fields or
// trailing tokens.
func ParseManifest(data []byte) ([]Entry, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var entries []Entry
	if err := dec.Decode(&entries); err != nil {
		return nil, fmt.Errorf("decode parity manifest: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, errors.New("decode parity manifest: unexpected trailing data")
	}
	return entries, nil
}

// LoadPlanned parses the embedded internal/parity/planned.txt.
func LoadPlanned() ([]string, error) {
	return ParsePlanned(embeddedPlannedTxt)
}

// ParsePlanned reads normalized route keys from planned.txt (one per line,
// ignoring blank lines and '#' comments).
func ParsePlanned(data []byte) ([]string, error) {
	var routes []string
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		routes = append(routes, line)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan planned routes: %w", err)
	}
	return routes, nil
}

// SplitRouteKey splits "METHOD /path" into method and path.
func SplitRouteKey(route string) (method, path string, ok bool) {
	method, path, ok = strings.Cut(route, " ")
	if !ok || method == "" || !strings.HasPrefix(path, "/") || strings.Contains(path, " ") {
		return "", "", false
	}
	return method, path, true
}

// Summary holds aggregate parity counts by category and tier.
type Summary struct {
	Total   int
	Mapped  int
	Preview int
	Variant int
	Exempt  int
	Planned int
	ByTier  map[Tier]*TierSummary
}

// TierSummary holds counts for one tier.
type TierSummary struct {
	Total   int
	Mapped  int
	Preview int
	Variant int
	Exempt  int
	Planned int
}

// ClassifyEntry returns a route's primary status category: "planned",
// "preview", "variant", "exempt", or "mapped".
func ClassifyEntry(e Entry) string {
	switch {
	case e.Planned:
		return "planned"
	case e.Class == ClassPreview:
		return "preview"
	case e.VariantOf != "":
		return "variant"
	case e.Exempt != "":
		return "exempt"
	default:
		return "mapped"
	}
}

// Summarize computes aggregate route counts across tiers and categories.
func Summarize(entries []Entry) Summary {
	s := Summary{
		ByTier: map[Tier]*TierSummary{
			TierA: {},
			TierB: {},
			TierC: {},
			TierD: {},
		},
	}
	for i := range entries {
		e := &entries[i]
		s.Total++
		ts := s.ByTier[e.Tier]
		if ts == nil {
			ts = &TierSummary{}
			s.ByTier[e.Tier] = ts
		}
		ts.Total++
		switch ClassifyEntry(*e) {
		case "planned":
			s.Planned++
			ts.Planned++
		case "preview":
			s.Preview++
			ts.Preview++
		case "variant":
			s.Variant++
			ts.Variant++
		case "exempt":
			s.Exempt++
			ts.Exempt++
		default:
			s.Mapped++
			ts.Mapped++
		}
	}
	return s
}

// RenderMarkdownMatrix writes a Markdown capability matrix derived from entries.
func RenderMarkdownMatrix(w io.Writer, entries []Entry) error {
	sum := Summarize(entries)

	var b strings.Builder
	b.WriteString("# Logchef Agent Parity Matrix\n\n")
	b.WriteString("Generated from `internal/parity/manifest.json` (`just parity-matrix`).\n\n")
	b.WriteString("## Summary\n\n")
	b.WriteString("| Tier | Total | Mapped | Preview | Variant | Exempt | Planned |\n")
	b.WriteString("|---|---:|---:|---:|---:|---:|---:|\n")
	for _, tier := range []Tier{TierA, TierB, TierC, TierD} {
		ts := sum.ByTier[tier]
		fmt.Fprintf(&b, "| %s | %d | %d | %d | %d | %d | %d |\n",
			tier, ts.Total, ts.Mapped, ts.Preview, ts.Variant, ts.Exempt, ts.Planned)
	}
	fmt.Fprintf(&b, "| **Total** | **%d** | **%d** | **%d** | **%d** | **%d** | **%d** |\n\n",
		sum.Total, sum.Mapped, sum.Preview, sum.Variant, sum.Exempt, sum.Planned)

	b.WriteString("## Routes\n\n")
	b.WriteString("| Route | Tier | Effect | CLI | MCP | Status | Note |\n")
	b.WriteString("|---|---|---|---|---|---|---|\n")

	sorted := slices.Clone(entries)
	slices.SortFunc(sorted, func(a, c Entry) int {
		if a.Tier != c.Tier {
			return strings.Compare(string(a.Tier), string(c.Tier))
		}
		return strings.Compare(a.Route, c.Route)
	})

	for i := range sorted {
		e := &sorted[i]
		fmt.Fprintf(&b, "| `%s` | %s | `%s` | %s | %s | %s | %s |\n",
			e.Route,
			e.Tier,
			e.Effect,
			formatCodeList(e.CLI),
			formatMCPCell(*e),
			formatStatusCell(*e),
			escapeMarkdownCell(e.Note),
		)
	}

	_, err := io.WriteString(w, b.String())
	return err
}

func formatCodeList(items StringList) string {
	if len(items) == 0 {
		return "—"
	}
	parts := make([]string, len(items))
	for i, item := range items {
		parts[i] = "`" + escapeMarkdownCell(item) + "`"
	}
	return strings.Join(parts, ", ")
}

func formatMCPCell(e Entry) string {
	switch {
	case len(e.MCP) > 0:
		return formatCodeList(e.MCP)
	case e.MCPExempt != "":
		return fmt.Sprintf("exempt (%#q)", string(e.MCPExempt))
	case e.Class == ClassPreview:
		return "via `dry_run`"
	case e.Tier == TierB:
		return "n/a (Tier B)"
	default:
		return "—"
	}
}

func formatStatusCell(e Entry) string {
	switch ClassifyEntry(e) {
	case "planned":
		return "planned"
	case "preview":
		return fmt.Sprintf("preview of %#q", e.PreviewOf)
	case "variant":
		return fmt.Sprintf("variant of %#q", e.VariantOf)
	case "exempt":
		return fmt.Sprintf("exempt (%#q)", string(e.Exempt))
	default:
		return "mapped"
	}
}

func escapeMarkdownCell(s string) string {
	return strings.ReplaceAll(s, "|", `\|`)
}
