package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	ch "github.com/ClickHouse/clickhouse-go/v2"

	"github.com/mr-karan/logchef/internal/core/access"
	"github.com/mr-karan/logchef/pkg/models"
)

// backendRow is one seeded log line. The rows span the hour before the test
// starts, so both halves of the window hold several rows.
type backendRow struct {
	at     time.Time
	method string
	level  string
	status int
}

func backendRows(now time.Time) []backendRow {
	rows := make([]backendRow, 12)
	for i := range rows {
		rows[i] = backendRow{at: now.Add(-58*time.Minute + time.Duration(i)*5*time.Minute), method: "GET", level: "info", status: 200}
		if i%2 == 1 {
			rows[i].method = "POST"
		}
		if i%3 == 0 {
			rows[i].level, rows[i].status = "error", 500
		}
	}
	return rows
}

// T-MCP-8: real ClickHouse and VictoriaLogs queries through the HTTP handler
// that NewServer returns. Each backend runs when its address is set, and seeds
// its own rows in the hour before the test starts.
func TestRealBackendsThroughHTTPHandler(t *testing.T) {
	chAddr := os.Getenv("LOGCHEF_TEST_CLICKHOUSE_ADDR")
	vlURL := strings.TrimRight(os.Getenv("LOGCHEF_TEST_VICTORIALOGS_URL"), "/")
	if chAddr == "" && vlURL == "" {
		t.Skip("set LOGCHEF_TEST_CLICKHOUSE_ADDR or LOGCHEF_TEST_VICTORIALOGS_URL to run against a real backend")
	}
	now := time.Now().UTC()
	rows := backendRows(now)

	t.Run("clickhouse", func(t *testing.T) {
		if chAddr == "" {
			t.Skip("set LOGCHEF_TEST_CLICKHOUSE_ADDR to run against ClickHouse")
		}
		w := newWorld(t)
		source, table := addClickHouseSource(t, w, chAddr, rows)
		c := newMCPClient(t, w)

		c.runBackendChecks(t, source, now, string(models.QueryLanguageClickHouseSQL), "SELECT * FROM default."+table+" ORDER BY timestamp DESC LIMIT 3")

		// Backend diagnostics stay visible so the model can fix its query.
		diagnostic := c.postResult(t, "query_logs", map[string]any{"team_id": w.team, "source_id": source.ID,
			"raw_sql": "SELECT no_such_column FROM default." + table + " LIMIT 1"})
		if !diagnostic.IsError || !strings.Contains(diagnostic.text(), "no_such_column") || strings.Contains(diagnostic.text(), "internal error") {
			t.Fatalf("query_logs with a bad column = %q, want the ClickHouse diagnostic", diagnostic.text())
		}

		start, _, end := isoWindow(now)
		result := c.post(t, "top_values", map[string]any{"team_id": w.team, "source_id": source.ID, "fields": []string{"method", "missing_field"},
			"start_time": start, "end_time": end, "limit": 3})
		var top TopValuesResult
		if err := json.Unmarshal(result.StructuredContent, &top); err != nil {
			t.Fatal(err)
		}
		if len(top.Fields) != 2 || len(top.Fields[0].Values) != 2 || top.Fields[1].Values != nil {
			t.Fatalf("top values = %+v, want GET and POST for method and nothing for missing_field", top)
		}

		var first QueryResult
		result = c.post(t, "query_logchefql", map[string]any{"team_id": w.team, "source_id": source.ID, "query": "", "start_time": start, "end_time": end, "limit": 1})
		if err := json.Unmarshal(result.StructuredContent, &first); err != nil || len(first.Logs) != 1 {
			t.Fatalf("first row = %+v, %v", first, err)
		}
		result = c.post(t, "get_log_context", map[string]any{"team_id": w.team, "source_id": source.ID,
			"timestamp": timestampMillis(t, first.Logs[0]["timestamp"]), "before_limit": 2, "after_limit": 2})
		if !strings.Contains(result.text(), "target_logs") {
			t.Fatalf("log context = %s", result.text())
		}
		c.checkAdmissions(t)
	})

	t.Run("victorialogs", func(t *testing.T) {
		if vlURL == "" {
			t.Skip("set LOGCHEF_TEST_VICTORIALOGS_URL to run against VictoriaLogs")
		}
		w := newWorld(t)
		source := addVictoriaLogsSource(t, w, vlURL, rows)
		c := newMCPClient(t, w)
		c.waitForRows(t, source, now, len(rows))

		c.runBackendChecks(t, source, now, string(models.QueryLanguageLogsQL), "* | limit 3")
		c.checkAdmissions(t)
	})

	// One world with both backends: a single get_sources answer lists both
	// sources as connected.
	t.Run("both backends", func(t *testing.T) {
		if chAddr == "" || vlURL == "" {
			t.Skip("set both LOGCHEF_TEST_CLICKHOUSE_ADDR and LOGCHEF_TEST_VICTORIALOGS_URL")
		}
		w := newWorld(t)
		chSource, _ := addClickHouseSource(t, w, chAddr, rows)
		vlSource := addVictoriaLogsSource(t, w, vlURL, rows)
		c := newMCPClient(t, w)
		c.waitForRows(t, vlSource, now, len(rows))
		connected := c.connectedSources(t)
		if !connected[int(chSource.ID)] || !connected[int(vlSource.ID)] {
			t.Fatalf("connected sources = %v, want ClickHouse %d and VictoriaLogs %d", connected, chSource.ID, vlSource.ID)
		}
	})
}

// addClickHouseSource seeds rows into a new ClickHouse table and links a
// source over it to the world's team.
func addClickHouseSource(t *testing.T, w *world, addr string, rows []backendRow) (source *models.Source, table string) {
	t.Helper()
	table = seedClickHouseRows(t, addr, rows)
	source = &models.Source{
		Name: "mcp-http", SourceType: models.SourceTypeClickHouse, MetaTSField: "timestamp",
		Connection: models.ConnectionInfo{Host: addr, Username: "default", Database: "default", TableName: table},
	}
	addSource(t, w, source)
	return source, table
}

// addVictoriaLogsSource seeds rows tagged with a run id and links a source
// scoped to that id to the world's team.
func addVictoriaLogsSource(t *testing.T, w *world, baseURL string, rows []backendRow) *models.Source {
	t.Helper()
	runID := fmt.Sprintf("mcp_backends_%d", time.Now().UnixNano())
	seedVictoriaLogsRows(t, baseURL, runID, rows)
	conn, err := json.Marshal(models.VictoriaLogsConnectionInfo{BaseURL: baseURL, Scope: models.VictoriaLogsScope{Query: fmt.Sprintf("test_run:=%q", runID)}})
	if err != nil {
		t.Fatal(err)
	}
	source := &models.Source{Name: "vl", SourceType: models.SourceTypeVictoriaLogs, MetaTSField: "_time", ConnectionConfig: conn}
	addSource(t, w, source)
	// The background health checks do not run here.
	provider, err := w.ds.ProviderForSource(source)
	if err != nil {
		t.Fatal(err)
	}
	if !provider.CheckSourceConnectionStatus(t.Context(), source) {
		t.Fatal("VictoriaLogs failed its health check")
	}
	return source
}

func addSource(t *testing.T, w *world, source *models.Source) {
	t.Helper()
	if err := w.db.CreateSource(t.Context(), source); err != nil {
		t.Fatalf("CreateSource: %v", err)
	}
	w.link(t, w.team, source.ID)
	if err := w.ds.InitializeSource(t.Context(), source); err != nil {
		t.Fatalf("InitializeSource: %v", err)
	}
}

// isoWindow is the hour before now, split at its middle, in the form the
// investigation panel sends (Date.toISOString()).
func isoWindow(now time.Time) (start, mid, end string) {
	const iso = "2006-01-02T15:04:05.000Z"
	return now.Add(-time.Hour).Format(iso), now.Add(-30 * time.Minute).Format(iso), now.Add(time.Minute).Format(iso)
}

func seedClickHouseRows(t *testing.T, addr string, rows []backendRow) string {
	t.Helper()
	conn, err := ch.Open(&ch.Options{Addr: []string{addr}, Protocol: ch.Native})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	table := fmt.Sprintf("mcp_backends_%d", time.Now().UnixNano())
	if err := conn.Exec(t.Context(), "CREATE TABLE default."+table+" (timestamp DateTime64(3, 'UTC'), method String, level String, status UInt16) ENGINE = MergeTree ORDER BY timestamp"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Exec(context.Background(), "DROP TABLE default."+table) })
	batch, err := conn.PrepareBatch(t.Context(), "INSERT INTO default."+table)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if err := batch.Append(row.at, row.method, row.level, uint16(row.status)); err != nil {
			t.Fatal(err)
		}
	}
	if err := batch.Send(); err != nil {
		t.Fatal(err)
	}
	return table
}

func seedVictoriaLogsRows(t *testing.T, baseURL, runID string, rows []backendRow) {
	t.Helper()
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	for _, row := range rows {
		record := map[string]any{"_time": row.at.Format(time.RFC3339Nano), "_msg": row.method + " request", "test_run": runID,
			"method": row.method, "level": row.level, "status": fmt.Sprint(row.status)}
		if err := encoder.Encode(record); err != nil {
			t.Fatal(err)
		}
	}
	resp, err := http.Post(baseURL+"/insert/jsonline?_time_field=_time&_msg_field=_msg", "application/stream+json", &body)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		t.Fatalf("ingest status %d", resp.StatusCode)
	}
}

// mcpClient calls tools through the handler that NewServer returns, as a team
// member with a read-only token.
type mcpClient struct {
	w       *world
	handler http.Handler
	member  access.Principal
}

func newMCPClient(t *testing.T, w *world) *mcpClient {
	t.Helper()
	c := &mcpClient{w: w, handler: NewServer(w.deps()), member: access.APITokenPrincipal(w.member, &models.APIToken{Scopes: []models.TokenScope{
		models.TokenScopeTeamsRead, models.TokenScopeSourcesRead, models.TokenScopeLogsRead,
	}})}
	get := httptest.NewRequestWithContext(WithPrincipal(t.Context(), c.member), http.MethodGet, "/mcp", http.NoBody)
	rec := httptest.NewRecorder()
	c.handler.ServeHTTP(rec, get)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /mcp = %d, want 405", rec.Code)
	}
	return c
}

func (c *mcpClient) postResult(t *testing.T, name string, args map[string]any) toolResult {
	t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(WithPrincipal(t.Context(), c.member), http.MethodPost, "/mcp", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rec := httptest.NewRecorder()
	c.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("%s: status %d, content type %q: %s", name, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	var envelope struct {
		Result toolResult      `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("%s: %v: %s", name, err, rec.Body.String())
	}
	if len(envelope.Error) != 0 {
		t.Fatalf("%s: JSON-RPC error %s", name, envelope.Error)
	}
	return envelope.Result
}

func (c *mcpClient) post(t *testing.T, name string, args map[string]any) toolResult {
	t.Helper()
	result := c.postResult(t, name, args)
	if result.IsError {
		t.Fatalf("%s: %s", name, result.text())
	}
	return result
}

// waitForRows polls until the source returns every seeded row. VictoriaLogs
// makes ingested rows searchable after a short delay.
func (c *mcpClient) waitForRows(t *testing.T, source *models.Source, now time.Time, want int) {
	t.Helper()
	start, _, end := isoWindow(now)
	deadline := time.Now().Add(30 * time.Second)
	for {
		result := c.post(t, "query_logchefql", map[string]any{"team_id": c.w.team, "source_id": source.ID, "query": "", "start_time": start, "end_time": end, "limit": 100})
		var rows QueryResult
		if err := json.Unmarshal(result.StructuredContent, &rows); err != nil {
			t.Fatal(err)
		}
		if rows.RowCount == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("source returns %d rows, want %d", rows.RowCount, want)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// runBackendChecks runs the investigation panel's tool flow against one
// source over the seeded hour.
func (c *mcpClient) runBackendChecks(t *testing.T, source *models.Source, now time.Time, language, nativeQuery string) {
	t.Helper()
	start, mid, end := isoWindow(now)
	ids := map[string]any{"team_id": c.w.team, "source_id": source.ID}
	with := func(extra map[string]any) map[string]any {
		args := maps.Clone(ids)
		maps.Copy(args, extra)
		return args
	}

	// Ported from logchef-mcp TestQueryLogchefQLStructuredEvidence. Four of
	// the twelve rows are errors.
	result := c.post(t, "query_logchefql", with(map[string]any{"query": "level=error", "start_time": start, "end_time": end, "limit": 5}))
	var evidence QueryResult
	if err := json.Unmarshal(result.StructuredContent, &evidence); err != nil {
		t.Fatal(err)
	}
	if evidence.GeneratedQueryLanguage != language || evidence.TeamID != int(c.w.team) || evidence.RowCount != 4 ||
		evidence.RowCount != len(evidence.Logs) || evidence.QueryID != "q-test" {
		t.Fatalf("lost evidence: %+v", evidence)
	}
	if result.text() == "" {
		t.Fatal("missing text fallback")
	}

	// The investigation panel's histogram flow: translate, then histogram.
	// No timezone: the tool documents "default UTC", and ClickHouse builds
	// full_sql only with one.
	result = c.post(t, "translate_logchefql", with(map[string]any{"query": "level=error", "start_time": start, "end_time": end}))
	var translated TranslateResult
	if err := json.Unmarshal(result.StructuredContent, &translated); err != nil || !translated.Valid {
		t.Fatalf("translate = %+v, %v", translated, err)
	}
	native := translated.GeneratedQuery
	if language == string(models.QueryLanguageClickHouseSQL) {
		native = translated.FullSQL
	}
	if native == "" {
		t.Fatalf("translate returned no executable query: %+v", translated)
	}
	result = c.post(t, "get_log_histogram", with(map[string]any{"raw_sql": native, "start_time": start, "end_time": end, "window": "10m"}))
	var histogram HistogramResult
	if err := json.Unmarshal(result.StructuredContent, &histogram); err != nil || len(histogram.Data) == 0 {
		t.Fatalf("histogram = %+v, %v", histogram, err)
	}

	// Ported from logchef-mcp TestCompareWindowsDoesNotReportSampleAsRate.
	result = c.post(t, "compare_windows", with(map[string]any{"query": "", "window1_start": start, "window1_end": mid,
		"window2_start": mid, "window2_end": end, "limit": 1}))
	var comparison CompareWindowsResult
	if err := json.Unmarshal(result.StructuredContent, &comparison); err != nil {
		t.Fatal(err)
	}
	if comparison.Delta.RowCountPercent != nil || !comparison.Window1.Truncated {
		t.Fatalf("sample reported as complete comparison: %+v", comparison)
	}

	result = c.post(t, "get_source_schema", ids)
	var schema []SchemaColumnResult
	if err := json.Unmarshal(result.StructuredContent, &schema); err != nil || len(schema) == 0 {
		t.Fatalf("schema = %+v, %v", schema, err)
	}

	result = c.post(t, "query_logs", with(map[string]any{"raw_sql": nativeQuery, "start_time": start, "end_time": end}))
	if err := json.Unmarshal(result.StructuredContent, &evidence); err != nil || evidence.RowCount != 3 {
		t.Fatalf("query_logs = %+v, %v", evidence, err)
	}

	result = c.post(t, "get_all_field_dimensions", with(map[string]any{"start_time": start, "end_time": end}))
	if !strings.Contains(result.text(), "values") {
		t.Fatalf("field dimensions = %s", result.text())
	}

	if connected := c.connectedSources(t); !connected[int(source.ID)] {
		t.Fatalf("source %d is not connected: %v", source.ID, connected)
	}
}

// connectedSources asks get_sources once and returns the IDs it lists as
// connected.
func (c *mcpClient) connectedSources(t *testing.T) map[int]bool {
	t.Helper()
	result := c.post(t, "get_sources", map[string]any{})
	var sources SourcesAggregateResult
	if err := json.Unmarshal(result.StructuredContent, &sources); err != nil {
		t.Fatal(err)
	}
	connected := map[int]bool{}
	for i := range sources.Sources {
		if s := &sources.Sources[i]; s.IsConnected {
			connected[s.ID] = true
		}
	}
	return connected
}

func (c *mcpClient) checkAdmissions(t *testing.T) {
	t.Helper()
	if active, admitted := c.w.admits.counts(); active != 0 || admitted == 0 {
		t.Fatalf("admission active=%d admitted=%d", active, admitted)
	}
}

func timestampMillis(t *testing.T, value any) int64 {
	t.Helper()
	text, ok := value.(string)
	if !ok {
		t.Fatalf("timestamp %v is not a string", value)
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999"} {
		if parsed, err := time.Parse(layout, text); err == nil {
			return parsed.UnixMilli()
		}
	}
	t.Fatalf("unparsable timestamp %q", text)
	return 0
}
